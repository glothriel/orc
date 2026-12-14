// Package events turns external changes into domain events and delivers
// them: the reconcile queue (coalescing per entity), reconcile itself
// (source snapshot -> differ -> inbox -> router), the router
// (subscriptions and triggers), the event waiter used by the wait node,
// pollers and webhook handlers. Sources and differs come from
// internal/integrations through the core.Source and core.Differ
// boundaries and are registered in the composition root.
package events

import (
	"context"

	"orc/internal/core"
)

//go:generate go tool mockgen -source=doc.go -destination=mocks/events.go -package=mocks

// Enqueuer accepts entity references to reconcile (pollers, webhooks).
type Enqueuer interface {
	Enqueue(ref core.EntityRef)
}

// Reconciler reconciles one entity.
type Reconciler interface {
	Reconcile(ctx context.Context, ref core.EntityRef) error
}

// Router delivers a new domain event to subscriptions and triggers.
type Router interface {
	Route(ctx context.Context, ev core.Event) error
}

// Host is the part of the workflow host the router and the starter use.
type Host interface {
	Start(ctx context.Context, in core.RunInput) error
	Sender
}

// Sender delivers messages to workflow runs (the waiter's cancellations).
type Sender interface {
	Send(ctx context.Context, workflowRunID, topic string, msg any) error
}

// Starter starts workflow runs of the latest workflow with a name.
type Starter interface {
	// Start returns the workflow run ID; it is idempotent by WorkflowRunID.
	Start(ctx context.Context, req core.StartRequest) (string, error)
}

// Triggers lists the latest workflows whose trigger.on is an event type.
type Triggers interface {
	Triggered(eventType string) []core.Workflow
}

// Interrupts lists the latest workflows whose interrupt.event has an event type.
type Interrupts interface {
	Interrupting(eventType string) []core.Workflow
}

// Interrupter interrupts a workflow run like the interrupt endpoint does, with
// the event as the cause. It returns core.ErrWorkflowRunEnded for an ended one.
type Interrupter interface {
	Interrupt(ctx context.Context, id string, cause core.InterruptCause) error
}

// ActiveWorkflowRuns finds running workflow runs of a workflow for a subject.
type ActiveWorkflowRuns interface {
	Active(ctx context.Context, workflow, subject string) ([]core.WorkflowRun, error)
}

// WorkflowLookup finds the latest workflow with a name.
type WorkflowLookup interface {
	Latest(ctx context.Context, name string) (core.Workflow, error)
}

// InputValidator validates a workflow run input against the workflow
// input schema.
type InputValidator interface {
	ValidateInput(def core.Workflow, input map[string]any) error
}
