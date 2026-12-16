package events

import (
	"context"
	"errors"
	"fmt"
	"slices"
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
	clock core.Clock
}

// NewWaiter returns the event waiter; host delivers the cancellation of a
// subscription to its workflow run; runs (optional) is where a wait node run's
// node run is marked Subscribed; clock times the collecting of a batch.
func NewWaiter(subs core.SubscriptionStore, inbox core.Inbox, host Sender, runs core.NodeRunStore, clock core.Clock) *Waiter {
	return &Waiter{subs: subs, inbox: inbox, host: host, runs: runs, clock: clock}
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
	if req.Batch != nil {
		return w.waitBatch(ctx, d, req, sub, anyTime)
	}
	if req.Priority != nil {
		return w.waitPriority(ctx, d, req, sub, anyTime)
	}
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
		evs, err := w.inbox.Since(ctx, scanFrom(req))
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
	} else if err := w.recvOne(ctx, d, req, &res); err != nil {
		return core.WaitResult{}, err
	}
	return w.unsubscribe(ctx, d, req, sub, res)
}

// recvOne receives the event of the subscription into res.
func (w *Waiter) recvOne(ctx context.Context, d core.Durable, req core.WaitRequest, res *core.WaitResult) error {
	var msg delivery
	ok, err := d.Recv(ctx, TopicPrefix+req.SubscriptionID, req.Timeout, &msg)
	switch {
	case errors.Is(err, core.ErrInterrupted):
		res.Interrupted = true
	case err != nil:
		return fmt.Errorf("wait %s: %w", req.SubscriptionID, err)
	case msg.Cancelled:
		res.Interrupted = true
	default:
		res.Event, res.TimedOut = msg.Event, !ok
	}
	return nil
}

