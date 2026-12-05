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

	"orc/internal/core"
)

// TopicPrefix prefixes the topic of a subscription: "event:<sub>".
const TopicPrefix = "event:"

// RouterDeps are the dependencies of the router.
type RouterDeps struct {
	Subscriptions core.SubscriptionStore
	Host          Host
	Triggers      Triggers
	WorkflowRuns  ActiveWorkflowRuns
	Starter       Starter
	// Eval renders templated trigger.match values with event in scope.
	Eval   core.Evaluator
	Logger *slog.Logger
}

// EventRouter delivers events to waiting workflow runs and starts triggered
// definitions.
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

// Route sends the event to every accepting subscription, then starts
// every triggered definition with no active workflow run for the subject
// (not for a directed event).
func (r *EventRouter) Route(ctx context.Context, ev core.Event) error {
	subs, err := r.d.Subscriptions.Matching(ctx, ev)
	if err != nil {
		return fmt.Errorf("subscriptions: %w", err)
	}
	if ev.Actor.Untrusted {
		r.d.Logger.Debug("untrusted actor", "login", ev.Actor.Login, "type", ev.Type, "key", ev.DedupeKey)
	}
	for _, sub := range subs {
		if !Accepts(sub, ev) {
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

// TriggeredID is the deterministic ID of a workflow run started by an event:
// <definition>/<subject>/<8 hex of sha256(DedupeKey)>.
func TriggeredID(definition string, ev core.Event) string {
	sum := sha256.Sum256([]byte(ev.DedupeKey))
	return fmt.Sprintf("%s/%s/%s", definition, ev.Subject, hex.EncodeToString(sum[:])[:8])
}

func (r *EventRouter) trigger(ctx context.Context, def core.Definition, ev core.Event) error {
	evMap, err := toJSONMap(ev)
	if err != nil {
		return fmt.Errorf("trigger %s: %w", def.Name, err)
	}
	match, err := r.renderMatch(ctx, def, evMap)
	if err != nil {
		r.d.Logger.Warn("trigger match failed", "definition", def.Name, "err", err)
		return nil
	}
	if !Matches(match, ev) {
		return nil
	}
	active, err := r.d.WorkflowRuns.Active(ctx, def.Name, ev.Subject)
	if err != nil {
		return fmt.Errorf("trigger %s: %w", def.Name, err)
	}
	if len(active) > 0 {
		r.d.Logger.Info("trigger skipped: workflow run active", "definition", def.Name, "subject", ev.Subject, "workflow_run", active[0].ID)
		return nil
	}
	id, err := r.d.Starter.Start(ctx, core.StartRequest{Definition: def.Name, Subject: ev.Subject,
		Input: map[string]any{"subject": ev.Subject, "event": evMap}, WorkflowRunID: TriggeredID(def.Name, ev), TriggerKey: ev.DedupeKey})
	if errors.Is(err, core.ErrInvalidInput) {
		r.d.Logger.Warn("trigger input rejected", "definition", def.Name, "err", err)
		return nil
	}
	if err != nil {
		return fmt.Errorf("trigger %s: %w", def.Name, err)
	}
	r.d.Logger.Info("workflow run triggered", "definition", def.Name, "workflow_run", id, "event", ev.Type)
	return nil
}

// renderMatch renders trigger.match when a value holds a template.
func (r *EventRouter) renderMatch(ctx context.Context, def core.Definition, ev map[string]any) (map[string]any, error) {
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

func libSources(def core.Definition) []string {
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

// TriggerIndex is a static Triggers over the definitions loaded at start.
type TriggerIndex struct {
	byType map[string][]core.Definition
}

// NewTriggerIndex indexes definitions by trigger.on.
func NewTriggerIndex(defs []core.Definition) *TriggerIndex {
	idx := &TriggerIndex{byType: map[string][]core.Definition{}}
	for _, d := range defs {
		if d.Trigger != nil && d.Trigger.On != "" {
			idx.byType[d.Trigger.On] = append(idx.byType[d.Trigger.On], d)
		}
	}
	return idx
}

// Triggered returns the definitions triggered by an event type.
func (x *TriggerIndex) Triggered(eventType string) []core.Definition {
	return x.byType[eventType]
}
