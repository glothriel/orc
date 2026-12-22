package feed

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"orc/internal/core"
	"orc/internal/secret"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) Now() time.Time { return c.t }

func (c *fakeClock) After(time.Duration) <-chan time.Time { return nil }

type feedServer struct {
	mu   sync.Mutex
	body string
	code int
}

func (f *feedServer) set(body string, code int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.body, f.code = body, code
}

func (f *feedServer) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.WriteHeader(f.code)
	_, _ = w.Write([]byte(f.body))
}

func rss(items ...string) string {
	return `<?xml version="1.0"?><rss version="2.0"><channel><title>t</title>` + strings.Join(items, "") + `</channel></rss>`
}

func dated(id string) string {
	return fmt.Sprintf(`<item><guid>%s</guid><title>T %s</title><link>https://x.test/%s</link><pubDate>Mon, 02 Jan 2006 15:04:05 GMT</pubDate><category>c</category></item>`, id, id, id)
}

func undated(id string) string {
	return fmt.Sprintf(`<item><guid>%s</guid><title>U %s</title></item>`, id, id)
}

func setup(t *testing.T) (*feedServer, *Source, *fakeClock) {
	t.Helper()
	fs := &feedServer{code: 200}
	srv := httptest.NewServer(fs)
	t.Cleanup(srv.Close)
	clk := &fakeClock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	c := newClient(map[string]Feed{"news": {URL: srv.URL}}, secret.NewResolver(clk))
	return fs, NewSource(c, clk), clk
}

func poll(t *testing.T, s *Source) core.EntitySnapshot {
	t.Helper()
	refs, _, err := s.Changed(context.Background(), core.PollCursor{})
	if err != nil || len(refs) != 1 || refs[0].ID != "news" {
		t.Fatalf("changed: %v %v", refs, err)
	}
	snap, err := s.Fetch(context.Background(), refs[0])
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

func TestFeedItemEvents(t *testing.T) {
	fs, s, clk := setup(t)
	d := NewDiffer()
	fs.set(rss(dated("a")), 200)
	base := poll(t, s)
	if ev, err := d.Diff(nil, base); err != nil || len(ev) != 0 {
		t.Fatalf("baseline: %v %v", ev, err)
	}
	fs.set(rss(dated("a")), 200)
	if ev, _ := d.Diff(&base, poll(t, s)); len(ev) != 0 {
		t.Fatalf("unchanged: %v", ev)
	}
	// new item
	fs.set(rss(dated("a"), dated("b")), 200)
	s2 := poll(t, s)
	ev, err := d.Diff(&base, s2)
	if err != nil || len(ev) != 1 {
		t.Fatalf("new: %v %v", ev, err)
	}
	e := ev[0]
	if e.Type != "feed.item" || e.Subject != "feed:news" || e.DedupeKey != "feed:news:b" ||
		e.Data["feed"] != "news" || e.Data["id"] != "b" || e.Data["title"] != "T b" ||
		e.Data["link"] != "https://x.test/b" || e.Data["published"] != "2006-01-02T15:04:05Z" {
		t.Errorf("event %+v", e)
	}
	if cats, _ := e.Data["categories"].([]string); len(cats) != 1 || cats[0] != "c" {
		t.Errorf("categories %#v", e.Data["categories"])
	}
	if _, ok := e.Data["content"]; ok {
		t.Error("event carries content")
	}
	// dropped, then returning: the same dedupe key
	fs.set(rss(dated("a")), 200)
	s3 := poll(t, s)
	if ev, _ := d.Diff(&s2, s3); len(ev) != 0 {
		t.Fatalf("dropped: %v", ev)
	}
	fs.set(rss(dated("a"), dated("b")), 200)
	ev2, _ := d.Diff(&s3, poll(t, s))
	if len(ev2) != 1 || ev2[0].DedupeKey != e.DedupeKey {
		t.Fatalf("returning: %+v", ev2)
	}
	// undated item takes the snapshot time
	clk.t = clk.t.Add(time.Hour)
	fs.set(rss(dated("a"), undated("u")), 200)
	ev3, _ := d.Diff(&s3, poll(t, s))
	if len(ev3) != 1 || ev3[0].Data["published"] != "2026-01-01T01:00:00Z" {
		t.Fatalf("undated: %+v", ev3)
	}
}

func TestFetchError(t *testing.T) {
	fs, s, _ := setup(t)
	fs.set("", 500)
	_, err := s.Fetch(context.Background(), feedRef("news"))
	if err == nil || !strings.Contains(err.Error(), "news") {
		t.Fatalf("err = %v", err)
	}
	if _, err := s.Fetch(context.Background(), feedRef("nope")); err == nil {
		t.Fatal("unknown feed fetched")
	}
}

func TestSourceWebhookRefuses(t *testing.T) {
	_, s, _ := setup(t)
	if _, err := s.Webhook(context.Background(), nil, nil); err == nil {
		t.Fatal("webhook accepted")
	}
	if s.Subscribed(nil) != nil {
		t.Fatal("subscribed")
	}
}
