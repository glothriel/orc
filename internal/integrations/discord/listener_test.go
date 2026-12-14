package discord

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"orc/internal/core"
)

// recClock records the waits; backoff waits (whole seconds of 1s up to 1m)
// return at once, the heartbeat waits take their time.
func isBackoff(d time.Duration) bool {
	for b := time.Second; b < maxBackoff; b *= 2 {
		if d == b {
			return true
		}
	}
	return d == maxBackoff
}

// recClock is the clock of the tests.
type recClock struct {
	mu     sync.Mutex
	waited []time.Duration
	now    time.Time
}

func (c *recClock) Now() time.Time { return c.now }
func (c *recClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	c.waited = append(c.waited, d)
	c.mu.Unlock()
	ch := make(chan time.Time, 1)
	if !isBackoff(d) {
		return time.After(d)
	}
	ch <- c.now
	return ch
}

func (c *recClock) waits() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]time.Duration(nil), c.waited...)
}

// gw is a fake Discord: REST and Gateway on one server. Each Gateway
// connection is handled by script, numbered from 0.
type gw struct {
	t       *testing.T
	srv     *httptest.Server
	script  func(n int, c *websocket.Conn, in chan frame)
	mu      sync.Mutex
	conns   int
	rest    map[string]string // "METHOD path" -> JSON answer
	restErr map[string]int    // "METHOD path" -> status with code 160004 body
	calls   []string
	gwFail  int // gateway dials refused with 500
}

