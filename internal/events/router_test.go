package events_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"orc/internal/core"
	"orc/internal/events"
	"orc/internal/events/mocks"
	"orc/internal/expr"
	storemem "orc/internal/store/memory"
	sysmem "orc/internal/sys/memory"
)

func issueDef(match map[string]any) core.Definition {
	return core.Definition{Name: "issue", Hash: "h1", Trigger: &core.Trigger{On: "jira.label_added", Match: match}}
}

type routerFixture struct {
	host         *mocks.MockHost
	starter      *mocks.MockStarter
	subs         *storemem.Subscriptions
	workflowRuns *storemem.WorkflowRuns
	router       *events.EventRouter
}

func newRouterFixture(t *testing.T, defs ...core.Definition) *routerFixture {
	t.Helper()
	ctrl := gomock.NewController(t)
	f := &routerFixture{host: mocks.NewMockHost(ctrl), starter: mocks.NewMockStarter(ctrl),
		subs: storemem.NewSubscriptions(), workflowRuns: storemem.NewWorkflowRuns()}
	f.router = events.NewRouter(events.RouterDeps{Subscriptions: f.subs, Host: f.host, Triggers: events.NewTriggerIndex(defs),
		WorkflowRuns: f.workflowRuns, Starter: f.starter, Eval: expr.New(0)})
	return f
}

func labelEvent() core.Event {
	return ev("jira.label_added", "jira:ABC-1", "jira:ABC-1:jira.label_added:agent@t", map[string]any{"issue": "ABC-1", "label": "agent"})
}

func TestTriggerStartsWorkflowRun(t *testing.T) {
	ctx := context.Background()
	f := newRouterFixture(t, issueDef(map[string]any{"label": "agent", "author": "humans"}), core.Definition{Name: "other", Hash: "h2"})
	e := labelEvent()
	id := events.TriggeredID("issue", e)
	require.Regexp(t, `^issue/jira:ABC-1/[0-9a-f]{8}$`, id)
	f.starter.EXPECT().Start(ctx, gomock.Any()).DoAndReturn(func(_ context.Context, req core.StartRequest) (string, error) {
		require.Equal(t, "issue", req.Definition)
		require.Equal(t, "jira:ABC-1", req.Subject)
		require.Equal(t, id, req.WorkflowRunID)
		require.Equal(t, "jira:ABC-1", req.Input["subject"])
		evIn := req.Input["event"].(map[string]any)
		require.Equal(t, "agent", evIn["data"].(map[string]any)["label"])
		require.Equal(t, "alice", evIn["actor"].(map[string]any)["login"])
		return id, nil
	})
	require.NoError(t, f.router.Route(ctx, e))

	other := e
	other.Data = map[string]any{"label": "other"}
	require.NoError(t, f.router.Route(ctx, other), "match fails: no start")
	bot := e
	bot.Actor.Bot = true
	require.NoError(t, f.router.Route(ctx, bot), "author: humans rejects a bot")
}

// TestDirectedEventStartsNothing: an event for one workflow run never starts
// a triggered definition, even when its type and match fit.
func TestDirectedEventStartsNothing(t *testing.T) {
	ctx := context.Background()
	f := newRouterFixture(t, issueDef(map[string]any{"label": "agent"}))
	e := labelEvent()
	e.WorkflowRun = "some/workflow run"
	require.NoError(t, f.router.Route(ctx, e), "no Start expected")
}

func TestTriggerDoesNotStartSecondWorkflowRun(t *testing.T) {
	ctx := context.Background()
	f := newRouterFixture(t, issueDef(map[string]any{"label": "agent"}))
	require.NoError(t, f.workflowRuns.Create(ctx, core.WorkflowRun{ID: "issue/jira:ABC-1/aaaaaaaa", DefinitionName: "issue",
		Subject: "jira:ABC-1", Status: core.WorkflowRunRunning, CreatedAt: t0}))
	require.NoError(t, f.router.Route(ctx, labelEvent()), "an active workflow run: no Start expected")

	require.NoError(t, f.workflowRuns.Finish(ctx, "issue/jira:ABC-1/aaaaaaaa", core.WorkflowRunEnd{Status: core.WorkflowRunSuccess, At: t0}))
	f.starter.EXPECT().Start(ctx, gomock.Any()).Return("x", nil)
	require.NoError(t, f.router.Route(ctx, labelEvent()), "the workflow run finished: a new one starts")
}

func TestTriggerTemplatedMatchAndErrors(t *testing.T) {
	ctx := context.Background()
	f := newRouterFixture(t, issueDef(map[string]any{"label": "{{event.data.issue == 'ABC-1' ? 'agent' : 'no'}}"}))
	f.starter.EXPECT().Start(ctx, gomock.Any()).Return("x", nil)
	require.NoError(t, f.router.Route(ctx, labelEvent()))

	f.starter.EXPECT().Start(ctx, gomock.Any()).Return("", core.ErrInvalidInput)
	e := labelEvent()
	e.DedupeKey = "k2"
	require.NoError(t, f.router.Route(ctx, e), "rejected input is logged")

	f.starter.EXPECT().Start(ctx, gomock.Any()).Return("", errors.New("db down"))
	require.Error(t, f.router.Route(ctx, e))

	bad := newRouterFixture(t, issueDef(map[string]any{"label": "{{nope.x}}"}))
	require.NoError(t, bad.router.Route(ctx, labelEvent()), "a broken match is logged")
}

