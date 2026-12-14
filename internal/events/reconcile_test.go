package events_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/events"
	storemem "orc/internal/store/memory"
	sysmem "orc/internal/sys/memory"
)

type pipeline struct {
	clock  *sysmem.Clock
	src    *fakeSource
	inbox  *storemem.Inbox
	snaps  *storemem.Snapshots
	router *recordingRouter
	rec    *events.Reconcile
	queue  *events.Queue
	hooks  http.Handler
	poller *events.Poller
}

func newPipeline(t *testing.T, actor string) *pipeline {
	t.Helper()
	p := &pipeline{clock: sysmem.NewClock(t0), inbox: storemem.NewInbox(), snaps: storemem.NewSnapshots(), router: &recordingRouter{}}
	p.src = newFakeSource(p.clock)
	p.rec = events.NewReconcile(events.ReconcileDeps{
		Sources: registry(map[string]core.Source{"test": p.src}), Differs: registry(map[string]core.Differ{"test": labelDiffer{actor: actor}}),
		Snapshots: p.snaps, Inbox: p.inbox, Router: p.router,
	})
	p.queue = events.NewQueue(p.rec, 4, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = p.queue.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	p.hooks = events.NewWebhooks(registry(map[string]core.Source{"test": p.src}), p.queue, nil)
	p.poller = events.NewPoller("test", time.Minute, events.PollerDeps{Source: p.src, Cursors: storemem.NewCursors(), Queue: p.queue, Clock: p.clock})
	return p
}

func (p *pipeline) webhook(t *testing.T, id string) int {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/hooks/test", bytes.NewBufferString(id))
	req.Header.Set("X-Secret", "s3cret")
	rr := httptest.NewRecorder()
	p.hooks.ServeHTTP(rr, req)
	<-p.queue.Idle()
	return rr.Code
}

func (p *pipeline) poll(t *testing.T) {
	t.Helper()
	require.NoError(t, p.poller.Poll(context.Background()))
	<-p.queue.Idle()
}

func TestFirstReadRule(t *testing.T) {
	p := newPipeline(t, "alice")
	p.src.set("1", "agent", "x")
	p.poll(t)
	require.Equal(t, "test:1:test.label_added:agent,test:1:test.label_added:x", joined(p.router.keys()),
		"labels are compared with the empty set on the first read")
	p.poll(t)
	require.Len(t, p.router.keys(), 2, "nothing changed")
}

func TestWebhookAndPollerGiveOneEvent(t *testing.T) {
	p := newPipeline(t, "alice")
	p.src.set("1")
	p.poll(t) // baseline
	p.src.set("1", "agent")
	require.Equal(t, http.StatusAccepted, p.webhook(t, "1"))
	p.poll(t)
	require.Equal(t, []string{"test:1:test.label_added:agent"}, p.router.keys())
	un, err := p.inbox.Unrouted(context.Background())
	require.NoError(t, err)
	require.Empty(t, un)
}

func TestPollerCatchesLostWebhook(t *testing.T) {
	p := newPipeline(t, "alice")
	p.src.set("1")
	p.poll(t)
	p.src.set("1", "agent") // the webhook for this change never arrives
	p.clock.Advance(time.Minute)
	p.poll(t)
	require.Equal(t, []string{"test:1:test.label_added:agent"}, p.router.keys())
}

func TestWebhookResponses(t *testing.T) {
	p := newPipeline(t, "alice")
	p.src.set("1")
	for _, tc := range []struct {
		name, method, path, secret, body string
		code                             int
	}{
		{"accepted", http.MethodPost, "/hooks/test", "s3cret", "1", http.StatusAccepted},
		{"bad secret", http.MethodPost, "/hooks/test", "nope", "1", http.StatusUnauthorized},
		{"invalid", http.MethodPost, "/hooks/test", "s3cret", "", http.StatusBadRequest},
		{"unknown source", http.MethodPost, "/hooks/nope", "s3cret", "1", http.StatusNotFound},
		{"get", http.MethodGet, "/hooks/test", "s3cret", "1", http.StatusMethodNotAllowed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString(tc.body))
			req.Header.Set("X-Secret", tc.secret)
			rr := httptest.NewRecorder()
			p.hooks.ServeHTTP(rr, req)
			require.Equal(t, tc.code, rr.Code)
		})
	}
}

// tokenSource checks the path token passed in X-Orc-Hook-Token.
type tokenSource struct{ fakeSource }

func (s *tokenSource) Webhook(_ context.Context, headers map[string][]string, _ []byte) ([]core.EntityRef, error) {
	if http.Header(headers).Get(events.HookTokenHeader) != "tok" {
		return nil, core.ErrUnauthorized
	}
	return []core.EntityRef{ref("J-1")}, nil
}

func TestWebhookPathToken(t *testing.T) {
	q := &recordingQueue{}
	h := events.NewWebhooks(registry(map[string]core.Source{"jira": &tokenSource{}}), q, nil)
	for path, code := range map[string]int{"/hooks/jira/tok": http.StatusAccepted, "/hooks/jira/bad": http.StatusUnauthorized, "/hooks/jira": http.StatusUnauthorized} {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		req.Header.Set(events.HookTokenHeader, "tok") // a client cannot inject the token
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		require.Equal(t, code, rr.Code, path)
	}
	require.Equal(t, []string{"J-1"}, q.ids())
}

