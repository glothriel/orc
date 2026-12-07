package nodes

import (
	"context"
	"errors"
	"fmt"
	"time"

	"orc/internal/core"
)

// sleepMargin is added to a rendered until, so the wake time lies safely
// after the moment it names (a limit's reset time).
const sleepMargin = 30 * time.Second

// Sleep waits durably until a time or for a duration.
type Sleep struct{}

// NewSleep returns the sleep node type.
func NewSleep() Sleep { return Sleep{} }

// Ports: done.
func (Sleep) Ports(core.NodeSpec) []string { return []string{PortDone} }

// Validate checks until and duration: exactly one of them.
func (Sleep) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	probs := checkAttrs(spec, []attr{
		{name: "until", kind: kindString},
		{name: "duration", kind: kindDuration},
	})
	_, hasUntil := spec.Attrs["until"]
	_, hasDuration := spec.Attrs["duration"]
	if hasUntil == hasDuration {
		probs = append(probs, problem(spec, "", "sleep needs exactly one of until and duration"))
	}
	return append(probs, noWorkspace(spec)...)
}

// Execute computes the wake time and waits for it through Durable.Recv, so
// the wait survives restarts and an interrupt cuts it short. The start of
// the node run is "now", so a replay computes the same wake time.
func (Sleep) Execute(ctx context.Context, x core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	var wake time.Time
	if t, ok := spec.Attrs["duration"].(string); ok {
		d, err := parseDuration(t)
		if err != nil {
			return core.Outcome{}, fmt.Errorf("node %s: %w", spec.ID, err)
		}
		wake = x.StartedAt.Add(d)
	} else {
		var rendered string
		if err := x.Durable.Step(ctx, x.Prefix+"/until", func(ctx context.Context) (any, error) {
			v, err := x.Eval.Render(ctx, x.Env, spec.Attrs["until"])
			if err != nil {
				return nil, fmt.Errorf("render until: %w", err)
			}
			s, _ := v.(string)
			return s, nil
		}, &rendered); err != nil {
			return core.Outcome{}, fmt.Errorf("node %s: %w", spec.ID, err)
		}
		if rendered == "" {
			return core.Outcome{}, fmt.Errorf("node %s: until is empty", spec.ID)
		}
		at, err := time.Parse(time.RFC3339, rendered)
		if err != nil {
			return core.Outcome{}, fmt.Errorf("node %s: until %q is not an RFC 3339 time", spec.ID, rendered)
		}
		wake = at.Add(sleepMargin)
	}
	wake = wake.UTC()
	out := map[string]any{"until": wake.Format(time.RFC3339)}
	timeout := wake.Sub(x.StartedAt)
	if timeout <= 0 {
		return core.Outcome{Port: PortDone, Output: out}, nil
	}
	// the topic of the node run's subscription: Engine.Interrupt cancels
	// it (EventWaiter.Cancel) to cut a waiting node run short, as for a wait
	var msg struct {
		Cancelled bool `json:"cancelled"`
	}
	_, err := x.Durable.Recv(ctx, core.TopicSubscriptionPrefix+core.NodeRunID(x.WorkflowRun.WorkflowRunID, x.Node, x.Number), timeout, &msg)
	switch {
	case errors.Is(err, core.ErrInterrupted), err == nil && msg.Cancelled:
		return core.Outcome{Port: core.PortInterrupted, Output: map[string]any{}}, nil
	case err != nil:
		return core.Outcome{}, fmt.Errorf("node %s: sleep: %w", spec.ID, err)
	}
	return core.Outcome{Port: PortDone, Output: out}, nil
}
