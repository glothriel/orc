// Package memory is an in-memory core.WorkflowHost and core.Durable with
// replay semantics, crash injection and nondeterminism detection. It is
// the test double of the DBOS-based implementation.
package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"orc/internal/core"
)

// entry is one journal record of a workflow.
type entry struct {
	Name   string
	Result json.RawMessage
	Err    string
	OK     bool
}

type workflow struct {
	in       core.RunInput
	journal  []entry
	running  bool
	finished bool
	// cancelled: stopped for good by Cancel (finished as well).
	cancelled bool
	// stop interrupts the running execution.
	stop     context.CancelFunc
	err      error
	done     chan struct{}
	wake     chan struct{}
	parked   bool
	topic    string
	deadline time.Time
}

// Host runs workflows in goroutines. A simulated crash cancels every
// running workflow; Launch replays all unfinished workflows from their
// journals, as a restarted process would.
type Host struct {
	mu      sync.Mutex
	clock   core.Clock
	wf      core.WorkflowFunc
	flows   map[string]*workflow
	order   []string
	queues  map[string]map[string][]json.RawMessage
	procCtx context.Context //nolint:containedctx // the simulated process lifetime
	cancel  context.CancelFunc
	crashed bool
	crashCh chan struct{}
	crashAt map[string]int
	idleCh  chan struct{}
	wg      sync.WaitGroup
}

// NewHost returns a host that runs wf for every workflow run.
func NewHost(clock core.Clock, wf core.WorkflowFunc) *Host {
	ctx, cancel := context.WithCancel(context.Background())
	return &Host{
		clock:   clock,
		wf:      wf,
		flows:   map[string]*workflow{},
		queues:  map[string]map[string][]json.RawMessage{},
		procCtx: ctx,
		cancel:  cancel,
		crashCh: make(chan struct{}),
		crashAt: map[string]int{},
		idleCh:  make(chan struct{}),
	}
}

// Start starts a workflow run; an existing ID is a no-op.
func (h *Host) Start(_ context.Context, in core.RunInput) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.startLocked(in)
	return nil
}

func (h *Host) startLocked(in core.RunInput) {
	if _, ok := h.flows[in.WorkflowRunID]; ok {
		return
	}
	w := &workflow{in: in, done: make(chan struct{}), wake: make(chan struct{})}
	h.flows[in.WorkflowRunID] = w
	h.order = append(h.order, in.WorkflowRunID)
	if !h.crashed {
		h.spawnLocked(w)
	}
}

func (h *Host) spawnLocked(w *workflow) {
	w.running = true
	ctx, stop := context.WithCancel(h.procCtx)
	w.stop = stop
	h.wg.Add(1)
	go h.run(ctx, w)
}

func (h *Host) run(ctx context.Context, w *workflow) {
	defer h.wg.Done()
	d := &durable{h: h, w: w, ctx: ctx}
	err := h.wf(ctx, d, w.in)
	h.mu.Lock()
	defer h.mu.Unlock()
	w.running, w.parked = false, false
	switch {
	case w.cancelled:
		h.finishLocked(w, fmt.Errorf("workflow %s: %w", w.in.WorkflowRunID, errCancelled))
	case ctx.Err() == nil:
		h.finishLocked(w, err)
	}
	w.stop()
	h.signalIdleLocked()
}

// errCancelled is the result of a cancelled workflow.
var errCancelled = errors.New("cancelled")

func (h *Host) finishLocked(w *workflow, err error) {
	if w.finished {
		return
	}
	w.finished, w.err = true, err
	close(w.done)
}

// Cancel stops a workflow for good: a running execution is interrupted
// (Cancel waits until it returned) and Launch never resumes it.
func (h *Host) Cancel(ctx context.Context, workflowRunID string) error {
	h.mu.Lock()
	w, ok := h.flows[workflowRunID]
	if !ok {
		h.mu.Unlock()
		return fmt.Errorf("cancel %s: %w", workflowRunID, core.ErrNotFound)
	}
	if w.finished && !w.cancelled {
		h.mu.Unlock()
		return fmt.Errorf("cancel %s: %w", workflowRunID, core.ErrWorkflowRunEnded)
	}
	w.cancelled = true
	if w.running {
		w.stop()
	} else {
		h.finishLocked(w, fmt.Errorf("workflow %s: %w", workflowRunID, errCancelled))
	}
	done := w.done
	h.mu.Unlock()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("cancel %s: %w", workflowRunID, ctx.Err())
	}
}