func TestReconcileErrors(t *testing.T) {
	ctx := context.Background()
	p := newPipeline(t, "alice")
	require.ErrorIs(t, p.rec.Reconcile(ctx, core.EntityRef{Source: "nope"}), core.ErrNotFound)
	noDiffer := events.NewReconcile(events.ReconcileDeps{Sources: registry(map[string]core.Source{"test": p.src}),
		Differs: registry(map[string]core.Differ{}), Snapshots: p.snaps, Inbox: p.inbox, Router: p.router})
	require.ErrorIs(t, noDiffer.Reconcile(ctx, ref("1")), core.ErrNotFound)
	require.ErrorIs(t, p.rec.Reconcile(ctx, ref("missing")), core.ErrNotFound, "fetch error")
}

// TestRouteUnroutedAfterCrash: a route failure leaves events unrouted;
// RouteUnrouted (CP start) routes them.
func TestRouteUnroutedAfterCrash(t *testing.T) {
	ctx := context.Background()
	p := newPipeline(t, "alice")
	p.src.set("1", "agent")
	p.router.err = errors.New("crash")
	require.Error(t, p.rec.Reconcile(ctx, ref("1")))
	require.Empty(t, p.router.keys())
	p.router.err = nil
	require.NoError(t, p.rec.Reconcile(ctx, ref("1")))
	require.Empty(t, p.router.keys(), "the snapshot was stored: no new event")
	require.NoError(t, p.rec.RouteUnrouted(ctx))
	require.Equal(t, []string{"test:1:test.label_added:agent"}, p.router.keys())
	require.NoError(t, p.rec.RouteUnrouted(ctx))
	require.Len(t, p.router.keys(), 1)
}

func TestPollerRunAndCursor(t *testing.T) {
	clock := sysmem.NewClock(t0)
	src := newFakeSource(clock)
	cursors := storemem.NewCursors()
	q := &recordingQueue{}
	p := events.NewPoller("test", time.Minute, events.PollerDeps{Source: src, Cursors: cursors, Queue: q, Clock: clock})
	src.set("1")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = p.Run(ctx); close(done) }()
	clock.BlockUntil(1)
	require.Equal(t, []string{"1"}, q.ids())
	c, err := cursors.Get(ctx, "poll:test")
	require.NoError(t, err)
	require.True(t, c.At.Equal(t0.Add(-2*time.Minute)))
	src.set("2")
	clock.Advance(time.Minute)
	clock.BlockUntil(1)
	require.Equal(t, []string{"1", "2"}, q.ids())
	cancel()
	<-done
}

// TestPublish: an event raised inside orc goes to the inbox and is routed
// once; a duplicate is neither stored nor routed again.
func TestPublish(t *testing.T) {
	ctx := context.Background()
	p := newPipeline(t, "alice")
	e := core.Event{Type: core.ChatFeedbackEvent, DedupeKey: "chat:c:1", At: t0, WorkflowRun: "i"}
	require.NoError(t, p.rec.Publish(ctx, e))
	require.NoError(t, p.rec.Publish(ctx, e))
	require.Equal(t, []string{"chat:c:1"}, p.router.keys())
	un, err := p.inbox.Unrouted(ctx)
	require.NoError(t, err)
	require.Empty(t, un, "marked routed")
	p.router.err = errors.New("down")
	require.Error(t, p.rec.Publish(ctx, core.Event{Type: core.ChatFeedbackEvent, DedupeKey: "chat:c:2", At: t0}))
}

// challengeSource answers a challenge when the body is "challenge".
type challengeSource struct{ fakeSource }

func (s *challengeSource) Challenge(_ map[string][]string, body []byte) ([]byte, bool, error) {
	switch string(body) {
	case "challenge":
		return []byte("pong"), true, nil
	case "unsigned":
		return nil, false, fmt.Errorf("signature: %w", core.ErrUnauthorized)
	case "broken":
		return nil, false, errors.New("bad json")
	}
	return nil, false, nil
}

func TestWebhookChallenge(t *testing.T) {
	q := &recordingQueue{}
	h := events.NewWebhooks(registry(map[string]core.Source{"c": &challengeSource{}, "plain": &tokenSource{}}), q, nil)
	for _, tc := range []struct {
		path, body, answer string
		code               int
	}{
		{"/hooks/c", "challenge", "pong", http.StatusOK},
		{"/hooks/c", "unsigned", "", http.StatusUnauthorized},
		{"/hooks/c", "broken", "", http.StatusBadRequest},
		{"/hooks/plain/tok", "challenge", "", http.StatusAccepted},
	} {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, tc.path, bytes.NewBufferString(tc.body)))
		require.Equal(t, tc.code, rr.Code, tc.body)
		if tc.answer != "" {
			require.Equal(t, tc.answer, rr.Body.String())
		}
	}
	require.Equal(t, []string{"J-1"}, q.ids(), "a challenge enqueues nothing")
}
