package events_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"orc/internal/core"
	"orc/internal/events"
	"orc/internal/events/mocks"
	storemem "orc/internal/store/memory"
	sysmem "orc/internal/sys/memory"
)

type schedFixture struct {
	clock   *sysmem.Clock
	starter *mocks.MockStarter
	runs    *storemem.WorkflowRuns
	started chan core.StartRequest
	cancel  context.CancelFunc
	done    chan struct{}
}

func newSched(t *testing.T, start time.Time, tr core.Trigger) *schedFixture {
	t.Helper()
	f := &schedFixture{clock: sysmem.NewClock(start), starter: mocks.NewMockStarter(gomock.NewController(t)),
		runs: storemem.NewWorkflowRuns(), started: make(chan core.StartRequest, 10), done: make(chan struct{})}
	f.starter.EXPECT().Start(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, req core.StartRequest) (string, error) {
		f.started <- req
		return req.WorkflowRunID, nil
	}).AnyTimes()
	return f
}

func (f *schedFixture) run(t *testing.T, tr core.Trigger, starter events.Starter) {
	ctx, cancel := context.WithCancel(context.Background())
	f.cancel = cancel
	s := events.NewScheduler(events.SchedulerDeps{Workflows: []core.Workflow{
		{Name: "nightly", Trigger: &tr}, {Name: "plain"}},
		Starter: starter, ActiveWorkflowRuns: f.runs, Clock: f.clock})
	go func() { defer close(f.done); _ = s.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-f.done })
}

// advance moves the clock once the scheduler waits on it.
func (f *schedFixture) advance(d time.Duration) {
	time.Sleep(50 * time.Millisecond)
	f.clock.Advance(d)
}

func (f *schedFixture) next(t *testing.T) core.StartRequest {
	t.Helper()
	select {
	case r := <-f.started:
		return r
	case <-time.After(2 * time.Second):
		t.Fatal("no workflow run started")
		return core.StartRequest{}
	}
}

func (f *schedFixture) none(t *testing.T) {
	t.Helper()
	time.Sleep(100 * time.Millisecond)
	select {
	case r := <-f.started:
		t.Fatalf("unexpected start %v", r)
	default:
	}
}

func TestSchedulerFires(t *testing.T) {
	tr := core.Trigger{Cron: "0 9 * * *"}
	f := newSched(t, time.Date(2026, 1, 1, 8, 30, 0, 0, time.UTC), tr)
	f.run(t, tr, f.starter)
	f.advance(30 * time.Minute)
	req := f.next(t)
	at := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	require.Equal(t, "nightly", req.Workflow)
	require.Equal(t, "cron:nightly", req.Subject)
	require.Equal(t, events.CronID("nightly", at), req.WorkflowRunID)
	require.Regexp(t, `^nightly/cron:nightly/[0-9a-f]{8}$`, req.WorkflowRunID)
	require.Empty(t, req.TriggerKey)
	require.Equal(t, map[string]any{"subject": "cron:nightly", "event": map[string]any{
		"type": "cron.fired", "data": map[string]any{"scheduled_at": "2026-01-01T09:00:00Z"}}}, req.Input)
	f.advance(24 * time.Hour)
	require.Equal(t, events.CronID("nightly", at.Add(24*time.Hour)), f.next(t).WorkflowRunID)
}

func TestSchedulerNoCatchUp(t *testing.T) {
	tr := core.Trigger{Cron: "0 9 * * *"}
	f := newSched(t, time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC), tr)
	f.run(t, tr, f.starter)
	f.none(t)
}

func TestSchedulerTimezone(t *testing.T) {
	tr := core.Trigger{Cron: "0 9 * * *", Timezone: "Europe/Warsaw"}
	f := newSched(t, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), tr)
	f.run(t, tr, f.starter)
	f.advance(8 * time.Hour) // 08:00 UTC is 09:00 in Warsaw
	req := f.next(t)
	require.Equal(t, "2026-01-01T08:00:00Z", req.Input["event"].(map[string]any)["data"].(map[string]any)["scheduled_at"])
}

func TestSchedulerSkipsWhenActive(t *testing.T) {
	tr := core.Trigger{Cron: "0 9 * * *"}
	f := newSched(t, time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC), tr)
	require.NoError(t, f.runs.Create(context.Background(), core.WorkflowRun{ID: "old", WorkflowName: "nightly", Subject: "cron:nightly", Status: core.WorkflowRunRunning}))
	f.run(t, tr, f.starter)
	f.advance(time.Hour)
	f.none(t)
}

func TestSchedulerInvalidInput(t *testing.T) {
	tr := core.Trigger{Cron: "0 9 * * *"}
	f := newSched(t, time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC), tr)
	calls := make(chan struct{}, 2)
	rejecting := mocks.NewMockStarter(gomock.NewController(t))
	rejecting.EXPECT().Start(gomock.Any(), gomock.Any()).DoAndReturn(func(context.Context, core.StartRequest) (string, error) {
		calls <- struct{}{}
		return "", fmt.Errorf("bad: %w", core.ErrInvalidInput)
	}).Times(2)
	f.run(t, tr, rejecting)
	f.advance(time.Hour)
	<-calls
	f.advance(24 * time.Hour) // the loop goes on after a rejected input
	<-calls
}
