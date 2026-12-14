package discord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"orc/internal/core"
)

// Intents: guilds, guild messages and message content.
const gatewayIntents = 1<<0 | 1<<9 | 1<<15

// mentionWindow is how old a mention of a channel may be for catch-up to open
// a thread on it: the window of the differ.
const mentionWindow = 10 * time.Minute

// catchUpMessages is how many of the last messages of a channel catch-up reads.
const catchUpMessages = 50

const (
	minBackoff = time.Second
	maxBackoff = time.Minute
)

// Discord Gateway opcodes.
const (
	opDispatch       = 0
	opHeartbeat      = 1
	opIdentify       = 2
	opResume         = 6
	opReconnect      = 7
	opInvalidSession = 9
	opHello          = 10
	opHeartbeatAck   = 11
)

// closeHeartbeatMissed is the close code orc sends when an ack is missing.
const closeHeartbeatMissed = 4000

// fatalClose reports whether a Discord Gateway close code must end the
// listener: authentication failed, invalid shard, invalid API version or
// invalid or disallowed intents.
func fatalClose(code websocket.StatusCode) bool {
	return code == 4004 || (code >= 4010 && code <= 4014)
}

// resumeLost reports whether a close code says the resume id is useless.
func resumeLost(code websocket.StatusCode) bool {
	return code == 4007 || code == 4009
}

// Listener holds the connection to the Discord Gateway and enqueues the
// threads of allowed messages.
type Listener struct {
	cfg    Config
	client *Client
	clock  core.Clock
	log    *slog.Logger

	// resume state: the resume id and URL Discord gave in READY, and the last
	// sequence number (0 is none).
	resumeID  string
	resumeURL string
	seq       atomic.Int64

	botID string

	mu       sync.Mutex
	channels map[string]Channel
}

// NewListener returns a listener for the allowed guilds, channels of cfg.
func NewListener(cfg Config, client *Client, clock core.Clock, log *slog.Logger) *Listener {
	if log == nil {
		log = slog.Default()
	}
	return &Listener{cfg: cfg, client: client, clock: clock, log: log, channels: map[string]Channel{}}
}

// Run holds the connection until ctx ends (nil) or a fatal close code
// (error), reconnecting with backoff and resuming when it can.
func (l *Listener) Run(ctx context.Context, enqueue func(core.EntityRef)) error {
	backoff := minBackoff
	for ctx.Err() == nil {
		progressed, err := l.connect(ctx, enqueue)
		var fe *fatalError
		if errors.As(err, &fe) {
			return err
		}
		if ctx.Err() != nil {
			return nil
		}
		if progressed {
			backoff = minBackoff
		}
		l.log.Warn("discord gateway disconnected", "err", err, "retry_in", backoff)
		select {
		case <-ctx.Done():
			return nil
		case <-l.clock.After(backoff):
		}
		backoff = min(backoff*2, maxBackoff)
	}
	return nil
}

// fatalError ends the listener.
type fatalError struct{ err error }

func (e *fatalError) Error() string { return e.err.Error() }
func (e *fatalError) Unwrap() error { return e.err }

type frame struct {
	Op int             `json:"op"`
	D  json.RawMessage `json:"d,omitempty"`
	S  *int64          `json:"s,omitempty"`
	T  string          `json:"t,omitempty"`
}

