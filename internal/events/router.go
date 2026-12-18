package events

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"orc/internal/core"
)

// TopicPrefix prefixes the topic of a subscription: "event:<sub>".
const TopicPrefix = core.TopicSubscriptionPrefix

// RouterDeps are the dependencies of the router.
type RouterDeps struct {
	Subscriptions core.SubscriptionStore
	Host          Host
	Triggers      Triggers
	// Interrupts and Interrupter are optional: without them no event interrupts.
	Interrupts   Interrupts
	Interrupter  Interrupter
	WorkflowRuns ActiveWorkflowRuns
	Starter      Starter
	// Locks claims the lock keys of triggers with trigger.lock.
	Locks core.WorkflowRunLocker
	// Clock is the time of a claim; the system clock when nil.
	Clock core.Clock
	// Eval renders templated trigger.match values with event in scope.
	Eval   core.Evaluator
	Logger *slog.Logger
}

// EventRouter delivers events to waiting workflow runs and starts triggered
// workflows.
type EventRouter struct {
	d RouterDeps
}

// NewRouter returns the router.
func NewRouter(d RouterDeps) *EventRouter {
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	return &EventRouter{d: d}
}

// Route first interrupts the running workflow runs of the subject whose
// workflow lists the event in interrupt.event (not for a directed event),
// sends the event to every accepting subscription of the other workflow
// runs, then starts
// every triggered workflow with no active workflow run for the subject
// (not for a directed event).
func (r *EventRouter) Route(ctx context.Context, ev core.Event) error {
	interrupted, err := r.interrupt(ctx, ev)
	if err != nil {
		return err
	}
	subs, err := r.d.Subscriptions.Matching(ctx, ev)
	if err != nil {
		return fmt.Errorf("subscriptions: %w", err)
	}
	if ev.Actor.Untrusted {
		r.d.Logger.Debug("untrusted actor", "login", ev.Actor.Login, "type", ev.Type, "key", ev.DedupeKey)
	}
	for _, sub := range subs {
		if !Accepts(sub, ev) || interrupted[sub.WorkflowRunID] {
			continue
		}
		err := r.d.Host.Send(ctx, sub.WorkflowRunID, TopicPrefix+sub.ID, ev)
		switch {
		case errors.Is(err, core.ErrNotFound):
			r.d.Logger.Warn("event for a missing workflow run dropped", "workflow_run", sub.WorkflowRunID, "key", ev.DedupeKey)
		case err != nil:
			return fmt.Errorf("send to %s: %w", sub.WorkflowRunID, err)
		}
	}
	if ev.WorkflowRun != "" {
		return nil // a directed event starts nothing
	}
	for _, def := range r.d.Triggers.Triggered(ev.Type) {
		if err := r.trigger(ctx, def, ev); err != nil {
			return err
		}
	}
	return nil
}

// interrupt interrupts the running workflow runs of the event's subject whose
// workflow has a matching interrupt.event entry. It returns the IDs of the
// workflow runs that took the interrupt.
func (r *EventRouter) interrupt(ctx context.Context, ev core.Event) (map[string]bool, error) {
	done := map[string]bool{}
	if ev.WorkflowRun != "" || r.d.Interrupts == nil || r.d.Interrupter == nil {
		return done, nil
	}
	cause := core.InterruptCause{Type: ev.Type, Subject: ev.Subject, DedupeKey: ev.DedupeKey, Actor: ev.Actor.Login}
	for _, def := range r.d.Interrupts.Interrupting(ev.Type) {
		if !interrupts(def, ev) {
			continue
		}
		active, err := r.d.WorkflowRuns.Active(ctx, def.Name, ev.Subject)
		if err != nil {
			return nil, fmt.Errorf("interrupt %s: %w", def.Name, err)
		}
		for _, wr := range active {
			err := r.d.Interrupter.Interrupt(ctx, wr.ID, cause)
			switch {
			case errors.Is(err, core.ErrWorkflowRunEnded):
				continue
			case err != nil:
				return nil, fmt.Errorf("interrupt %s: %w", wr.ID, err)
			}
			done[wr.ID] = true
			r.d.Logger.Info("workflow run interrupted by event", "workflow", def.Name, "workflow_run", wr.ID, "event", ev.Type)
		}
	}
	return done, nil
}