// Send delivers a message to a workflow run (from outside a workflow).
func (h *Host) Send(_ context.Context, workflowRunID, topic string, msg any) error {
	b, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("send %s/%s: %w", workflowRunID, topic, err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.enqueueLocked(workflowRunID, topic, b)
	return nil
}

func (h *Host) enqueueLocked(workflowRunID, topic string, b json.RawMessage) {
	q, ok := h.queues[workflowRunID]
	if !ok {
		q = map[string][]json.RawMessage{}
		h.queues[workflowRunID] = q
	}
	q[topic] = append(q[topic], b)
	if w, ok := h.flows[workflowRunID]; ok {
		close(w.wake)
		w.wake = make(chan struct{})
	}
}

// Launch waits for crashed workflows to stop and resumes every unfinished
// workflow with replay.
func (h *Host) Launch(_ context.Context) error {
	h.wg.Wait()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.crashed {
		h.procCtx, h.cancel = context.WithCancel(context.Background())
		h.crashed = false
		h.crashCh = make(chan struct{})
	}
	for _, id := range h.order {
		w := h.flows[id]
		if !w.finished && !w.running {
			h.spawnLocked(w)
		}
	}
	return nil
}

// Close cancels all workflows and waits for them to stop.
func (h *Host) Close(_ context.Context) error {
	h.mu.Lock()
	h.cancel()
	h.mu.Unlock()
	h.wg.Wait()
	return nil
}

// CrashAfter arms a simulated process crash right after the journal entry
// with the given 0-based index of the workflow run is recorded.
func (h *Host) CrashAfter(workflowRunID string, index int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.crashAt[workflowRunID] = index
}

// Crash simulates a process crash now.
func (h *Host) Crash() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.crashLocked()
}

// Crashed is closed when the armed crash happens.
func (h *Host) Crashed() <-chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.crashCh
}

func (h *Host) crashLocked() {
	if h.crashed {
		return
	}
	h.crashed = true
	h.cancel()
	close(h.crashCh)
	h.signalIdleLocked()
}

// Done returns a channel closed when the workflow run finishes.
func (h *Host) Done(workflowRunID string) (<-chan struct{}, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	w, ok := h.flows[workflowRunID]
	if !ok {
		return nil, fmt.Errorf("workflow %s: %w", workflowRunID, core.ErrNotFound)
	}
	return w.done, nil
}

// Result returns the error returned by a finished workflow function.
func (h *Host) Result(workflowRunID string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	w, ok := h.flows[workflowRunID]
	if !ok {
		return fmt.Errorf("workflow %s: %w", workflowRunID, core.ErrNotFound)
	}
	return w.err
}

// Journal returns the names of the recorded journal entries.
func (h *Host) Journal(workflowRunID string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	w, ok := h.flows[workflowRunID]
	if !ok {
		return nil
	}
	names := make([]string, len(w.journal))
	for i, e := range w.journal {
		names[i] = e.Name
	}
	return names
}

// Pending returns the number of undelivered messages on a topic.
func (h *Host) Pending(workflowRunID, topic string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.queues[workflowRunID][topic])
}

// Peek returns copies of the undelivered messages on a topic.
func (h *Host) Peek(workflowRunID, topic string) []json.RawMessage {
	h.mu.Lock()
	defer h.mu.Unlock()
	q := h.queues[workflowRunID][topic]
	out := make([]json.RawMessage, len(q))
	for i, m := range q {
		out[i] = append(json.RawMessage(nil), m...)
	}
	return out
}

// WaitIdle blocks until every running workflow is parked in Recv with no
// deliverable message and no due timeout.
func (h *Host) WaitIdle(ctx context.Context) error {
	for {
		h.mu.Lock()
		if h.idleLocked() {
			h.mu.Unlock()
			return nil
		}
		ch := h.idleCh
		h.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return fmt.Errorf("wait idle: %w", ctx.Err())
		}
	}
}

func (h *Host) idleLocked() bool {
	now := h.clock.Now()
	for _, w := range h.flows {
		if !w.running {
			continue
		}
		if !w.parked || len(h.queues[w.in.WorkflowRunID][w.topic]) > 0 {
			return false
		}
		if !w.deadline.IsZero() && !now.Before(w.deadline) {
			return false
		}
	}
	return true
}

func (h *Host) signalIdleLocked() {
	close(h.idleCh)
	h.idleCh = make(chan struct{})
}

// durable is the per-execution view of a workflow.
type durable struct {
	h   *Host
	w   *workflow
	ctx context.Context //nolint:containedctx // the simulated process lifetime
	pos int
}

var _ core.Durable = (*durable)(nil)

// replay returns the recorded entry at the current position, if any.
func (d *durable) replay(name string) (entry, bool, error) {
	d.h.mu.Lock()
	defer d.h.mu.Unlock()
	if err := d.ctx.Err(); err != nil {
		return entry{}, false, fmt.Errorf("%s: %w", name, err)
	}
	if d.pos >= len(d.w.journal) {
		return entry{}, false, nil
	}
	e := d.w.journal[d.pos]
	if e.Name != name {
		d.w.journal = d.w.journal[:d.pos]
		return entry{}, false, fmt.Errorf("journal entry %d: recorded %q, replayed %q: %w", d.pos, e.Name, name, core.ErrNondeterminism)
	}
	d.pos++
	return e, true, nil
}

