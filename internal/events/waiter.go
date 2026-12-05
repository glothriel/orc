package events

import (
	"context"
	"errors"
	"fmt"
	"time"

	"orc/internal/core"
)

// Waiter is the core.EventWaiter: offer the workflow run's pending events,
// else subscribe (with the replay of inbox events since req.Since, the
// start of the previous node run), receive, unsubscribe and report what
// the subscription accepted but did not take.
type Waiter struct {
	subs  core.SubscriptionStore
	inbox core.Inbox
	host  Sender
	runs  core.NodeRunStore
}

// NewWaiter returns the event waiter; host delivers the cancellation of a
// subscription to its workflow run; runs (optional) is where a wait node run's
// node run is marked Subscribed.
func NewWaiter(subs core.SubscriptionStore, inbox core.Inbox, host Sender, runs core.NodeRunStore) *Waiter {
	return &Waiter{subs: subs, inbox: inbox, host: host, runs: runs}
}

// delivery is a message on a subscription's topic: an event (the router)
// or the cancellation of the subscription (Cancel).
type delivery struct {
	core.Event
	Cancelled bool `json:"cancelled,omitempty"`
}

// Wait takes the earliest pending event (req.Pending: received by an
// earlier wait of the workflow run, not taken) that the subscription accepts,
// regardless of req.Since, without subscribing (WaitResult.FromPending).
// Otherwise it subscribes in
// the step <prefix>/subscribe: an inbox event since req.Since that the
// subscription accepts is returned at once (the event came before the
// subscription; consumed events in req.Exclude are skipped); otherwise the
// event is received on event:<sub>. The step <prefix>/unsubscribe removes
// the subscription and then collects every inbox event the subscription
// accepted besides the one taken (WaitResult.Leftover): it was delivered
// to this wait (or would have been) and must not be lost. A timed-out wait
// reports leftovers the same way (events that came while it was ending),
// and so does a wait cut short (WaitResult.Interrupted): its workflow run was
// interrupted (core.ErrInterrupted from Recv) or Cancel was called.
// Events without a dedupe key are never leftovers (they cannot be told
// apart from the taken one).
func (w *Waiter) Wait(ctx context.Context, d core.Durable, req core.WaitRequest) (core.WaitResult, error) {
	sub := core.Subscription{ID: req.SubscriptionID, WorkflowRunID: req.WorkflowRunID, Events: req.Events, Since: req.Since, Exclude: req.Exclude}
	anyTime := sub
	anyTime.Since = time.Time{}
	for _, ev := range req.Pending {
		if Accepts(anyTime, ev) {
			return core.WaitResult{Event: ev, FromPending: true}, nil
		}
	}
	var early *core.Event
	if err := d.Step(ctx, req.Prefix+"/subscribe", func(ctx context.Context) (any, error) {
		if err := w.subs.Add(ctx, sub); err != nil {
			return nil, fmt.Errorf("subscribe: %w", err)
		}
		if err := w.markSubscribed(ctx, req); err != nil {
			return nil, err
		}
		evs, err := w.inbox.Since(ctx, req.Since)
		if err != nil {
			return nil, fmt.Errorf("subscribe: %w", err)
		}
		for _, ev := range evs {
			if Accepts(sub, ev) {
				return ev, nil
			}
		}
		return nil, nil
	}, &early); err != nil {
		return core.WaitResult{}, fmt.Errorf("wait %s: %w", req.SubscriptionID, err)
	}
	res := core.WaitResult{}
	if early != nil {
		res.Event = *early
	} else {
		var msg delivery
		ok, err := d.Recv(ctx, TopicPrefix+req.SubscriptionID, req.Timeout, &msg)
		switch {
		case errors.Is(err, core.ErrInterrupted):
			res.Interrupted = true
		case err != nil:
			return core.WaitResult{}, fmt.Errorf("wait %s: %w", req.SubscriptionID, err)
		case msg.Cancelled:
			res.Interrupted = true
		default:
			res.Event, res.TimedOut = msg.Event, !ok
		}
	}
	taken := !res.TimedOut && !res.Interrupted
	if err := d.Step(ctx, req.Prefix+"/unsubscribe", func(ctx context.Context) (any, error) {
		// remove first: an event the router sees after this is not
		// delivered to the subscription, one before it is in the inbox
		if err := w.subs.Remove(ctx, req.SubscriptionID); err != nil {
			return nil, fmt.Errorf("unsubscribe: %w", err)
		}
		evs, err := w.inbox.Since(ctx, req.Since)
		if err != nil {
			return nil, fmt.Errorf("unsubscribe: %w", err)
		}
		var left []core.Event
		for _, ev := range evs {
			if ev.DedupeKey == "" || (taken && ev.DedupeKey == res.Event.DedupeKey) || !Accepts(sub, ev) {
				continue
			}
			left = append(left, ev)
		}
		return left, nil
	}, &res.Leftover); err != nil {
		return core.WaitResult{}, fmt.Errorf("wait %s: %w", req.SubscriptionID, err)
	}
	return res, nil
}

// markSubscribed sets Subscribed on the node run's node run, so a reader can
// tell a wait that has subscribed (and may be ending) from one that is
// starting.
func (w *Waiter) markSubscribed(ctx context.Context, req core.WaitRequest) error {
	if w.runs == nil || req.Node == "" {
		return nil
	}
	runs, err := w.runs.List(ctx, req.WorkflowRunID)
	if err != nil {
		return fmt.Errorf("subscribe: node runs: %w", err)
	}
	for _, r := range runs {
		if r.NodeID == req.Node && r.Number == req.Number {
			r.Subscribed = true
			if err := w.runs.Upsert(ctx, r); err != nil {
				return fmt.Errorf("subscribe: mark node run: %w", err)
			}
			return nil
		}
	}
	return nil
}

// Cancel removes a subscription (its workflow run was terminated or
// interrupted): the router no longer delivers events to it. Then the
// cancellation is sent on its topic, so a Wait blocked on it returns
// (Interrupted); a node run that is not waiting never reads it (the topic
// is the node run's own).
func (w *Waiter) Cancel(ctx context.Context, workflowRunID, subscriptionID string) error {
	if err := w.subs.Remove(ctx, subscriptionID); err != nil {
		return fmt.Errorf("cancel subscription %s: %w", subscriptionID, err)
	}
	err := w.host.Send(ctx, workflowRunID, TopicPrefix+subscriptionID, delivery{Cancelled: true})
	if err != nil && !errors.Is(err, core.ErrNotFound) {
		return fmt.Errorf("cancel subscription %s: %w", subscriptionID, err)
	}
	return nil
}