// unsubscribe is the step <prefix>/unsubscribe of a single-event wait.
func (w *Waiter) unsubscribe(ctx context.Context, d core.Durable, req core.WaitRequest, sub core.Subscription, res core.WaitResult) (core.WaitResult, error) {
	taken := !res.TimedOut && !res.Interrupted
	if err := d.Step(ctx, req.Prefix+"/unsubscribe", func(ctx context.Context) (any, error) {
		// remove first: an event the router sees after this is not
		// delivered to the subscription, one before it is in the inbox
		if err := w.subs.Remove(ctx, req.SubscriptionID); err != nil {
			return nil, fmt.Errorf("unsubscribe: %w", err)
		}
		evs, err := w.inbox.Since(ctx, scanFrom(req))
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

// subscribeAll is the step <prefix>/subscribe of a wait with Priority (and
// of a batch): it subscribes and returns every accepted inbox event.
func (w *Waiter) subscribeAll(ctx context.Context, d core.Durable, req core.WaitRequest, sub core.Subscription) ([]core.Event, error) {
	var scanned []core.Event
	if err := d.Step(ctx, req.Prefix+"/subscribe", func(ctx context.Context) (any, error) {
		if err := w.subs.Add(ctx, sub); err != nil {
			return nil, fmt.Errorf("subscribe: %w", err)
		}
		if err := w.markSubscribed(ctx, req); err != nil {
			return nil, err
		}
		evs, err := w.inbox.Since(ctx, scanFrom(req))
		if err != nil {
			return nil, fmt.Errorf("subscribe: %w", err)
		}
		var out []core.Event
		for _, ev := range evs {
			if Accepts(sub, ev) {
				out = append(out, ev)
			}
		}
		return out, nil
	}, &scanned); err != nil {
		return nil, fmt.Errorf("wait %s: %w", req.SubscriptionID, err)
	}
	return scanned, nil
}

// pickBest returns the event of the highest priority among the candidates
// (pending first, then inbox by at); a tie goes to the earliest at, then to
// the earlier candidate. An event with a dedupe key counts once. The
// priority is pure, so a replay picks the same event. On an error the
// subscription is removed.
func (w *Waiter) pickBest(ctx context.Context, req core.WaitRequest, pend, scanned []core.Event) (*core.Event, error) {
	var best *core.Event
	bestP := 0
	var seen []string
	for _, ev := range slices.Concat(pend, scanned) {
		if ev.DedupeKey != "" {
			if slices.Contains(seen, ev.DedupeKey) {
				continue
			}
			seen = append(seen, ev.DedupeKey)
		}
		p, err := req.Priority(ev)
		if err != nil {
			if rerr := w.subs.Remove(ctx, req.SubscriptionID); rerr != nil {
				err = errors.Join(err, fmt.Errorf("unsubscribe: %w", rerr))
			}
			return nil, fmt.Errorf("wait %s: %w", req.SubscriptionID, err)
		}
		if best == nil || p > bestP || (p == bestP && ev.At.Before(best.At)) {
			e := ev
			best, bestP = &e, p
		}
	}
	return best, nil
}

// waitPriority is Wait for a request with Priority: it always subscribes,
// scans the inbox and takes the best of the pending and inbox events.
func (w *Waiter) waitPriority(ctx context.Context, d core.Durable, req core.WaitRequest, sub, anyTime core.Subscription) (core.WaitResult, error) {
	var pend []core.Event
	for _, ev := range req.Pending {
		if Accepts(anyTime, ev) {
			pend = append(pend, ev)
		}
	}
	scanned, err := w.subscribeAll(ctx, d, req, sub)
	if err != nil {
		return core.WaitResult{}, err
	}
	sortByAt(scanned)
	best, err := w.pickBest(ctx, req, pend, scanned)
	if err != nil {
		return core.WaitResult{}, err
	}
	res := core.WaitResult{}
	if best != nil {
		res.Event = *best
	} else if err := w.recvOne(ctx, d, req, &res); err != nil {
		return core.WaitResult{}, err
	}
	return w.unsubscribe(ctx, d, req, sub, res)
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

// batchStart is the journaled start of the collecting of a batch.
type batchStart struct {
	At time.Time `json:"at"`
}

// batchMsg is a journaled message received while collecting: when it was
// received and what.
type batchMsg struct {
	At    time.Time  `json:"at"`
	Event core.Event `json:"event"`
}

// batchEnd is what the unsubscribe step of a batch wait reports.
type batchEnd struct {
	Leftover []core.Event `json:"leftover,omitempty"`
	Extra    []core.Event `json:"extra,omitempty"`
}

func sortByAt(evs []core.Event) {
	slices.SortStableFunc(evs, func(a, b core.Event) int { return a.At.Compare(b.At) })
}

// addBatch appends the events of typ that are not yet in batch (by dedupe
// key; events without one are never the same), up to max.
func addBatch(batch, evs []core.Event, typ string, maxN int) []core.Event {
	for _, ev := range evs {
		if len(batch) >= maxN {
			break
		}
		if ev.Type != typ || (ev.DedupeKey != "" && slices.ContainsFunc(batch, func(b core.Event) bool { return b.DedupeKey == ev.DedupeKey })) {
			continue
		}
		batch = append(batch, ev)
	}
	return batch
}

// waitBatch is Wait for a request with Batch: the events of one entry are
// taken together (pending ones, inbox ones, then, with Quiet, those that
// arrive until the quiet window or MaxDelay ends). Every time it uses is
// journaled, so a replay decides the same.
func (w *Waiter) waitBatch(ctx context.Context, d core.Durable, req core.WaitRequest, sub, anyTime core.Subscription) (core.WaitResult, error) {
	b := req.Batch
	var batch []core.Event
	var pend []core.Event
	for _, ev := range req.Pending {
		if Accepts(anyTime, ev) {
			pend = append(pend, ev)
		}
	}
	sortByAt(pend)
	typ := ""
	if len(pend) > 0 && req.Priority == nil {
		typ = pend[0].Type
		batch = addBatch(nil, pend, typ, b.Max)
		if b.Quiet <= 0 || len(batch) >= b.Max {
			return core.WaitResult{Event: batch[len(batch)-1], Events: batch, FromPending: true}, nil
		}
	}
	scanned, err := w.subscribeAll(ctx, d, req, sub)
	if err != nil {
		return core.WaitResult{}, err
	}
	sortByAt(scanned)
	if req.Priority != nil {
		best, err := w.pickBest(ctx, req, pend, scanned)
		if err != nil {
			return core.WaitResult{}, err
		}
		if best != nil {
			typ = best.Type
			batch = addBatch(nil, pend, typ, b.Max)
		}
	} else if typ == "" && len(scanned) > 0 {
		typ = scanned[0].Type
	}
	if typ != "" {
		batch = addBatch(batch, scanned, typ, b.Max)
	}
	res := core.WaitResult{}
	topic := TopicPrefix + req.SubscriptionID
	interrupted := false
	if len(batch) == 0 {
		var msg delivery
		ok, err := d.Recv(ctx, topic, req.Timeout, &msg)
		switch {
		case errors.Is(err, core.ErrInterrupted):
			interrupted = true
		case err != nil:
			return core.WaitResult{}, fmt.Errorf("wait %s: %w", req.SubscriptionID, err)
		case msg.Cancelled:
			interrupted = true
		case !ok:
			res.TimedOut = true
		default:
			batch, typ = []core.Event{msg.Event}, msg.Type
		}
	}
	collected := false
	if len(batch) > 0 && b.Quiet > 0 && len(batch) < b.Max {
		collected = true
		var err error
		if batch, interrupted, err = w.collect(ctx, d, req, sub, typ, batch); err != nil {
			return core.WaitResult{}, err
		}
	}
	res.Interrupted = interrupted
	if interrupted {
		res.TimedOut = false
	}
	var end batchEnd
	if err := d.Step(ctx, req.Prefix+"/unsubscribe", func(ctx context.Context) (any, error) {
		if err := w.subs.Remove(ctx, req.SubscriptionID); err != nil {
			return nil, fmt.Errorf("unsubscribe: %w", err)
		}
		evs, err := w.inbox.Since(ctx, scanFrom(req))
		if err != nil {
			return nil, fmt.Errorf("unsubscribe: %w", err)
		}
		sortByAt(evs)
		var out batchEnd
		inBatch := func(ev core.Event) bool {
			return !interrupted && ev.DedupeKey != "" && slices.ContainsFunc(batch, func(x core.Event) bool { return x.DedupeKey == ev.DedupeKey })
		}
		var accepted []core.Event
		for _, ev := range evs {
			if ev.DedupeKey == "" || inBatch(ev) || !Accepts(sub, ev) {
				continue
			}
			accepted = append(accepted, ev)
		}
		if !interrupted && !collected && len(batch) > 0 {
			// events of the entry that came with the first one
			out.Extra = addBatch(slices.Clone(batch), accepted, typ, b.Max)[len(batch):]
			accepted = slices.DeleteFunc(accepted, func(ev core.Event) bool {
				return slices.ContainsFunc(out.Extra, func(x core.Event) bool { return x.DedupeKey == ev.DedupeKey })
			})
		}
		out.Leftover = accepted
		return out, nil
	}, &end); err != nil {
		return core.WaitResult{}, fmt.Errorf("wait %s: %w", req.SubscriptionID, err)
	}
	res.Leftover = end.Leftover
	if !interrupted {
		batch = append(batch, end.Extra...)
		sortByAt(batch)
		if len(batch) > 0 {
			res.Event, res.Events = batch[len(batch)-1], batch
		}
	}
	return res, nil
}

// collect receives the events of entry typ after the first ones until the
// quiet window or the max delay ends or Max is reached. The start and
// every message are journaled with their time; each Recv timeout is
// computed from the journaled times only.
func (w *Waiter) collect(ctx context.Context, d core.Durable, req core.WaitRequest, sub core.Subscription, typ string, batch []core.Event) ([]core.Event, bool, error) {
	b := req.Batch
	var start batchStart
	if err := d.Step(ctx, req.Prefix+"/batch-start", func(context.Context) (any, error) {
		return batchStart{At: w.clock.Now()}, nil
	}, &start); err != nil {
		return nil, false, fmt.Errorf("wait %s: %w", req.SubscriptionID, err)
	}
	last, cur := start.At, start.At // last event of the entry; latest journaled time
	for n := 1; len(batch) < b.Max; n++ {
		deadline := last.Add(b.Quiet)
		if md := start.At.Add(b.MaxDelay); md.Before(deadline) {
			deadline = md
		}
		timeout := deadline.Sub(cur)
		if timeout <= 0 {
			break // Recv: a negative timeout does not wait
		}
		var msg delivery
		ok, err := d.Recv(ctx, TopicPrefix+req.SubscriptionID, timeout, &msg)
		switch {
		case errors.Is(err, core.ErrInterrupted):
			return batch, true, nil
		case err != nil:
			return nil, false, fmt.Errorf("wait %s: %w", req.SubscriptionID, err)
		case msg.Cancelled:
			return batch, true, nil
		case !ok:
			return batch, false, nil
		}
		var got batchMsg
		if err := d.Step(ctx, fmt.Sprintf("%s/batch-%d", req.Prefix, n), func(context.Context) (any, error) {
			return batchMsg{At: w.clock.Now(), Event: msg.Event}, nil
		}, &got); err != nil {
			return nil, false, fmt.Errorf("wait %s: %w", req.SubscriptionID, err)
		}
		cur = got.At
		if before := len(batch); Accepts(sub, got.Event) {
			batch = addBatch(batch, []core.Event{got.Event}, typ, b.Max)
			if len(batch) > before {
				last = got.At
			}
		}
	}
	return batch, false, nil
}
