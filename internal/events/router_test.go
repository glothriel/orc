package events_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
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

func issueDef(match map[string]any) core.Workflow {
	return core.Workflow{Name: "issue", Hash: "h1", Trigger: &core.Trigger{On: "jira.label_added", Match: match}}
}

type routerFixture struct {
	host         *mocks.MockHost
	starter      *mocks.MockStarter
	subs         *storemem.Subscriptions
	workflowRuns *storemem.WorkflowRuns
	router       *events.EventRouter
}

func newRouterFixture(t *testing.T, defs ...core.Workflow) *routerFixture {
	t.Helper()
	ctrl := gomock.NewController(t)
	f := &routerFixture{host: mocks.NewMockHost(ctrl), starter: mocks.NewMockStarter(ctrl),
		subs: storemem.NewSubscriptions(), workflowRuns: storemem.NewWorkflowRuns()}
	f.router = events.NewRouter(events.RouterDeps{Subscriptions: f.subs, Host: f.host, Triggers: events.NewTriggerIndex(defs),
		WorkflowRuns: f.workflowRuns, Locks: f.workflowRuns, Starter: f.starter, Eval: expr.New(0)})
	return f
}

func labelEvent() core.Event {
	return ev("jira.label_added", "jira:ABC-1", "jira:ABC-1:jira.label_added:agent@t", map[string]any{"issue": "ABC-1", "label": "agent"})
}