func interrupts(def core.Workflow, ev core.Event) bool {
	for _, f := range def.Interrupt {
		if f.Type == ev.Type && Matches(f.Match, ev) {
			return true
		}
	}
	return false
}

// Accepting reports whether some waiting workflow run would receive the event
// now (an accepting subscription), without delivering it.
func (r *EventRouter) Accepting(ctx context.Context, ev core.Event) (bool, error) {
	subs, err := r.d.Subscriptions.Matching(ctx, ev)
	if err != nil {
		return false, fmt.Errorf("subscriptions: %w", err)
	}
	for _, sub := range subs {
		if Accepts(sub, ev) {
			return true, nil
		}
	}
	return false, nil
}

// Takes reports whether something takes the event: an accepting subscription
// of a waiting workflow run, or a workflow whose trigger or interrupt lists
// the event type (match is not evaluated for the last two).
func (r *EventRouter) Takes(ctx context.Context, ev core.Event) (bool, error) {
	ok, err := r.Accepting(ctx, ev)
	if err != nil || ok {
		return ok, err
	}
	if ev.WorkflowRun != "" {
		return false, nil // a directed event starts and interrupts nothing
	}
	if len(r.d.Triggers.Triggered(ev.Type)) > 0 {
		return true, nil
	}
	return r.d.Interrupts != nil && r.d.Interrupter != nil && len(r.d.Interrupts.Interrupting(ev.Type)) > 0, nil
}

// TriggeredID is the deterministic ID of a workflow run started by an event:
// <workflow>/<subject>/<8 hex of sha256(DedupeKey)>.
func TriggeredID(workflow string, ev core.Event) string {
	sum := sha256.Sum256([]byte(ev.DedupeKey))
	return fmt.Sprintf("%s/%s/%s", workflow, ev.Subject, hex.EncodeToString(sum[:])[:8])
}

func (r *EventRouter) trigger(ctx context.Context, def core.Workflow, ev core.Event) error {
	evMap, err := toJSONMap(ev)
	if err != nil {
		return fmt.Errorf("trigger %s: %w", def.Name, err)
	}
	match, err := r.renderMatch(ctx, def, evMap)
	if err != nil {
		r.d.Logger.Warn("trigger match failed", "workflow", def.Name, "err", err)
		return nil
	}
	if !Matches(match, ev) {
		return nil
	}
	runID := TriggeredID(def.Name, ev)
	lockKey := ""
	if def.Trigger != nil && def.Trigger.Lock != "" {
		key, err := r.renderLock(ctx, def, evMap)
		if err != nil || key == "" {
			r.d.Logger.Warn("trigger lock key unusable, nothing started", "workflow", def.Name, "key", key, "err", err)
			return nil
		}
		if r.d.Locks == nil {
			return fmt.Errorf("trigger %s: no lock store", def.Name)
		}
		now := time.Now()
		if r.d.Clock != nil {
			now = r.d.Clock.Now()
		}
		ok, err := r.d.Locks.ClaimLock(ctx, def.Name, key, runID, now)
		if err != nil {
			return fmt.Errorf("trigger %s: %w", def.Name, err)
		}
		if !ok {
			r.d.Logger.Info("trigger skipped: lock key held", "workflow", def.Name, "lock", key)
			return nil
		}
		lockKey = key
	} else {
		active, err := r.d.WorkflowRuns.Active(ctx, def.Name, ev.Subject)
		if err != nil {
			return fmt.Errorf("trigger %s: %w", def.Name, err)
		}
		if len(active) > 0 {
			r.d.Logger.Info("trigger skipped: workflow run active", "workflow", def.Name, "subject", ev.Subject, "workflow_run", active[0].ID)
			return nil
		}
	}
	id, err := r.d.Starter.Start(ctx, core.StartRequest{Workflow: def.Name, Subject: ev.Subject,
		Input: map[string]any{"subject": ev.Subject, "event": evMap}, WorkflowRunID: runID, TriggerKey: ev.DedupeKey})
	if err != nil && lockKey != "" {
		if rerr := r.d.Locks.ReleaseLock(context.WithoutCancel(ctx), def.Name, lockKey, runID); rerr != nil {
			r.d.Logger.Warn("lock release failed", "workflow", def.Name, "lock", lockKey, "err", rerr)
		}
	}
	if errors.Is(err, core.ErrInvalidInput) {
		r.d.Logger.Warn("trigger input rejected", "workflow", def.Name, "err", err)
		return nil
	}
	if err != nil {
		return fmt.Errorf("trigger %s: %w", def.Name, err)
	}
	r.d.Logger.Info("workflow run triggered", "workflow", def.Name, "workflow_run", id, "event", ev.Type)
	return nil
}