// commitLocked appends a live entry, applies its effect and then fires an
// armed crash, so a crash never separates an effect from its record.
func (d *durable) commitLocked(e entry, effect func()) error {
	if err := d.ctx.Err(); err != nil {
		return fmt.Errorf("%s: %w", e.Name, err)
	}
	d.w.journal = append(d.w.journal, e)
	d.pos++
	if effect != nil {
		effect()
	}
	id := d.w.in.WorkflowRunID
	if idx, ok := d.h.crashAt[id]; ok && idx == len(d.w.journal)-1 {
		delete(d.h.crashAt, id)
		d.h.crashLocked()
		return fmt.Errorf("%s: %w", e.Name, context.Canceled)
	}
	return nil
}

func decode(e entry, out any) error {
	if e.Err != "" {
		return errors.New(e.Err) //nolint:err113 // recorded step error, replayed by message
	}
	if out == nil || len(e.Result) == 0 {
		return nil
	}
	if err := json.Unmarshal(e.Result, out); err != nil {
		return fmt.Errorf("decode %s: %w", e.Name, err)
	}
	return nil
}

func (d *durable) Step(ctx context.Context, name string, fn core.StepFunc, out any) error {
	if e, ok, err := d.replay(name); err != nil || ok {
		if err != nil {
			return err
		}
		return decode(e, out)
	}
	res, ferr := fn(ctx)
	if ferr != nil && ctx.Err() != nil {
		return fmt.Errorf("step %s: %w", name, ctx.Err())
	}
	e := entry{Name: name}
	if ferr != nil {
		e.Err = ferr.Error()
	} else {
		b, err := json.Marshal(res)
		if err != nil {
			e.Err = fmt.Sprintf("step %s: encode result: %v", name, err)
		} else {
			e.Result = b
		}
	}
	d.h.mu.Lock()
	err := d.commitLocked(e, nil)
	d.h.mu.Unlock()
	if err != nil {
		return err
	}
	return decode(e, out)
}

func (d *durable) Recv(_ context.Context, topic string, timeout time.Duration, out any) (bool, error) {
	name := "recv:" + topic
	if e, ok, err := d.replay(name); err != nil || ok {
		if err != nil {
			return false, err
		}
		return e.OK, decode(e, out)
	}
	var timer <-chan time.Time
	var deadline time.Time
	if timeout > 0 {
		deadline = d.h.clock.Now().Add(timeout)
		timer = d.h.clock.After(timeout)
	}
	id := d.w.in.WorkflowRunID
	for {
		d.h.mu.Lock()
		if q := d.h.queues[id][topic]; len(q) > 0 {
			e := entry{Name: name, Result: q[0], OK: true}
			err := d.commitLocked(e, func() { d.h.queues[id][topic] = q[1:] })
			d.w.parked = false
			d.h.mu.Unlock()
			if err != nil {
				return false, err
			}
			return true, decode(e, out)
		}
		if err := d.ctx.Err(); err != nil {
			d.w.parked = false
			d.h.mu.Unlock()
			return false, fmt.Errorf("%s: %w", name, err)
		}
		if timeout < 0 {
			err := d.commitLocked(entry{Name: name, OK: false}, nil)
			d.h.mu.Unlock()
			return false, err
		}
		d.w.parked, d.w.topic, d.w.deadline = true, topic, deadline
		wake := d.w.wake
		d.h.signalIdleLocked()
		d.h.mu.Unlock()
		select {
		case <-wake:
		case <-d.ctx.Done():
		case <-timer:
			d.h.mu.Lock()
			if len(d.h.queues[id][topic]) > 0 {
				d.h.mu.Unlock()
				continue
			}
			err := d.commitLocked(entry{Name: name, OK: false}, nil)
			d.w.parked = false
			d.h.mu.Unlock()
			return false, err
		}
	}
}

func (d *durable) Send(_ context.Context, workflowRunID, topic string, msg any) error {
	name := "send:" + workflowRunID + "/" + topic
	if _, ok, err := d.replay(name); err != nil || ok {
		return err
	}
	b, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	d.h.mu.Lock()
	defer d.h.mu.Unlock()
	return d.commitLocked(entry{Name: name}, func() { d.h.enqueueLocked(workflowRunID, topic, b) })
}

// StartChild starts the child at once: the memory host ignores Concurrency.
func (d *durable) StartChild(_ context.Context, in core.RunInput) error {
	name := "child:" + in.WorkflowRunID
	if _, ok, err := d.replay(name); err != nil || ok {
		return err
	}
	d.h.mu.Lock()
	defer d.h.mu.Unlock()
	return d.commitLocked(entry{Name: name}, func() { d.h.startLocked(in) })
}
