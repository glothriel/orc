package events

import (
	"context"
	"fmt"

	"orc/internal/core"
)

// Waiter is the core.EventWaiter: subscribe (with the replay of inbox
// events since req.Since, the start of the previous node visit), receive,
// unsubscribe.
type Waiter struct {
	subs  core.SubscriptionStore
	inbox core.Inbox
}

// NewWaiter returns the event waiter.
func NewWaiter(subs core.SubscriptionStore, inbox core.Inbox) *Waiter {
	return &Waiter{subs: subs, inbox: inbox}
}

// Wait subscribes in the step <prefix>/subscribe. An inbox event since
// req.Since that the subscription accepts is returned at once (the event
// came before the subscription; consumed events in req.Exclude are
// skipped); otherwise the event is received on
// event:<sub>. The subscription is removed in <prefix>/unsubscribe.
func (w *Waiter) Wait(ctx context.Context, d core.Durable, req core.WaitRequest) (core.WaitResult, error) {
	sub := core.Subscription{ID: req.SubscriptionID, InstanceID: req.InstanceID, Types: req.Types, Match: req.Match, Since: req.Since, Exclude: req.Exclude}
	var early *core.Event
	if err := d.Step(ctx, req.Prefix+"/subscribe", func(ctx context.Context) (any, error) {
		if err := w.subs.Add(ctx, sub); err != nil {
			return nil, fmt.Errorf("subscribe: %w", err)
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
		ok, err := d.Recv(ctx, TopicPrefix+req.SubscriptionID, req.Timeout, &res.Event)
		if err != nil {
			return core.WaitResult{}, fmt.Errorf("wait %s: %w", req.SubscriptionID, err)
		}
		res.TimedOut = !ok
	}
	if err := d.Step(ctx, req.Prefix+"/unsubscribe", func(ctx context.Context) (any, error) {
		if err := w.subs.Remove(ctx, req.SubscriptionID); err != nil {
			return nil, fmt.Errorf("unsubscribe: %w", err)
		}
		return nil, nil
	}, nil); err != nil {
		return core.WaitResult{}, fmt.Errorf("wait %s: %w", req.SubscriptionID, err)
	}
	return res, nil
}
