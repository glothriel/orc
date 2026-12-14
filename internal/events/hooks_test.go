package events_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/events"
)

type fakeHook struct {
	res    core.HookResult
	method string
	rest   string
	body   string
}

func (f *fakeHook) ServeHook(w http.ResponseWriter, r *http.Request, rest string) core.HookResult {
	f.method, f.rest = r.Method, rest
	b, _ := io.ReadAll(r.Body)
	f.body = string(b)
	w.Header().Set("X-Hook", "1")
	return f.res
}

type fakePublisher struct {
	takes      bool
	takesErr   error
	publishErr error
	published  []core.Event
}

func (p *fakePublisher) Takes(context.Context, core.Event) (bool, error) { return p.takes, p.takesErr }
func (p *fakePublisher) Publish(_ context.Context, ev core.Event) error {
	p.published = append(p.published, ev)
	return p.publishErr
}

func TestEventHook(t *testing.T) {
	evs := []core.Event{{Type: "acme.got", Subject: "acme:x"}}
	for _, tc := range []struct {
		name      string
		method    string
		res       core.HookResult
		pub       fakePublisher
		code      int
		published int
		body      string
	}{
		{"taken", http.MethodPut, core.HookResult{Events: evs}, fakePublisher{takes: true}, http.StatusAccepted, 1, ""},
		{"not taken", http.MethodPost, core.HookResult{Events: evs}, fakePublisher{}, http.StatusAccepted, 0, ""},
		{"error status with events", http.MethodPost, core.HookResult{Events: evs, Status: 401, Message: "nope"}, fakePublisher{takes: true}, 401, 0, "nope\n"},
		{"no content", http.MethodOptions, core.HookResult{Status: 204, Message: "ignored"}, fakePublisher{takes: true}, 204, 0, ""},
		{"takes error", http.MethodPost, core.HookResult{Events: evs}, fakePublisher{takesErr: errors.New("x")}, 500, 0, "internal error\n"},
		{"publish error", http.MethodPost, core.HookResult{Events: evs}, fakePublisher{takes: true, publishErr: errors.New("x")}, 500, 1, "internal error\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hook := &fakeHook{res: tc.res}
			h := events.NewWebhooks(registry(map[string]core.Source{}), &recordingQueue{}, nil).
				WithHooks(hookRegistry(map[string]core.EventHook{"acme": hook}), &tc.pub)
			req := httptest.NewRequest(tc.method, "/hooks/acme/a/b", strings.NewReader(strings.Repeat("x", 26<<20)))
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, req)
			require.Equal(t, tc.code, rr.Code)
			require.Equal(t, tc.body, rr.Body.String())
			require.Equal(t, "1", rr.Header().Get("X-Hook"))
			require.Len(t, tc.pub.published, tc.published)
			require.Equal(t, tc.method, hook.method)
			require.Equal(t, "a/b", hook.rest)
			require.Len(t, hook.body, 26<<20, "no body limit in the handler")
		})
	}
}

func TestEventHookLeavesSourcesAlone(t *testing.T) {
	q := &recordingQueue{}
	h := events.NewWebhooks(registry(map[string]core.Source{"jira": &tokenSource{}}), q, nil).
		WithHooks(hookRegistry(map[string]core.EventHook{"acme": &fakeHook{}}), &fakePublisher{})
	for _, tc := range []struct {
		method, path string
		code         int
	}{
		{http.MethodGet, "/hooks/nope", http.StatusMethodNotAllowed},
		{http.MethodPost, "/hooks/nope", http.StatusNotFound},
		{http.MethodPost, "/hooks/jira/tok", http.StatusAccepted},
	} {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(tc.method, tc.path, nil))
		require.Equal(t, tc.code, rr.Code, tc.path)
	}
	require.Equal(t, []string{"J-1"}, q.ids())
}

func hookRegistry(m map[string]core.EventHook) core.Lookup[core.EventHook] {
	r := core.NewRegistry[core.EventHook]()
	for k, v := range m {
		_ = r.Register(k, v)
	}
	return r
}

func TestTakes(t *testing.T) {
	ctx := context.Background()
	typed := func(typ string) core.Event { return core.Event{Type: typ, Subject: "acme:x", At: t0} }
	f := newRouterFixture(t, core.Workflow{Name: "t", Hash: "h", Trigger: &core.Trigger{On: "acme.trig"}},
		core.Workflow{Name: "i", Hash: "h", Interrupt: []core.EventFilter{{Type: "acme.int"}}})

	ok, err := f.router.Takes(ctx, typed("acme.none"))
	require.NoError(t, err)
	require.False(t, ok)
	ok, err = f.router.Takes(ctx, typed("acme.trig"))
	require.NoError(t, err)
	require.True(t, ok, "a trigger lists the type")

	require.NoError(t, f.subs.Add(ctx, core.Subscription{ID: "w/1", WorkflowRunID: "w", Events: []core.EventFilter{{Type: "acme.none"}}, Since: t0}))
	ok, err = f.router.Takes(ctx, typed("acme.none"))
	require.NoError(t, err)
	require.True(t, ok, "a subscription accepts")
}
