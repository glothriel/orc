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

// Sender delivers messages to instances (the waiter's cancellations).
type Sender interface {
	Send(ctx context.Context, instanceID, topic string, msg any) error
}

// Starter starts instances of the latest definition with a name.
type Starter interface {
	// Start returns the instance ID; it is idempotent by InstanceID.
	Start(ctx context.Context, req core.StartRequest) (string, error)
}

// Triggers lists the latest definitions whose trigger.on is an event type.
type Triggers interface {
	Triggered(eventType string) []core.Definition
}

// ActiveInstances finds running instances of a definition for a subject.
type ActiveInstances interface {
	Active(ctx context.Context, definition, subject string) ([]core.Instance, error)
}

// DefinitionLookup finds the latest definition with a name.
type DefinitionLookup interface {
	Latest(ctx context.Context, name string) (core.Definition, error)
}

// InputValidator validates an instance input against the definition
// input schema.
type InputValidator interface {
	ValidateInput(def core.Definition, input map[string]any) error
}