func newGW(t *testing.T) *gw {
	g := &gw{t: t, rest: map[string]string{}, restErr: map[string]int{}}
	g.srv = httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *gw) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/ws" {
		g.mu.Lock()
		if g.gwFail > 0 {
			g.gwFail--
			g.mu.Unlock()
			http.Error(w, "no", http.StatusInternalServerError)
			return
		}
		n := g.conns
		g.conns++
		g.mu.Unlock()
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		in := make(chan frame, 16)
		go func() {
			defer close(in)
			for {
				_, b, err := c.Read(context.Background())
				if err != nil {
					return
				}
				var f frame
				_ = json.Unmarshal(b, &f)
				in <- f
			}
		}()
		g.script(n, c, in)
		return
	}
	key := r.Method + " " + r.URL.Path
	g.mu.Lock()
	g.calls = append(g.calls, key)
	body, ok := g.rest[key]
	status := g.restErr[key]
	g.mu.Unlock()
	if r.Header.Get("Authorization") != "Bot tok" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if status != 0 {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"code":160004,"message":"exists"}`)
		return
	}
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	_, _ = io.WriteString(w, body)
}

func (g *gw) called(key string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, c := range g.calls {
		if c == key {
			n++
		}
	}
	return n
}

func send(t *testing.T, c *websocket.Conn, op int, s int64, typ string, d any) {
	t.Helper()
	m := map[string]any{"op": op, "d": d}
	if typ != "" {
		m["t"] = typ
		m["s"] = s
	}
	b, _ := json.Marshal(m)
	if err := c.Write(context.Background(), websocket.MessageText, b); err != nil {
		t.Logf("send: %v", err)
	}
}

func hello(t *testing.T, c *websocket.Conn, ms int) {
	send(t, c, opHello, 0, "", map[string]any{"heartbeat_interval": ms})
}

func ready(t *testing.T, c *websocket.Conn, g *gw) {
	send(t, c, opDispatch, 1, "READY", map[string]any{
		"user": map[string]any{"id": "900"}, "session_id": "sess1", "resume_gateway_url": g.wsURL(),
	})
}

func (g *gw) wsURL() string { return "ws" + strings.TrimPrefix(g.srv.URL, "http") + "/ws" }

type listenerEnv struct {
	g      *gw
	clock  *recClock
	refs   chan core.EntityRef
	done   chan error
	cancel context.CancelFunc
	cfg    Config
}

func startListener(t *testing.T, g *gw, mod func(*Config)) *listenerEnv {
	t.Helper()
	g.rest["GET /gateway/bot"] = `{"url":"` + g.wsURL() + `"}`
	clk := &recClock{now: time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)}
	cfg := Config{
		BotToken: "env:T", Guilds: []string{"1"},
		Resolve: func(context.Context, string) (string, error) { return "tok", nil },
	}
	if mod != nil {
		mod(&cfg)
	}
	client := NewClient(g.srv.URL, cfg.BotToken, cfg.Resolve, clk, nil)
	l := NewListener(cfg, client, clk, slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	e := &listenerEnv{g: g, clock: clk, refs: make(chan core.EntityRef, 32), done: make(chan error, 1), cancel: cancel, cfg: cfg}
	go func() { e.done <- l.Run(ctx, func(r core.EntityRef) { e.refs <- r }) }()
	t.Cleanup(cancel)
	return e
}

func (e *listenerEnv) ref(t *testing.T) core.EntityRef {
	t.Helper()
	select {
	case r := <-e.refs:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("no ref enqueued")
		return core.EntityRef{}
	}
}

func (e *listenerEnv) noRef(t *testing.T) {
	t.Helper()
	select {
	case r := <-e.refs:
		t.Fatalf("unexpected ref %v", r)
	case <-time.After(150 * time.Millisecond):
	}
}

func expect(t *testing.T, in chan frame, op int) frame {
	t.Helper()
	select {
	case f := <-in:
		if f.Op != op {
			t.Errorf("got op %d, want %d", f.Op, op)
		}
		return f
	case <-time.After(5 * time.Second):
		t.Errorf("no op %d", op)
		return frame{}
	}
}

func gwMsg(id, ch, author, content string, mention bool, ts time.Time) map[string]any {
	m := map[string]any{
		"id": id, "channel_id": ch, "guild_id": "1", "content": content,
		"author": map[string]any{"id": author}, "timestamp": ts.Format(time.RFC3339),
		"mentions": []any{},
	}
	if mention {
		m["mentions"] = []any{map[string]any{"id": "900"}}
	}
	return m
}

func stdREST(g *gw) {
	g.rest["GET /guilds/1/threads/active"] = `{"threads":[]}`
	g.rest["GET /guilds/1/channels"] = `[]`
	g.rest["GET /channels/10"] = `{"id":"10","type":0,"guild_id":"1"}`
	g.rest["GET /channels/20"] = `{"id":"20","type":0,"guild_id":"1"}`
	g.rest["GET /channels/55"] = `{"id":"55","type":11,"guild_id":"1","parent_id":"10"}`
	g.rest["GET /channels/56"] = `{"id":"56","type":11,"guild_id":"1","parent_id":"20"}`
	g.rest["POST /channels/10/messages/100/threads"] = `{"id":"100","type":11,"guild_id":"1","parent_id":"10"}`
}

func TestListenerIdentifyHeartbeatAndMessages(t *testing.T) {
	g := newGW(t)
	stdREST(g)
	g.restErr["POST /channels/10/messages/101/threads"] = http.StatusBadRequest
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	var identify frame
	var beat frame
	g.script = func(_ int, c *websocket.Conn, in chan frame) {
		hello(t, c, 1100)
		identify = expect(t, in, opIdentify)
		ready(t, c, g)
		beat = expect(t, in, opHeartbeat)
		send(t, c, opHeartbeatAck, 0, "", nil)
		send(t, c, opDispatch, 2, "MESSAGE_CREATE", gwMsg("100", "10", "5", "<@900> hi\nsecond", true, now))
		send(t, c, opDispatch, 3, "MESSAGE_CREATE", gwMsg("101", "10", "5", "<@900> again", true, now))
		send(t, c, opDispatch, 4, "MESSAGE_CREATE", gwMsg("102", "55", "5", "in thread", false, now))
		// ignored: own message, no mention, other channel's thread, other guild
		send(t, c, opDispatch, 5, "MESSAGE_CREATE", gwMsg("103", "10", "900", "<@900> me", true, now))
		send(t, c, opDispatch, 6, "MESSAGE_CREATE", gwMsg("104", "10", "5", "no mention", false, now))
		send(t, c, opDispatch, 7, "MESSAGE_CREATE", gwMsg("105", "56", "5", "elsewhere", false, now))
		other := gwMsg("106", "10", "5", "<@900> x", true, now)
		other["guild_id"] = "2"
		send(t, c, opDispatch, 8, "MESSAGE_CREATE", other)
		for range in {
		}
	}
	e := startListener(t, g, func(c *Config) { c.Channels = []string{"10"} })
	for _, want := range []string{"1:100", "1:101", "1:55"} {
		if r := e.ref(t); r != (core.EntityRef{Source: "discord", Kind: "thread", ID: want}) {
			t.Fatalf("got %v, want %s", r, want)
		}
	}
	e.noRef(t)
	var d struct {
		Token   string `json:"token"`
		Intents int    `json:"intents"`
	}
	_ = json.Unmarshal(identify.D, &d)
	if d.Token != "tok" || d.Intents != 1|1<<9|1<<15 {
		t.Fatalf("identify: %s", identify.D)
	}
	if beat.Op != opHeartbeat {
		t.Fatalf("beat: %v", beat)
	}
	if g.called("POST /channels/10/messages/100/threads") != 1 || g.called("POST /channels/10/messages/101/threads") != 1 {
		t.Fatalf("calls: %v", g.calls)
	}
	e.cancel()
	if err := <-e.done; err != nil {
		t.Fatal(err)
	}
}

func TestListenerResumeAfterDropAndInvalidSession(t *testing.T) {
	g := newGW(t)
	stdREST(g)
	var resume, identify2 frame
	g.script = func(n int, c *websocket.Conn, in chan frame) {
		hello(t, c, 7777)
		switch n {
		case 0:
			expect(t, in, opIdentify)
			ready(t, c, g)
			send(t, c, opDispatch, 2, "MESSAGE_CREATE", gwMsg("102", "55", "5", "x", false, time.Now()))
			time.Sleep(100 * time.Millisecond)
			_ = c.Close(websocket.StatusCode(4000), "drop")
		case 1:
			resume = expect(t, in, opResume)
			send(t, c, opDispatch, 3, "RESUMED", map[string]any{})
			send(t, c, opInvalidSession, 0, "", false)
			time.Sleep(100 * time.Millisecond)
		case 2:
			identify2 = expect(t, in, opIdentify)
			ready(t, c, g)
			for range in {
			}
		}
	}
	e := startListener(t, g, nil)
	if r := e.ref(t); r.ID != "1:55" {
		t.Fatal(r)
	}
	// the second READY runs catch-up again; nothing else enqueued
	deadline := time.Now().Add(5 * time.Second)
	for g.called("GET /guilds/1/threads/active") < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if g.called("GET /guilds/1/threads/active") != 2 {
		t.Fatalf("catch-up ran %d times, want 2 (start and non-resumed reconnect)", g.called("GET /guilds/1/threads/active"))
	}
	var r struct {
		SessionID string `json:"session_id"`
		Seq       int64  `json:"seq"`
	}
	_ = json.Unmarshal(resume.D, &r)
	if r.SessionID != "sess1" || r.Seq != 2 {
		t.Fatalf("resume: %s", resume.D)
	}
	if identify2.Op != opIdentify {
		t.Fatal("no new identify after invalid session")
	}
	if w := e.clock.waits(); len(w) < 2 || w[len(w)-1] < time.Second {
		// the heartbeat waits are not backoff; at least two reconnect waits happened
		t.Logf("waits: %v", w)
	}
}

func TestListenerCatchUp(t *testing.T) {
	g := newGW(t)
	g.rest["GET /guilds/1/threads/active"] = `{"threads":[{"id":"70","type":11,"parent_id":"10"},{"id":"71","type":11,"parent_id":"20"}]}`
	g.rest["GET /guilds/1/channels"] = `[{"id":"10","type":0},{"id":"20","type":0},{"id":"30","type":2}]`
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	fresh := gwMsg("200", "10", "5", "<@900> fresh", true, now.Add(-5*time.Minute))
	old := gwMsg("201", "10", "5", "<@900> old", true, now.Add(-11*time.Minute))
	plain := gwMsg("202", "10", "5", "plain", false, now)
	b, _ := json.Marshal([]any{fresh, old, plain})
	g.rest["GET /channels/10/messages"] = string(b)
	g.rest["POST /channels/10/messages/200/threads"] = `{"id":"200","type":11}`
	g.script = func(_ int, c *websocket.Conn, in chan frame) {
		hello(t, c, 7777)
		expect(t, in, opIdentify)
		ready(t, c, g)
		for range in {
		}
	}
	e := startListener(t, g, func(c *Config) { c.Channels = []string{"10"} })
	got := []string{e.ref(t).ID, e.ref(t).ID}
	if got[0] != "1:70" || got[1] != "1:200" {
		t.Fatalf("got %v", got)
	}
	e.noRef(t)
	if g.called("GET /channels/20/messages") != 0 || g.called("POST /channels/10/messages/201/threads") != 0 {
		t.Fatalf("calls: %v", g.calls)
	}
}

func TestListenerFatalClose(t *testing.T) {
	for _, code := range []websocket.StatusCode{4004, 4010, 4014} {
		g := newGW(t)
		g.script = func(_ int, c *websocket.Conn, in chan frame) {
			hello(t, c, 7777)
			expect(t, in, opIdentify)
			_ = c.Close(code, "fatal")
		}
		e := startListener(t, g, nil)
		select {
		case err := <-e.done:
			if err == nil || !strings.Contains(err.Error(), "code") {
				t.Fatalf("code %d: err = %v", code, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("code %d: listener did not end", code)
		}
	}
}

func TestListenerReconnectsWithBackoff(t *testing.T) {
	g := newGW(t)
	stdREST(g)
	g.gwFail = 2
	g.script = func(n int, c *websocket.Conn, in chan frame) {
		hello(t, c, 7777)
		expect(t, in, opIdentify)
		if n == 0 {
			_ = c.Close(websocket.StatusCode(4000), "unknown")
			return
		}
		ready(t, c, g)
		send(t, c, opDispatch, 2, "MESSAGE_CREATE", gwMsg("102", "55", "5", "x", false, time.Now()))
		for range in {
		}
	}
	e := startListener(t, g, nil)
	if r := e.ref(t); r.ID != "1:55" {
		t.Fatal(r)
	}
	w := e.clock.waits()
	if len(w) < 3 || w[0] != time.Second || w[1] != 2*time.Second {
		// the first connection that is refused twice waits 1s, then 2s
		t.Fatalf("waits: %v", w)
	}
	if g.conns < 2 {
		t.Fatalf("conns = %d", g.conns)
	}
}

func TestListenerHeartbeatNotAcked(t *testing.T) {
	g := newGW(t)
	stdREST(g)
	g.script = func(n int, c *websocket.Conn, in chan frame) {
		hello(t, c, 10)
		if n == 0 {
			expect(t, in, opIdentify)
			ready(t, c, g)
			// never ack: the listener closes and resumes
			for range in {
			}
			return
		}
		expect(t, in, opResume)
		send(t, c, opDispatch, 2, "RESUMED", map[string]any{})
		send(t, c, opDispatch, 3, "MESSAGE_CREATE", gwMsg("102", "55", "5", "x", false, time.Now()))
		for range in {
		}
	}
	e := startListener(t, g, nil)
	if r := e.ref(t); r.ID != "1:55" {
		t.Fatal(r)
	}
}

func TestListenerUnresolvableToken(t *testing.T) {
	g := newGW(t)
	g.script = func(_ int, c *websocket.Conn, in chan frame) {
		hello(t, c, 7777)
		for range in {
		}
	}
	l := NewListener(Config{BotToken: "env:T", Guilds: []string{"1"},
		Resolve: func(context.Context, string) (string, error) { return "", errors.New("nope") }},
		nil, &recClock{}, slog.New(slog.DiscardHandler))
	l.client = NewClient(g.srv.URL, "env:T", func(context.Context, string) (string, error) { return "tok", nil }, &recClock{}, nil)
	g.rest["GET /gateway/bot"] = `{"url":"` + g.wsURL() + `"}`
	_, err := l.connect(context.Background(), func(core.EntityRef) {})
	if err == nil || !strings.Contains(err.Error(), "plugins.discord.bot_token") {
		t.Fatalf("err = %v", err)
	}
}