// connect runs one connection; progressed reports whether it was established
// (READY or RESUMED).
func (l *Listener) connect(ctx context.Context, enqueue func(core.EntityRef)) (progressed bool, err error) {
	url := l.resumeURL
	if l.resumeID == "" {
		url, err = l.client.GatewayURL(ctx)
		if err != nil {
			return false, err
		}
	}
	if url == "" {
		return false, errors.New("discord: empty gateway url")
	}
	sep := "?"
	if strings.Contains(url, "?") {
		sep = "&"
	}
	conn, _, err := websocket.Dial(ctx, url+sep+"v=10&encoding=json", nil)
	if err != nil {
		return false, fmt.Errorf("discord: dial gateway: %w", err)
	}
	conn.SetReadLimit(64 << 20)
	sctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer func() {
		cancel()
		_ = conn.CloseNow()
		wg.Wait()
	}()

	// Work (REST calls) runs apart from the read loop, so heartbeat acks are
	// read while a rate limit is waited out.
	work := make(chan func(), 256)
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-sctx.Done():
				return
			case f := <-work:
				f()
			}
		}
	}()

	var acked atomic.Bool
	hello, err := l.readFrame(sctx, conn)
	if err != nil {
		return false, l.closeError(err)
	}
	if hello.Op != opHello {
		return false, fmt.Errorf("discord: expected hello, got op %d", hello.Op)
	}
	var h struct {
		HeartbeatInterval int64 `json:"heartbeat_interval"`
	}
	if err := json.Unmarshal(hello.D, &h); err != nil {
		return false, fmt.Errorf("discord: bad hello: %w", err)
	}
	if h.HeartbeatInterval <= 0 {
		return false, fmt.Errorf("discord: bad hello: heartbeat interval %d", h.HeartbeatInterval)
	}
	interval := time.Duration(h.HeartbeatInterval) * time.Millisecond

	if err := l.handshake(sctx, conn); err != nil {
		return false, err
	}

	acked.Store(true)
	wg.Add(1)
	go func() {
		defer wg.Done()
		l.heartbeat(sctx, conn, interval, &acked)
	}()

	for {
		f, err := l.readFrame(sctx, conn)
		if err != nil {
			return progressed, l.closeError(err)
		}
		if f.S != nil {
			l.seq.Store(*f.S)
		}
		switch f.Op {
		case opHeartbeatAck:
			acked.Store(true)
		case opHeartbeat:
			if err := l.sendHeartbeat(sctx, conn); err != nil {
				return progressed, err
			}
		case opReconnect:
			return progressed, errors.New("discord: gateway asked to reconnect")
		case opInvalidSession:
			var resumable bool
			_ = json.Unmarshal(f.D, &resumable)
			if !resumable {
				l.clearResume()
			}
			return progressed, errors.New("discord: invalid session")
		case opDispatch:
			switch f.T {
			case "READY":
				var r struct {
					User             User   `json:"user"`
					SessionID        string `json:"session_id"`
					ResumeGatewayURL string `json:"resume_gateway_url"`
				}
				if err := json.Unmarshal(f.D, &r); err != nil {
					return progressed, fmt.Errorf("discord: bad READY: %w", err)
				}
				l.botID, l.resumeID, l.resumeURL = r.User.ID, r.SessionID, r.ResumeGatewayURL
				progressed = true
				// A connection that did not resume starts with catch-up.
				l.submit(sctx, work, func() { l.catchUp(sctx, enqueue) })
			case "RESUMED":
				progressed = true
			case "MESSAGE_CREATE":
				var m gatewayMessage
				if err := json.Unmarshal(f.D, &m); err != nil {
					l.log.Warn("discord: bad MESSAGE_CREATE", "err", err)
					continue
				}
				l.submit(sctx, work, func() { l.handleMessage(sctx, enqueue, m) })
			}
		}
	}
}

func (l *Listener) submit(ctx context.Context, work chan<- func(), f func()) {
	select {
	case work <- f:
	case <-ctx.Done():
	}
}

func (l *Listener) clearResume() {
	l.resumeID, l.resumeURL = "", ""
	l.seq.Store(0)
}

// closeError turns a read error into a fatal error for fatal close codes and
// drops the resume state for the codes that make it useless.
func (l *Listener) closeError(err error) error {
	code := websocket.CloseStatus(err)
	if fatalClose(code) {
		return &fatalError{fmt.Errorf("discord gateway closed with code %d: %w", code, err)}
	}
	if resumeLost(code) {
		l.clearResume()
	}
	return err
}

func (l *Listener) readFrame(ctx context.Context, conn *websocket.Conn) (frame, error) {
	var f frame
	_, b, err := conn.Read(ctx)
	if err != nil {
		return f, fmt.Errorf("discord: read gateway: %w", err)
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return f, fmt.Errorf("discord: bad frame: %w", err)
	}
	return f, nil
}

func writeFrame(ctx context.Context, conn *websocket.Conn, op int, d any) error {
	b, err := json.Marshal(map[string]any{"op": op, "d": d})
	if err != nil {
		return fmt.Errorf("discord: encode frame: %w", err)
	}
	if err := conn.Write(ctx, websocket.MessageText, b); err != nil {
		return fmt.Errorf("discord: write gateway: %w", err)
	}
	return nil
}

// handshake sends resume when there is a resume id, identify otherwise.
func (l *Listener) handshake(ctx context.Context, conn *websocket.Conn) error {
	token, err := l.cfg.Resolve(ctx, l.cfg.BotToken)
	if err != nil {
		return fmt.Errorf("discord gateway: plugins.discord.bot_token: %w", err)
	}
	if l.resumeID != "" {
		return writeFrame(ctx, conn, opResume, map[string]any{
			"token": token, "session_id": l.resumeID, "seq": l.seq.Load(),
		})
	}
	l.seq.Store(0)
	return writeFrame(ctx, conn, opIdentify, map[string]any{
		"token":   token,
		"intents": gatewayIntents,
		"properties": map[string]string{
			"os": runtime.GOOS, "browser": "orc", "device": "orc",
		},
	})
}

func (l *Listener) sendHeartbeat(ctx context.Context, conn *websocket.Conn) error {
	var d any
	if s := l.seq.Load(); s != 0 {
		d = s
	}
	return writeFrame(ctx, conn, opHeartbeat, d)
}

// heartbeat beats every interval (the first after a random part of it) and
// closes the connection when the last beat was not acknowledged.
func (l *Listener) heartbeat(ctx context.Context, conn *websocket.Conn, interval time.Duration, acked *atomic.Bool) {
	wait := time.Duration(float64(interval) * rand.Float64())
	for {
		select {
		case <-ctx.Done():
			return
		case <-l.clock.After(wait):
		}
		if !acked.Swap(false) {
			_ = conn.Close(closeHeartbeatMissed, "heartbeat not acknowledged")
			return
		}
		if err := l.sendHeartbeat(ctx, conn); err != nil {
			return
		}
		wait = interval
	}
}

