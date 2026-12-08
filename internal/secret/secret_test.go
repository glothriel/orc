package secret_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"orc/internal/secret"
	sysmem "orc/internal/sys/memory"
)

type fakeStore struct {
	calls atomic.Int32
	mu    sync.Mutex
	val   string
	err   error
	block chan struct{}
}

func (f *fakeStore) Get(_ context.Context, key string) (string, error) {
	f.calls.Add(1)
	if f.block != nil {
		<-f.block
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.val + key, f.err
}

func newResolver() (*secret.Resolver, *sysmem.Clock) {
	c := sysmem.NewClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	return secret.NewResolver(c), c
}

func TestParse(t *testing.T) {
	for _, tc := range []struct {
		in         string
		store, key string
		bad        bool
	}{
		{"env:A", "env", "A", false},
		{"op:v/i/f:x", "op", "v/i/f:x", false},
		{"NAME", "", "", true},
		{":k", "", "", true},
		{"env:", "", "", true},
		{"", "", "", true},
	} {
		r, err := secret.Parse(tc.in)
		if (err != nil) != tc.bad || r.Store != tc.store || r.Key != tc.key {
			t.Errorf("Parse(%q) = %+v, %v", tc.in, r, err)
		}
	}
}

func TestParseEnv(t *testing.T) {
	if n, err := secret.ParseEnv("env:X"); err != nil || n != "X" {
		t.Fatal(n, err)
	}
	for _, in := range []string{"X", "bwserve:x", "env:"} {
		if _, err := secret.ParseEnv(in); err == nil {
			t.Errorf("ParseEnv(%q) accepted", in)
		}
	}
}

func TestEnv(t *testing.T) {
	r, _ := newResolver()
	t.Setenv("ORC_T_SECRET", "v1")
	if v, err := r.Resolve(context.Background(), "env:ORC_T_SECRET"); err != nil || v != "v1" {
		t.Fatal(v, err)
	}
	t.Setenv("ORC_T_SECRET", "v2") // not cached
	if v, _ := r.Resolve(context.Background(), "env:ORC_T_SECRET"); v != "v2" {
		t.Fatal(v)
	}
	t.Setenv("ORC_T_SECRET", "")
	_, err := r.Resolve(context.Background(), "env:ORC_T_SECRET")
	if err == nil || !strings.Contains(err.Error(), "ORC_T_SECRET") {
		t.Fatal(err)
	}
}

func TestUnregistered(t *testing.T) {
	r, _ := newResolver()
	_, err := r.Resolve(context.Background(), "op:a/b/c")
	if err == nil || !strings.Contains(err.Error(), `"op"`) {
		t.Fatal(err)
	}
	if _, err := r.Resolve(context.Background(), "bare"); err == nil {
		t.Fatal("bare accepted")
	}
}

func TestTTLAndNoStale(t *testing.T) {
	ctx := context.Background()
	r, clock := newResolver()
	s := &fakeStore{val: "a-"}
	r.Register("op", s, time.Minute)

	for range 3 {
		if v, err := r.Resolve(ctx, "op:k"); err != nil || v != "a-k" {
			t.Fatal(v, err)
		}
	}
	if s.calls.Load() != 1 {
		t.Fatalf("calls = %d", s.calls.Load())
	}
	s.mu.Lock()
	s.val = "b-"
	s.mu.Unlock()
	clock.Advance(59 * time.Second)
	if v, _ := r.Resolve(ctx, "op:k"); v != "a-k" {
		t.Fatal(v)
	}
	clock.Advance(2 * time.Second)
	if v, _ := r.Resolve(ctx, "op:k"); v != "b-k" {
		t.Fatal(v)
	}
	// Failed re-fetch: error, never the old value, and the next use retries.
	s.mu.Lock()
	s.err = errors.New("down")
	s.mu.Unlock()
	clock.Advance(2 * time.Minute)
	v, err := r.Resolve(ctx, "op:k")
	if err == nil || v != "" || !strings.Contains(err.Error(), "down") {
		t.Fatal(v, err)
	}
	if _, err := r.Resolve(ctx, "op:k"); err == nil {
		t.Fatal("stale value served")
	}
	s.mu.Lock()
	s.err = nil
	s.mu.Unlock()
	clock.Advance(secret.FailureTTL)
	if v, err := r.Resolve(ctx, "op:k"); err != nil || v != "b-k" {
		t.Fatal(v, err)
	}
}

func TestFailureRemembered(t *testing.T) {
	r, clock := newResolver()
	s := &fakeStore{err: errors.New("down")}
	r.Register("op", s, time.Minute)
	ctx := context.Background()
	for range 3 {
		if _, err := r.Resolve(ctx, "op:k"); err == nil || !strings.Contains(err.Error(), "down") {
			t.Fatal(err)
		}
	}
	if n := s.calls.Load(); n != 1 {
		t.Fatalf("store called %d times within the failure TTL", n)
	}
	clock.Advance(secret.FailureTTL)
	if _, err := r.Resolve(ctx, "op:k"); err == nil {
		t.Fatal("want error")
	}
	if n := s.calls.Load(); n != 2 {
		t.Fatalf("store called %d times after the failure TTL", n)
	}
}

func TestCoalescing(t *testing.T) {
	r, _ := newResolver()
	s := &fakeStore{val: "x-", block: make(chan struct{})}
	r.Register("op", s, time.Minute)
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if v, err := r.Resolve(context.Background(), "op:k"); err != nil || v != "x-k" {
				t.Error(v, err)
			}
		}()
	}
	for s.calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	close(s.block)
	wg.Wait()
	if s.calls.Load() != 1 {
		t.Fatalf("calls = %d", s.calls.Load())
	}
}

func TestResolveContextCancel(t *testing.T) {
	r, _ := newResolver()
	s := &fakeStore{block: make(chan struct{})}
	r.Register("op", s, time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.Resolve(ctx, "op:k"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	close(s.block)
}

func TestChecker(t *testing.T) {
	c := secret.NewChecker([]string{"op", "bwserve"}, []string{"op"})
	for _, ok := range []string{"env:A", "op:v/i/f"} {
		if err := c.Check(ok); err != nil {
			t.Errorf("Check(%q): %v", ok, err)
		}
	}
	for ref, want := range map[string]string{
		"NAME":       "bare name",
		"x:k":        "env, bwserve, op",
		"bwserve:id": "plugins.bwserve",
		"env:":       "empty key",
		"":           "bare name",
	} {
		err := c.Check(ref)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Check(%q) = %v, want %q", ref, err, want)
		}
	}
	if err := c.CheckEnv("env:A"); err != nil {
		t.Error(err)
	}
	if err := c.CheckEnv("op:a"); err == nil {
		t.Error("CheckEnv accepted op")
	}
}

func TestCheckerNotBuilt(t *testing.T) {
	reason := "this orc was built without the op store: rebuild with -tags op"
	for _, configured := range [][]string{nil, {"op"}} {
		c := secret.NewChecker([]string{"op"}, configured).WithNotBuilt(map[string]string{"op": reason})
		err := c.Check("op:v/i/f")
		if err == nil || !strings.Contains(err.Error(), "-tags op") || strings.Contains(err.Error(), "unknown store") {
			t.Errorf("configured %v: %v", configured, err)
		}
	}
	// without the unknown store the reason still wins
	c := secret.NewChecker(nil, nil).WithNotBuilt(map[string]string{"op": reason})
	if err := c.Check("op:x"); err == nil || !strings.Contains(err.Error(), "-tags op") {
		t.Error(err)
	}
}
