package discord

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"orc/internal/core"
)

type fakeClock struct{ waited []time.Duration }

func (f *fakeClock) Now() time.Time { return time.Unix(0, 0) }
func (f *fakeClock) After(d time.Duration) <-chan time.Time {
	f.waited = append(f.waited, d)
	ch := make(chan time.Time, 1)
	ch <- time.Unix(0, 0)
	return ch
}

func newTestClient(t *testing.T, h http.HandlerFunc) (*Client, *fakeClock) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	clk := &fakeClock{}
	resolve := func(_ context.Context, ref string) (string, error) {
		if ref != "env:T" {
			return "", errors.New("bad ref")
		}
		return "tok", nil
	}
	return NewClient(srv.URL+"/", "env:T", resolve, clk, nil), clk
}

func TestClientReads(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bot tok" {
			t.Errorf("auth = %q", r.Header.Get("Authorization"))
		}
		switch r.URL.Path {
		case "/users/@me":
			_, _ = io.WriteString(w, `{"id":"9","username":"orc","bot":true}`)
		case "/channels/5":
			_, _ = io.WriteString(w, `{"id":"5","type":11,"guild_id":"1","parent_id":"4"}`)
		case "/guilds/1/threads/active":
			_, _ = io.WriteString(w, `{"threads":[{"id":"5","type":11}]}`)
		case "/guilds/1/channels":
			_, _ = io.WriteString(w, `[{"id":"4","type":0}]`)
		case "/channels/5/messages":
			if r.URL.Query().Get("before") != "77" || r.URL.Query().Get("limit") != "50" {
				t.Errorf("query = %v", r.URL.RawQuery)
			}
			_, _ = io.WriteString(w, `[{"id":"76","content":"hi","timestamp":"2026-01-02T03:04:05Z","author":{"id":"2"},"mentions":[{"id":"9"}]}]`)
		case "/channels/5/messages/76":
			_, _ = io.WriteString(w, `{"id":"76","content":"hi"}`)
		case "/gateway/bot":
			_, _ = io.WriteString(w, `{"url":"wss://gw"}`)
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
	})
	ctx := context.Background()
	if u, err := c.BotUser(ctx); err != nil || u.ID != "9" || !u.Bot {
		t.Errorf("BotUser = %+v %v", u, err)
	}
	if ch, err := c.Channel(ctx, "5"); err != nil || ch.GuildID != "1" || ch.ParentID != "4" || !ch.IsThread() {
		t.Errorf("Channel = %+v %v", ch, err)
	}
	if th, err := c.ActiveThreads(ctx, "1"); err != nil || len(th) != 1 || th[0].ID != "5" {
		t.Errorf("ActiveThreads = %+v %v", th, err)
	}
	if chs, err := c.GuildChannels(ctx, "1"); err != nil || len(chs) != 1 || chs[0].ID != "4" {
		t.Errorf("GuildChannels = %+v %v", chs, err)
	}
	ms, err := c.Messages(ctx, "5", "77", 50)
	if err != nil || len(ms) != 1 || !ms[0].MentionsUser("9") || ms[0].MentionsUser("8") || ms[0].Timestamp.Year() != 2026 {
		t.Errorf("Messages = %+v %v", ms, err)
	}
	if m, err := c.Message(ctx, "5", "76"); err != nil || m.Content != "hi" {
		t.Errorf("Message = %+v %v", m, err)
	}
	if u, err := c.GatewayURL(ctx); err != nil || u != "wss://gw" {
		t.Errorf("GatewayURL = %q %v", u, err)
	}
}

func TestClientWrites(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/channels/5/messages":
			mt, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if mt == "multipart/form-data" {
				mr := multipart.NewReader(r.Body, params["boundary"])
				got := map[string]string{}
				for {
					p, err := mr.NextPart()
					if err != nil {
						break
					}
					b, _ := io.ReadAll(p)
					got[p.FormName()] = string(b)
					if p.FormName() == "files[0]" && p.FileName() != "body.md" {
						t.Errorf("filename = %q", p.FileName())
					}
				}
				if got["files[0]"] != "# data" {
					t.Errorf("file = %q", got["files[0]"])
				}
				var pl struct {
					Content string `json:"content"`
				}
				_ = json.Unmarshal([]byte(got["payload_json"]), &pl)
				if pl.Content != "lead" {
					t.Errorf("payload = %q", got["payload_json"])
				}
				_, _ = io.WriteString(w, `{"id":"2"}`)
				return
			}
			var in struct {
				Content string `json:"content"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			if in.Content != "hello" {
				t.Errorf("content = %q", in.Content)
			}
			_, _ = io.WriteString(w, `{"id":"1"}`)
		case "/channels/5/messages/1/threads":
			var in struct {
				Name string `json:"name"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			if r.Method != http.MethodPost || in.Name != "t" {
				t.Errorf("thread %s %q", r.Method, in.Name)
			}
			_, _ = io.WriteString(w, `{"id":"1","type":11,"guild_id":"7"}`)
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
	})
	ctx := context.Background()
	if m, err := c.PostMessage(ctx, "5", "hello"); err != nil || m.ID != "1" {
		t.Errorf("PostMessage = %+v %v", m, err)
	}
	if m, err := c.PostFile(ctx, "5", "lead", "body.md", []byte("# data")); err != nil || m.ID != "2" {
		t.Errorf("PostFile = %+v %v", m, err)
	}
	if ch, err := c.StartThread(ctx, "5", "1", "t"); err != nil || ch.GuildID != "7" {
		t.Errorf("StartThread = %+v %v", ch, err)
	}
}

func TestClientErrors(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/channels/1":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"code":0,"message":"401: Unauthorized"}`)
		case "/channels/2":
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"code":10003,"message":"Unknown Channel"}`)
		default:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"code":160004,"message":"exists"}`)
		}
	})
	ctx := context.Background()
	if _, err := c.Channel(ctx, "1"); !errors.Is(err, core.ErrUnauthorized) {
		t.Errorf("401 = %v", err)
	}
	_, err := c.Channel(ctx, "2")
	var ae *APIError
	if !errors.Is(err, core.ErrNotFound) || !errors.As(err, &ae) || ae.Code != 10003 || ae.Status != 404 {
		t.Errorf("404 = %v", err)
	}
	_, err = c.StartThread(ctx, "3", "4", "n")
	if !errors.As(err, &ae) || ae.Code != ErrCodeThreadExists || ae.Status != 400 {
		t.Errorf("400 = %v", err)
	}
}

func TestClientRateLimit(t *testing.T) {
	var n atomic.Int32
	limit := int32(2)
	c, clk := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		if n.Add(1) <= limit {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"retry_after":1.5}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"9"}`)
	})
	if u, err := c.BotUser(context.Background()); err != nil || u.ID != "9" {
		t.Fatalf("BotUser = %+v %v", u, err)
	}
	if len(clk.waited) != 2 || clk.waited[0] != 1500*time.Millisecond {
		t.Errorf("waited = %v", clk.waited)
	}
	// more than three 429s: the error is returned
	n.Store(0)
	limit = 100
	_, err := c.BotUser(context.Background())
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 429 || n.Load() != 4 {
		t.Errorf("err = %v after %d requests", err, n.Load())
	}
}

func TestClientTokenError(t *testing.T) {
	c := NewClient("http://x", "env:MISSING", func(context.Context, string) (string, error) {
		return "", errors.New("unset")
	}, &fakeClock{}, nil)
	_, err := c.BotUser(context.Background())
	if err == nil || !strings.Contains(err.Error(), "plugins.discord.bot_token") {
		t.Errorf("err = %v", err)
	}
}