func TestRouteToSubscriptions(t *testing.T) {
	ctx := context.Background()
	f := newRouterFixture(t)
	require.NoError(t, f.subs.Add(ctx, core.Subscription{ID: "i1/w/1", WorkflowRunID: "i1", Events: []core.EventFilter{{Type: "jira.label_added"}}, Since: t0}))
	require.NoError(t, f.subs.Add(ctx, core.Subscription{ID: "i2/w/1", WorkflowRunID: "i2",
		Events: []core.EventFilter{{Type: "jira.label_added", Match: map[string]any{"label": "other"}}}, Since: t0}))
	require.NoError(t, f.subs.Add(ctx, core.Subscription{ID: "i3/w/1", WorkflowRunID: "i3", Events: []core.EventFilter{{Type: "jira.label_added"}}, Since: t0}))
	e := labelEvent()
	f.host.EXPECT().Send(ctx, "i1", "event:i1/w/1", e).Return(nil)
	f.host.EXPECT().Send(ctx, "i3", "event:i3/w/1", e).Return(core.ErrNotFound)
	require.NoError(t, f.router.Route(ctx, e), "a missing workflow run is dropped")

	f.host.EXPECT().Send(ctx, "i1", "event:i1/w/1", e).Return(errors.New("db down"))
	require.Error(t, f.router.Route(ctx, e))
}

type validatorFunc func(core.Definition, map[string]any) error

func (f validatorFunc) ValidateInput(d core.Definition, in map[string]any) error { return f(d, in) }

func TestStarter(t *testing.T) {
	ctx := context.Background()
	ctrl := gomock.NewController(t)
	host := mocks.NewMockHost(ctrl)
	defs := storemem.NewDefinitions()
	require.NoError(t, defs.Put(ctx, core.Definition{Name: "smoke", Hash: "h1"}))
	valid := validatorFunc(func(_ core.Definition, in map[string]any) error {
		if in["bad"] != nil {
			return errors.New("bad is not allowed")
		}
		return nil
	})
	s := events.NewStarter(events.StarterDeps{Defs: defs, Validator: valid, Host: host, IDs: sysmem.NewIDGen("abcdefghijk")})

	host.EXPECT().Start(ctx, core.RunInput{WorkflowRunID: "smoke/abcdefgh", DefinitionHash: "h1", Input: map[string]any{}, Subject: "s"}).Return(nil)
	id, err := s.Start(ctx, core.StartRequest{Definition: "smoke", Subject: "s"})
	require.NoError(t, err)
	require.Equal(t, "smoke/abcdefgh", id)

	host.EXPECT().Start(ctx, core.RunInput{WorkflowRunID: "fixed", DefinitionHash: "h1", Input: map[string]any{"a": 1}}).Return(nil)
	id, err = s.Start(ctx, core.StartRequest{Definition: "smoke", Input: map[string]any{"a": 1}, WorkflowRunID: "fixed"})
	require.NoError(t, err)
	require.Equal(t, "fixed", id)

	short := events.NewStarter(events.StarterDeps{Defs: defs, Validator: valid, Host: host, IDs: sysmem.NewIDGen("x")})
	host.EXPECT().Start(ctx, gomock.Any()).Return(errors.New("host down"))
	_, err = short.Start(ctx, core.StartRequest{Definition: "smoke"})
	require.Error(t, err)

	_, err = s.Start(ctx, core.StartRequest{Definition: "nope"})
	require.ErrorIs(t, err, core.ErrNotFound)
	_, err = s.Start(ctx, core.StartRequest{Definition: "smoke", Input: map[string]any{"bad": true}})
	require.ErrorIs(t, err, core.ErrInvalidInput)
}

func TestAccepting(t *testing.T) {
	ctx := context.Background()
	f := newRouterFixture(t)
	fb := core.Event{Type: core.ChatFeedbackEvent, At: t0, WorkflowRun: "i"}
	ok, err := f.router.Accepting(ctx, fb)
	require.NoError(t, err)
	require.False(t, ok, "nothing waits")
	require.NoError(t, f.subs.Add(ctx, core.Subscription{ID: "j/w/1", WorkflowRunID: "j", Events: []core.EventFilter{{Type: core.ChatFeedbackEvent}}, Since: t0}))
	ok, err = f.router.Accepting(ctx, fb)
	require.NoError(t, err)
	require.False(t, ok, "another workflow run waits")
	require.NoError(t, f.subs.Add(ctx, core.Subscription{ID: "i/w/1", WorkflowRunID: "i", Events: []core.EventFilter{{Type: core.ChatFeedbackEvent}}, Since: t0}))
	ok, err = f.router.Accepting(ctx, fb)
	require.NoError(t, err)
	require.True(t, ok)
}

func TestRouteUntrustedCommentWakesNoWaiter(t *testing.T) {
	ctx := context.Background()
	f := newRouterFixture(t)
	require.NoError(t, f.subs.Add(ctx, core.Subscription{ID: "i1/w/1", WorkflowRunID: "i1", Since: t0,
		Events: []core.EventFilter{{Type: "pr.comment_added", Match: map[string]any{"author": "humans"}}}}))
	e := core.Event{Type: "pr.comment_added", Actor: core.Actor{Login: "mallory", Untrusted: true}, At: t0}
	require.NoError(t, f.router.Route(ctx, e)) // no Send expected
	ok, err := f.router.Accepting(ctx, e)
	require.NoError(t, err)
	require.False(t, ok)
}
