package discord

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"orc/internal/core"
)

// fakeDiscord serves a channel 5 (guild 1) and records posts.
type fakeDiscord struct {
	mu        sync.Mutex
	existing  string // content of an old message
	denyFiles bool
	failPost  int // the post with this number (1-based) fails; 0 never
	seen      int
	replay    bool // the channel lists the posted messages
	posts     []string
	files     int
	threads   []string
	threadErr bool
}

func (f *fakeDiscord) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/channels/5":
			_, _ = io.WriteString(w, `{"id":"5","type":0,"guild_id":"1"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/channels/5/messages":
			if r.URL.Query().Get("limit") != "100" {
				t.Errorf("limit = %s", r.URL.Query().Get("limit"))
			}
			out := []map[string]any{}
			for i := len(f.posts) - 1; i >= 0 && f.replay; i-- {
				out = append(out, map[string]any{"id": fmt.Sprint(100 + i), "content": f.posts[i]})
			}
			if f.existing != "" {
				out = append(out, map[string]any{"id": "70", "content": f.existing})
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodPost && r.URL.Path == "/channels/5/messages":
			if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
				if f.denyFiles {
					w.WriteHeader(http.StatusForbidden)
					_, _ = io.WriteString(w, `{"code":50013,"message":"Missing Permissions"}`)
					return
				}
				f.files++
				f.posts = append(f.posts, "FILE")
				_, _ = io.WriteString(w, `{"id":"80"}`)
				return
			}
			var in struct {
				Content string `json:"content"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			if f.seen++; f.seen == f.failPost {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			f.posts = append(f.posts, in.Content)
			_, _ = io.WriteString(w, `{"id":"8`+string(rune('0'+len(f.posts)))+`"}`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/threads"):
			var in struct {
				Name string `json:"name"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			f.threads = append(f.threads, r.URL.Path+" "+in.Name)
			if f.threadErr {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"code":160004,"message":"thread exists"}`)
				return
			}
			_, _ = io.WriteString(w, `{"id":"81"}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotImplemented)
		}
	}
}

func TestRepliesUpsert(t *testing.T) {
	f := &fakeDiscord{}
	c, _ := newTestClient(t, f.handler(t))
	r := NewReplies(c)
	if _, err := r.Upsert(context.Background(), core.CommentSpec{Target: "1:5", Marker: "m1", Body: "Hi"}); err != nil {
		t.Fatal(err)
	}
	if len(f.posts) != 1 || f.posts[0] != "Hi\n\n-# orc:m1" {
		t.Fatalf("posts = %q", f.posts)
	}

	// a retry finds the marker line and posts nothing
	f.existing = f.posts[0]
	got, err := r.Upsert(context.Background(), core.CommentSpec{Target: "discord:1:5", Marker: "m1", Body: "Hi"})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.posts) != 1 || got.ID != "70" || got.URL != "https://discord.com/channels/1/5/70" {
		t.Fatalf("posts = %q, comment = %+v", f.posts, got)
	}

	// another marker posts
	if _, err := r.Upsert(context.Background(), core.CommentSpec{Target: "1:5", Marker: "m2", Body: "Hi"}); err != nil {
		t.Fatal(err)
	}
	if len(f.posts) != 2 {
		t.Fatalf("posts = %q", f.posts)
	}
	if _, err := r.Upsert(context.Background(), core.CommentSpec{Target: "bad", Marker: "m", Body: "x"}); err == nil {
		t.Fatal("want error for a malformed target")
	}
}

func TestPostLimit(t *testing.T) {
	long := strings.Repeat("0123456789\n", 400) // 4400 characters

	f := &fakeDiscord{}
	c, _ := newTestClient(t, f.handler(t))
	if _, err := NewReplies(c).Upsert(context.Background(), core.CommentSpec{Target: "1:5", Marker: "m", Body: long}); err != nil {
		t.Fatal(err)
	}
	if f.files != 1 || len(f.posts) != 1 {
		t.Fatalf("files = %d, posts = %d", f.files, len(f.posts))
	}

	// exactly at the limit with the marker line stays one message
	line := markerLine("m")
	body := strings.Repeat("a", MessageLimit-utf8.RuneCountInString(line)-2)
	f = &fakeDiscord{}
	c, _ = newTestClient(t, f.handler(t))
	if _, err := NewReplies(c).Upsert(context.Background(), core.CommentSpec{Target: "1:5", Marker: "m", Body: body}); err != nil {
		t.Fatal(err)
	}
	if f.files != 0 || len(f.posts) != 1 || utf8.RuneCountInString(f.posts[0]) != MessageLimit {
		t.Fatalf("files = %d, posts = %d", f.files, len(f.posts))
	}

	// one character more goes as a file
	f = &fakeDiscord{}
	c, _ = newTestClient(t, f.handler(t))
	if _, err := NewReplies(c).Upsert(context.Background(), core.CommentSpec{Target: "1:5", Marker: "m", Body: body + "a"}); err != nil {
		t.Fatal(err)
	}
	if f.files != 1 {
		t.Fatalf("files = %d", f.files)
	}

	// a refused file is split, the marker on the first message
	f = &fakeDiscord{denyFiles: true}
	c, _ = newTestClient(t, f.handler(t))
	if _, err := NewReplies(c).Upsert(context.Background(), core.CommentSpec{Target: "1:5", Marker: "m", Body: long}); err != nil {
		t.Fatal(err)
	}
	if len(f.posts) < 3 {
		t.Fatalf("posts = %d", len(f.posts))
	}
	for i, p := range f.posts {
		if utf8.RuneCountInString(p) > MessageLimit {
			t.Errorf("part %d has %d characters", i, utf8.RuneCountInString(p))
		}
		if !strings.Contains(p, fmt.Sprintf("%s %d/%d", line, i+1, len(f.posts))) {
			t.Errorf("part %d lacks its marker line", i)
		}
	}
	if got := strings.Join(f.posts, ""); strings.Count(got, "0123456789") != 400 {
		t.Errorf("text lost in the split")
	}
}

func TestSplitLongLine(t *testing.T) {
	parts := split(strings.Repeat("x", 4500), markerLine("m"))
	for _, p := range parts {
		if utf8.RuneCountInString(p) > MessageLimit {
			t.Fatalf("part of %d characters", utf8.RuneCountInString(p))
		}
	}
	if strings.Count(strings.Join(parts, ""), "x") != 4500 {
		t.Fatal("text lost")
	}
}

func TestThreadsUpsert(t *testing.T) {
	f := &fakeDiscord{}
	c, _ := newTestClient(t, f.handler(t))
	th := NewThreads(c)
	got, err := th.Upsert(context.Background(), core.CommentSpec{Target: "5", Marker: "m", Body: "**orc** · planner\n\nPlan the work\nmore"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got.ID, "1:") || len(f.threads) != 1 || !strings.HasSuffix(f.threads[0], " Plan the work") {
		t.Fatalf("comment = %+v, threads = %q", got, f.threads)
	}

	// a retry: the message exists and so does its thread
	f.existing = f.posts[0]
	f.threadErr = true
	posts := len(f.posts)
	got2, err := th.Upsert(context.Background(), core.CommentSpec{Target: "5", Marker: "m", Body: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.posts) != posts || got2.ID != "1:70" {
		t.Fatalf("posts = %d, comment = %+v", len(f.posts), got2)
	}
	if _, err := th.Upsert(context.Background(), core.CommentSpec{Target: "", Marker: "m", Body: "x"}); err == nil {
		t.Fatal("want error for an empty channel")
	}
}

func TestThreadName(t *testing.T) {
	if got := threadName("**orc** · a\n\n\nFirst\nSecond"); got != "First" {
		t.Errorf("got %q", got)
	}
	if got := threadName(strings.Repeat("é", 150)); utf8.RuneCountInString(got) != 100 {
		t.Errorf("got %d characters", utf8.RuneCountInString(got))
	}
	if got := threadName(""); got != "thread" {
		t.Errorf("got %q", got)
	}
}

func TestSplitRetryAfterPartialFailure(t *testing.T) {
	long := strings.Repeat("0123456789\n", 400)
	f := &fakeDiscord{denyFiles: true, failPost: 2, replay: true}
	c, _ := newTestClient(t, f.handler(t))
	r := NewReplies(c)
	spec := core.CommentSpec{Target: "1:5", Marker: "m", Body: long}
	if _, err := r.Upsert(context.Background(), spec); err == nil {
		t.Fatal("want the failed part to fail the post")
	}
	// the retry sees only part 1 of the group: it is incomplete, so all parts are posted again
	before := len(f.posts)
	got, err := r.Upsert(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.posts)-before < 3 {
		t.Fatalf("retry posted %d messages", len(f.posts)-before)
	}
	if got.ID != "82" {
		t.Fatalf("id = %s, want the first message of the new group", got.ID)
	}
	// a second retry finds the complete group and posts nothing
	n := len(f.posts)
	again, err := r.Upsert(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.posts) != n || again.ID != "101" {
		t.Fatalf("posts %d -> %d, id %s", n, len(f.posts), again.ID)
	}
}
