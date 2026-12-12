package events

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"orc/internal/core"
)

// PollerDeps are the dependencies of a poller.
type PollerDeps struct {
	Source  core.Source
	Cursors core.CursorStore
	// Subscriptions are read each pass for the entities waiting workflow runs name.
	Subscriptions core.SubscriptionLister
	Queue         Enqueuer
	Clock         core.Clock
	Logger        *slog.Logger
}

// Poller lists changed entities of one source periodically and enqueues
// them; its cursor is stored under poll:<name>.
type Poller struct {
	name     string
	interval time.Duration
	d        PollerDeps
}

// NewPoller returns a poller.
func NewPoller(name string, interval time.Duration, d PollerDeps) *Poller {
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	return &Poller{name: name, interval: interval, d: d}
}

// Run polls at once and then every interval until ctx is done.
func (p *Poller) Run(ctx context.Context) error {
	for {
		if err := p.Poll(ctx); err != nil {
			p.d.Logger.Warn("poll failed", "source", p.name, "err", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-p.d.Clock.After(p.interval):
		}
	}
}

// Poll runs one pass: Changed since the cursor, Enqueue, store the cursor.
func (p *Poller) Poll(ctx context.Context) error {
	key := "poll:" + p.name
	cur, err := p.d.Cursors.Get(ctx, key)
	if errors.Is(err, core.ErrNotFound) {
		cur, err = core.PollCursor{Name: key}, nil
	}
	if err != nil {
		return fmt.Errorf("poll %s: %w", p.name, err)
	}
	refs, next, changedErr := p.d.Source.Changed(ctx, cur)
	// Subscribed entities are refetched on every pass, also when Changed
	// fails, so a search error cannot hide them.
	seen := map[core.EntityRef]bool{}
	for _, ref := range append(refs, p.subscribed(ctx)...) {
		if !seen[ref] {
			seen[ref] = true
			p.d.Queue.Enqueue(ref)
		}
	}
	if changedErr != nil {
		return fmt.Errorf("poll %s: %w", p.name, changedErr)
	}
	next.Name = key
	if err := p.d.Cursors.Put(ctx, next); err != nil {
		return fmt.Errorf("poll %s: %w", p.name, err)
	}
	return nil
}

func (p *Poller) subscribed(ctx context.Context) []core.EntityRef {
	if p.d.Subscriptions == nil {
		return nil
	}
	subs, err := p.d.Subscriptions.All(ctx)
	if err != nil {
		p.d.Logger.Warn("listing subscriptions failed", "source", p.name, "err", err)
		return nil
	}
	return p.d.Source.Subscribed(subs)
}