// renderLock renders trigger.lock with event in scope; a value that is not a
// string renders to the empty key.
func (r *EventRouter) renderLock(ctx context.Context, def core.Workflow, ev map[string]any) (string, error) {
	if r.d.Eval == nil {
		return "", errors.New("no evaluator")
	}
	v, err := r.d.Eval.Render(ctx, core.EvalEnv{Lib: libSources(def), Scope: map[string]any{"event": ev}}, def.Trigger.Lock)
	if err != nil {
		return "", fmt.Errorf("render trigger.lock: %w", err)
	}
	s, _ := v.(string)
	return strings.TrimSpace(s), nil
}

// renderMatch renders trigger.match when a value holds a template.
func (r *EventRouter) renderMatch(ctx context.Context, def core.Workflow, ev map[string]any) (map[string]any, error) {
	if def.Trigger == nil || !hasTemplate(def.Trigger.Match) || r.d.Eval == nil {
		if def.Trigger == nil {
			return nil, nil
		}
		return def.Trigger.Match, nil
	}
	v, err := r.d.Eval.Render(ctx, core.EvalEnv{Lib: libSources(def), Scope: map[string]any{"event": ev}}, def.Trigger.Match)
	if err != nil {
		return nil, fmt.Errorf("render trigger.match: %w", err)
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("trigger.match rendered to %T", v)
	}
	return m, nil
}

func hasTemplate(v any) bool {
	switch x := v.(type) {
	case string:
		return strings.Contains(x, "{{")
	case []any:
		for _, e := range x {
			if hasTemplate(e) {
				return true
			}
		}
	case map[string]any:
		for _, e := range x {
			if hasTemplate(e) {
				return true
			}
		}
	}
	return false
}

func libSources(def core.Workflow) []string {
	var names []string
	for name := range def.Files {
		if strings.HasPrefix(name, "lib/") && strings.HasSuffix(name, ".js") {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	out := make([]string, 0, len(names))
	for _, n := range names {
		out = append(out, def.Files[n])
	}
	return out
}

// TriggerIndex is a static Triggers over the workflows loaded at start.
type TriggerIndex struct {
	byType map[string][]core.Workflow
}

// NewTriggerIndex indexes workflows by trigger.on.
func NewTriggerIndex(defs []core.Workflow) *TriggerIndex {
	idx := &TriggerIndex{byType: map[string][]core.Workflow{}}
	for _, d := range defs {
		if d.Trigger != nil && d.Trigger.On != "" {
			idx.byType[d.Trigger.On] = append(idx.byType[d.Trigger.On], d)
		}
	}
	return idx
}

// Triggered returns the workflows triggered by an event type.
func (x *TriggerIndex) Triggered(eventType string) []core.Workflow {
	return x.byType[eventType]
}

// InterruptIndex is a static Interrupts over the workflows loaded at start.
type InterruptIndex struct {
	byType map[string][]core.Workflow
}

// NewInterruptIndex indexes workflows by each type of interrupt.event.
func NewInterruptIndex(defs []core.Workflow) *InterruptIndex {
	idx := &InterruptIndex{byType: map[string][]core.Workflow{}}
	for _, d := range defs {
		seen := map[string]bool{}
		for _, f := range d.Interrupt {
			if !seen[f.Type] {
				seen[f.Type] = true
				idx.byType[f.Type] = append(idx.byType[f.Type], d)
			}
		}
	}
	return idx
}

// Interrupting returns the workflows with an interrupt.event of the type.
func (x *InterruptIndex) Interrupting(eventType string) []core.Workflow {
	return x.byType[eventType]
}
