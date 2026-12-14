package events

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/robfig/cron/v3"

	"orc/internal/core"
)

// CronEventType is the type of input.event of a workflow run started by a
// cron fire. It is only the shape of the input, not a routed event.
const CronEventType = "cron.fired"

// CronSubject is the subject of the workflow runs a cron workflow starts.
func CronSubject(workflow string) string { return "cron:" + workflow }

// CronID is the deterministic ID of a workflow run started by a cron fire:
// <workflow>/cron:<workflow>/<8 hex of sha256(scheduled_at)>.
func CronID(workflow string, scheduledAt time.Time) string {
	sum := sha256.Sum256([]byte(scheduledAt.UTC().Format(time.RFC3339)))
	return fmt.Sprintf("%s/%s/%s", workflow, CronSubject(workflow), hex.EncodeToString(sum[:])[:8])
}

// SchedulerDeps are the dependencies of the scheduler.
type SchedulerDeps struct {
	// Workflows are the workflows loaded at start; those without trigger.cron
	// are ignored.
	Workflows          []core.Workflow
	Starter            Starter
	ActiveWorkflowRuns ActiveWorkflowRuns
	Clock              core.Clock
	Logger             *slog.Logger
}

// Scheduler starts a workflow run of each cron workflow at every fire of its
// schedule. Fires missed while the control plane was down are not replayed.
type Scheduler struct {
	d SchedulerDeps
}

// NewScheduler returns the scheduler.
func NewScheduler(d SchedulerDeps) *Scheduler {
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	return &Scheduler{d: d}
}

// Run runs one goroutine per cron workflow until ctx is done.
func (s *Scheduler) Run(ctx context.Context) error {
	var wg sync.WaitGroup
	for _, def := range s.d.Workflows {
		if def.Trigger == nil || def.Trigger.Cron == "" {
			continue
		}
		sched, loc, err := parseSchedule(def.Trigger)
		if err != nil {
			s.d.Logger.Error("cron trigger invalid, workflow not scheduled", "workflow", def.Name, "err", err)
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.loop(ctx, def.Name, sched, loc)
		}()
	}
	wg.Wait()
	return nil
}

func parseSchedule(t *core.Trigger) (cron.Schedule, *time.Location, error) {
	loc := time.UTC
	if t.Timezone != "" {
		var err error
		if loc, err = time.LoadLocation(t.Timezone); err != nil {
			return nil, nil, fmt.Errorf("timezone: %w", err)
		}
	}
	sched, err := cron.ParseStandard(t.Cron)
	if err != nil {
		return nil, nil, fmt.Errorf("cron: %w", err)
	}
	return sched, loc, nil
}

// loop sleeps until the next fire after the clock's now, so a restart resumes
// with the next future fire.
func (s *Scheduler) loop(ctx context.Context, workflow string, sched cron.Schedule, loc *time.Location) {
	for {
		now := s.d.Clock.Now()
		next := sched.Next(now.In(loc))
		if next.IsZero() {
			s.d.Logger.Warn("cron schedule has no next fire", "workflow", workflow)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-s.d.Clock.After(next.Sub(now)):
		}
		s.fire(ctx, workflow, next.UTC())
	}
}

func (s *Scheduler) fire(ctx context.Context, workflow string, at time.Time) {
	log := s.d.Logger.With("workflow", workflow, "scheduled_at", at.Format(time.RFC3339))
	subject := CronSubject(workflow)
	active, err := s.d.ActiveWorkflowRuns.Active(ctx, workflow, subject)
	if err != nil {
		log.Warn("cron fire failed", "err", err)
		return
	}
	if len(active) > 0 {
		log.Info("cron fire skipped: workflow run active", "workflow_run", active[0].ID)
		return
	}
	input := map[string]any{"subject": subject, "event": map[string]any{
		"type": CronEventType, "data": map[string]any{"scheduled_at": at.Format(time.RFC3339)}}}
	id, err := s.d.Starter.Start(ctx, core.StartRequest{Workflow: workflow, Subject: subject, Input: input, WorkflowRunID: CronID(workflow, at)})
	if errors.Is(err, core.ErrInvalidInput) {
		log.Warn("cron input rejected", "err", err)
		return
	}
	if err != nil {
		log.Warn("cron fire failed", "err", err)
		return
	}
	log.Info("workflow run started by cron", "workflow_run", id)
}