func TestTriggerStartsWorkflowRun(t *testing.T) {
	ctx := context.Background()
	f := newRouterFixture(t, issueDef(map[string]any{"label": "agent", "author": "humans"}), core.Workflow{Name: "other", Hash: "h2"})
	e := labelEvent()
	id := events.TriggeredID("issue", e)
	require.Regexp(t, `^issue/jira:ABC-1/[0-9a-f]{8}$`, id)
	f.starter.EXPECT().Start(ctx, gomock.Any()).DoAndReturn(func(_ context.Context, req core.StartRequest) (string, error) {
		require.Equal(t, "issue", req.Workflow)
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
// a triggered workflow, even when its type and match fit.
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
	require.NoError(t, f.workflowRuns.Create(ctx, core.WorkflowRun{ID: "issue/jira:ABC-1/aaaaaaaa", WorkflowName: "issue",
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

type validatorFunc func(core.Workflow, map[string]any) error

func (f validatorFunc) ValidateInput(d core.Workflow, in map[string]any) error { return f(d, in) }

func TestStarter(t *testing.T) {
	ctx := context.Background()
	ctrl := gomock.NewController(t)
	host := mocks.NewMockHost(ctrl)
	defs := storemem.NewWorkflows()
	require.NoError(t, defs.Put(ctx, core.Workflow{Name: "smoke", Hash: "h1"}))
	valid := validatorFunc(func(_ core.Workflow, in map[string]any) error {
		if in["bad"] != nil {
			return errors.New("bad is not allowed")
		}
		return nil
	})
	s := events.NewStarter(events.StarterDeps{Defs: defs, Validator: valid, Host: host, IDs: sysmem.NewIDGen("abcdefghijk")})

	host.EXPECT().Start(ctx, core.RunInput{WorkflowRunID: "smoke/abcdefgh", WorkflowHash: "h1", Input: map[string]any{}, Subject: "s"}).Return(nil)
	id, err := s.Start(ctx, core.StartRequest{Workflow: "smoke", Subject: "s"})
	require.NoError(t, err)
	require.Equal(t, "smoke/abcdefgh", id)

	host.EXPECT().Start(ctx, core.RunInput{WorkflowRunID: "fixed", WorkflowHash: "h1", Input: map[string]any{"a": 1}}).Return(nil)
	id, err = s.Start(ctx, core.StartRequest{Workflow: "smoke", Input: map[string]any{"a": 1}, WorkflowRunID: "fixed"})
	require.NoError(t, err)
	require.Equal(t, "fixed", id)

	short := events.NewStarter(events.StarterDeps{Defs: defs, Validator: valid, Host: host, IDs: sysmem.NewIDGen("x")})
	host.EXPECT().Start(ctx, gomock.Any()).Return(errors.New("host down"))
	_, err = short.Start(ctx, core.StartRequest{Workflow: "smoke"})
	require.Error(t, err)

	_, err = s.Start(ctx, core.StartRequest{Workflow: "nope"})
	require.ErrorIs(t, err, core.ErrNotFound)
	_, err = s.Start(ctx, core.StartRequest{Workflow: "smoke", Input: map[string]any{"bad": true}})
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
		Events: []core.EventFilter{{Type: "github.pr_comment_added", Match: map[string]any{"author": "humans"}}}}))
	e := core.Event{Type: "github.pr_comment_added", Actor: core.Actor{Login: "mallory", Untrusted: true}, At: t0}
	require.NoError(t, f.router.Route(ctx, e)) // no Send expected
	ok, err := f.router.Accepting(ctx, e)
	require.NoError(t, err)
	require.False(t, ok)
}

type interrupterFunc func(ctx context.Context, id string, cause core.InterruptCause) error

func (f interrupterFunc) Interrupt(ctx context.Context, id string, cause core.InterruptCause) error {
	return f(ctx, id, cause)
}

func interruptFixture(t *testing.T, fn interrupterFunc, filters ...core.EventFilter) *routerFixture {
	t.Helper()
	f := newRouterFixture(t)
	defs := []core.Workflow{{Name: "issue", Hash: "h1", Interrupt: filters}}
	f.router = events.NewRouter(events.RouterDeps{Subscriptions: f.subs, Host: f.host, Triggers: events.NewTriggerIndex(nil),
		Interrupts: events.NewInterruptIndex(defs), Interrupter: fn, WorkflowRuns: f.workflowRuns, Starter: f.starter, Eval: expr.New(0)})
	return f
}

func addRunning(t *testing.T, f *routerFixture, id, subject string) {
	t.Helper()
	require.NoError(t, f.workflowRuns.Create(context.Background(), core.WorkflowRun{ID: id, WorkflowName: "issue", Subject: subject,
		Status: core.WorkflowRunRunning, CreatedAt: t0}))
}

func closedEvent() core.Event {
	return ev("github.issue_closed", "github:org/api#1", "github:org/api#1:github.issue_closed:t", map[string]any{"number": 1})
}

func TestInterruptSkipsSubscriptionsOfInterruptedRuns(t *testing.T) {
	ctx := context.Background()
	var got []string
	var cause core.InterruptCause
	f := interruptFixture(t, func(_ context.Context, id string, c core.InterruptCause) error {
		got, cause = append(got, id), c
		return nil
	}, core.EventFilter{Type: "github.issue_closed", Match: map[string]any{"author": "humans"}})
	addRunning(t, f, "r1", "github:org/api#1")
	addRunning(t, f, "r2", "github:org/api#2")
	for _, id := range []string{"r1", "r3"} {
		require.NoError(t, f.subs.Add(ctx, core.Subscription{ID: id + "/w/1", WorkflowRunID: id, Events: []core.EventFilter{{Type: "github.issue_closed"}}, Since: t0}))
	}
	e := closedEvent()
	f.host.EXPECT().Send(ctx, "r3", "event:r3/w/1", e).Return(nil) // r1 is interrupted: no Send
	require.NoError(t, f.router.Route(ctx, e))
	require.Equal(t, []string{"r1"}, got, "only the workflow run of the subject")
	require.Equal(t, core.InterruptCause{Type: "github.issue_closed", Subject: "github:org/api#1", DedupeKey: e.DedupeKey, Actor: "alice"}, cause)
}

func TestInterruptNoMatch(t *testing.T) {
	ctx := context.Background()
	f := interruptFixture(t, func(context.Context, string, core.InterruptCause) error {
		t.Fatal("no interrupt expected")
		return nil
	}, core.EventFilter{Type: "github.issue_closed", Match: map[string]any{"author": "humans"}})
	addRunning(t, f, "r1", "github:org/api#1")
	bot := closedEvent()
	bot.Actor.Bot = true
	require.NoError(t, f.router.Route(ctx, bot), "match fails")
	other := closedEvent()
	other.Type = "github.issue_label_added"
	require.NoError(t, f.router.Route(ctx, other), "another type")
	directed := closedEvent()
	directed.WorkflowRun = "r1"
	require.NoError(t, f.router.Route(ctx, directed), "a directed event")
}

func TestInterruptEndedAndErrors(t *testing.T) {
	ctx := context.Background()
	var err error
	f := interruptFixture(t, func(context.Context, string, core.InterruptCause) error { return err }, core.EventFilter{Type: "github.issue_closed"})
	addRunning(t, f, "r1", "github:org/api#1")
	require.NoError(t, f.subs.Add(ctx, core.Subscription{ID: "r1/w/1", WorkflowRunID: "r1", Events: []core.EventFilter{{Type: "github.issue_closed"}}, Since: t0}))
	e := closedEvent()

	err = fmt.Errorf("interrupt r1: %w", core.ErrWorkflowRunEnded)
	f.host.EXPECT().Send(ctx, "r1", "event:r1/w/1", e).Return(nil)
	require.NoError(t, f.router.Route(ctx, e), "an ended workflow run is skipped")

	err = errors.New("db down")
	require.Error(t, f.router.Route(ctx, e), "other errors fail routing")
}

func lockDef(lock string) core.Workflow {
	return core.Workflow{Name: "incident", Hash: "h1", Trigger: &core.Trigger{On: "jira.label_added", Lock: lock}}
}

func lockEvent(subject, key, incident string) core.Event {
	return ev("jira.label_added", subject, key, map[string]any{"incident": incident})
}

// startRecording expects Start and records the workflow run as running, as the
// engine's init step does.
func (f *routerFixture) startRecording(t *testing.T, ctx context.Context) {
	t.Helper()
	f.starter.EXPECT().Start(ctx, gomock.Any()).DoAndReturn(func(_ context.Context, req core.StartRequest) (string, error) {
		return req.WorkflowRunID, f.workflowRuns.Create(ctx, core.WorkflowRun{ID: req.WorkflowRunID, WorkflowName: req.Workflow,
			Subject: req.Subject, Status: core.WorkflowRunRunning, CreatedAt: t0})
	})
}

func TestTriggerLockCollapsesOnKeyNotSubject(t *testing.T) {
	ctx := context.Background()
	f := newRouterFixture(t, lockDef("{{event.data.incident}}"))
	f.startRecording(t, ctx)
	a := lockEvent("jira:A-1", "k1", "inc-1")
	require.NoError(t, f.router.Route(ctx, a))

	require.NoError(t, f.router.Route(ctx, lockEvent("jira:A-2", "k2", "inc-1")), "same key, other subject: no Start")

	f.startRecording(t, ctx)
	require.NoError(t, f.router.Route(ctx, lockEvent("jira:A-1", "k3", "inc-2")), "other key, same subject: starts")

	require.NoError(t, f.workflowRuns.Finish(ctx, events.TriggeredID("incident", a), core.WorkflowRunEnd{Status: core.WorkflowRunSuccess, At: t0}))
	f.startRecording(t, ctx)
	require.NoError(t, f.router.Route(ctx, lockEvent("jira:A-3", "k4", "inc-1")), "the holder ended: starts again")
}

func TestTriggerLockConcurrentStartsOne(t *testing.T) {
	ctx := context.Background()
	f := newRouterFixture(t, lockDef("incident"))
	f.starter.EXPECT().Start(ctx, gomock.Any()).Return("x", nil).Times(1)
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			require.NoError(t, f.router.Route(ctx, lockEvent(fmt.Sprintf("jira:A-%d", i), fmt.Sprintf("k%d", i), "inc")))
		}()
	}
	wg.Wait()
}

func TestTriggerLockUnusableKeyStartsNothing(t *testing.T) {
	ctx := context.Background()
	for name, lock := range map[string]string{"render failure": "{{nope.x}}", "empty": "{{event.data.missing}}", "blank": "{{' '}}", "number": "{{1}}"} {
		t.Run(name, func(t *testing.T) {
			f := newRouterFixture(t, lockDef(lock))
			require.NoError(t, f.router.Route(ctx, lockEvent("jira:A-1", "k", "inc")), "no Start expected")
		})
	}
}

func TestTriggerLockReleasedWhenStartFails(t *testing.T) {
	ctx := context.Background()
	f := newRouterFixture(t, lockDef("incident"))
	f.starter.EXPECT().Start(ctx, gomock.Any()).Return("", errors.New("db down"))
	require.Error(t, f.router.Route(ctx, lockEvent("jira:A-1", "k1", "inc")))

	f.starter.EXPECT().Start(ctx, gomock.Any()).Return("x", nil)
	require.NoError(t, f.router.Route(ctx, lockEvent("jira:A-2", "k2", "inc")), "the claim was released")
}

func TestTriggerLockSkippedStillDeliversToWaitingRun(t *testing.T) {
	ctx := context.Background()
	f := newRouterFixture(t, lockDef("incident"))
	f.startRecording(t, ctx)
	require.NoError(t, f.router.Route(ctx, lockEvent("jira:A-1", "k1", "inc")))

	require.NoError(t, f.subs.Add(ctx, core.Subscription{ID: "w1/w/1", WorkflowRunID: "w1", Events: []core.EventFilter{{Type: "jira.label_added"}}, Since: t0}))
	e := lockEvent("jira:A-2", "k2", "inc")
	f.host.EXPECT().Send(ctx, "w1", "event:w1/w/1", e).Return(nil)
	require.NoError(t, f.router.Route(ctx, e), "the trigger is skipped, the waiting run gets the event")
}