// gatewayMessage is a MESSAGE_CREATE payload.
type gatewayMessage struct {
	Message
	GuildID string `json:"guild_id"`
}

func (l *Listener) allowedGuild(id string) bool { return slices.Contains(l.cfg.Guilds, id) }

func (l *Listener) allowedChannel(id string) bool {
	return len(l.cfg.Channels) == 0 || slices.Contains(l.cfg.Channels, id)
}

func (l *Listener) channel(ctx context.Context, id string) (Channel, error) {
	l.mu.Lock()
	ch, ok := l.channels[id]
	l.mu.Unlock()
	if ok {
		return ch, nil
	}
	ch, err := l.client.Channel(ctx, id)
	if err != nil {
		return Channel{}, err
	}
	l.remember(ch)
	return ch, nil
}

func (l *Listener) remember(ch Channel) {
	l.mu.Lock()
	l.channels[ch.ID] = ch
	l.mu.Unlock()
}

func (l *Listener) enqueueThread(enqueue func(core.EntityRef), guild, thread string) {
	enqueue(core.EntityRef{Source: SourceName, Kind: "thread", ID: FormatNodeKey(guild, thread)})
}

func (l *Listener) handleMessage(ctx context.Context, enqueue func(core.EntityRef), m gatewayMessage) {
	if !l.allowedGuild(m.GuildID) || m.Author.ID == l.botID {
		return
	}
	ch, err := l.channel(ctx, m.ChannelID)
	if err != nil {
		l.log.Warn("discord: read channel", "channel", m.ChannelID, "err", err)
		return
	}
	if ch.IsThread() {
		if l.allowedChannel(ch.ParentID) {
			l.enqueueThread(enqueue, m.GuildID, ch.ID)
		}
		return
	}
	if !l.allowedChannel(ch.ID) || !isTextChannel(ch) || !m.MentionsUser(l.botID) {
		return
	}
	l.openThread(ctx, enqueue, m.GuildID, m.Message)
}

func isTextChannel(ch Channel) bool {
	return ch.Type == ChannelText || ch.Type == ChannelAnnouncement
}

// openThread opens a thread on the message and enqueues it. A message that
// has a thread already (160004) counts as success.
func (l *Listener) openThread(ctx context.Context, enqueue func(core.EntityRef), guild string, m Message) {
	_, err := l.client.StartThread(ctx, m.ChannelID, m.ID, l.threadName(m))
	var ae *APIError
	if err != nil && (!errors.As(err, &ae) || ae.Code != ErrCodeThreadExists) {
		l.log.Warn("discord: start thread", "channel", m.ChannelID, "message", m.ID, "err", err)
		return
	}
	l.enqueueThread(enqueue, guild, m.ID)
}

// threadName is the first line of the message without mentions of the bot,
// up to 100 characters.
func (l *Listener) threadName(m Message) string {
	text := strings.NewReplacer("<@"+l.botID+">", "", "<@!"+l.botID+">", "").Replace(m.Content)
	for line := range strings.SplitSeq(text, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return string([]rune(line)[:min(100, len([]rune(line)))])
		}
	}
	return "orc"
}

// catchUp enqueues the active threads of the allowed guilds and opens threads
// on recent mentions in the last messages of their allowed text channels.
func (l *Listener) catchUp(ctx context.Context, enqueue func(core.EntityRef)) {
	for _, guild := range l.cfg.Guilds {
		threads, err := l.client.ActiveThreads(ctx, guild)
		if err != nil {
			l.log.Warn("discord: catch-up active threads", "guild", guild, "err", err)
		}
		for _, th := range threads {
			th.GuildID = guild
			l.remember(th)
			if l.allowedChannel(th.ParentID) {
				l.enqueueThread(enqueue, guild, th.ID)
			}
		}
		channels, err := l.client.GuildChannels(ctx, guild)
		if err != nil {
			l.log.Warn("discord: catch-up channels", "guild", guild, "err", err)
			continue
		}
		for _, ch := range channels {
			ch.GuildID = guild
			if !isTextChannel(ch) || !l.allowedChannel(ch.ID) {
				continue
			}
			l.remember(ch)
			msgs, err := l.client.Messages(ctx, ch.ID, "", catchUpMessages)
			if err != nil {
				l.log.Warn("discord: catch-up messages", "channel", ch.ID, "err", err)
				continue
			}
			now := l.clock.Now()
			for _, m := range msgs {
				if ctx.Err() != nil {
					return
				}
				if m.ChannelID == "" {
					m.ChannelID = ch.ID
				}
				if m.Author.ID == l.botID || !m.MentionsUser(l.botID) || now.Sub(m.Timestamp) > mentionWindow {
					continue
				}
				l.openThread(ctx, enqueue, guild, m)
			}
		}
	}
}
