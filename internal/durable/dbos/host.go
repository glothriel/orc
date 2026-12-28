// Package dbos implements core.WorkflowHost and core.Durable on DBOS
// Transact (SQLite system database).
package dbos

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	_ "github.com/dbos-inc/dbos-transact-golang/dbos/driver/sqlite" // SQLite system database

	"orc/internal/core"
)

// WorkflowName is the name of the single registered workflow function.
const WorkflowName = "orc.RunWorkflowRun"

// foreverTimeout is the Recv timeout used in a loop for waits without a
// natural timeout.
const foreverTimeout = 24 * time.Hour

// noWaitTimeout is the DBOS Recv timeout of a Recv that does not wait
// (negative timeout): DBOS takes a pending message without waiting, so it
// only bounds the wait when there is none.
const noWaitTimeout = time.Millisecond

// Config configures the DBOS host.
type Config struct {
	// DatabaseURL is e.g. "sqlite:/data/dbos.db".
	DatabaseURL string
	// ApplicationVersion is pinned so a new binary recovers the workflows
	// started by the previous one (DBOS defaults to a hash of the binary).
	ApplicationVersion string
	Logger             *slog.Logger
	// PollInterval is how often DBOS checks SQLite for messages and events
	// written by another process (default DefaultPollInterval). Messages sent
	// by this process wake their receiver at once (patched DBOS, see
	// third_party/dbos-transact-golang/PATCHES.md).
	PollInterval time.Duration
}

// DefaultPollInterval is the default Config.PollInterval.
const DefaultPollInterval = time.Second

// Host runs workflows on DBOS.
type Host struct {
	ctx dbos.Context
	// pool is the system database pool the host opened itself (a sqlite:
	// URL), closed by Close; nil otherwise.
	pool *sql.DB
	fn   dbos.Workflow[core.RunInput, string]
	mu   sync.Mutex
	// running are the executions of this process, by workflow run, so Cancel
	// can interrupt one.
	running map[string]*execution
	// queues are the queues of children with a concurrency, by max, filled
	// lazily by queueFor.
	queues map[int]dbos.Queue
}

// execution is a running workflow function of this process.
type execution struct {
	stop context.CancelCauseFunc
	done chan struct{}
}

// errCancelled is the cause of an execution interrupted by Cancel.
var errCancelled = errors.New("workflow cancelled")

// New creates the DBOS context and registers wf. Call Launch before Start.
func New(ctx context.Context, cfg Config, wf core.WorkflowFunc) (*Host, error) {
	if cfg.ApplicationVersion == "" {
		cfg.ApplicationVersion = "orc-v1"
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = DefaultPollInterval
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	// DBOS lives until Close (dbos.Shutdown), not until ctx ends: a workflow
	// context cancelled for any other reason (here the process's signal
	// context on Ctrl-C) makes DBOS durably cancel every running workflow,
	// which recovery never resumes.
	dcfg := dbos.Config{
		AppName:            "orc",
		DatabaseURL:        cfg.DatabaseURL,
		ApplicationVersion: cfg.ApplicationVersion,
		ExecutorID:         "orc",
		Logger:             logger,

		NotificationPollingInterval: cfg.PollInterval,
	}
	pool, err := openSQLitePool(cfg.DatabaseURL)
	if err != nil {
		return nil, err
	}
	if pool != nil {
		dcfg.DatabaseURL = ""
		dcfg.SQLiteSystemDB = pool
	}
	dctx, err := dbos.NewContext(context.WithoutCancel(ctx), dcfg)
	if err != nil {
		if pool != nil {
			_ = pool.Close()
		}
		return nil, fmt.Errorf("dbos context: %w", err)
	}
	h := &Host{ctx: dctx, pool: pool, running: map[string]*execution{}, queues: map[int]dbos.Queue{}}
	h.fn = func(wctx dbos.Context, in core.RunInput) (string, error) {
		// a context of our own: DBOS's cancellation only stops a workflow
		// at its next step, a parked Recv would not notice it
		wctx, stop := dbos.WithCancelCause(wctx)
		defer h.track(in.WorkflowRunID, stop)()
		d := &durable{h: h, ctx: wctx}
		if err := wf(wctx, d, in); err != nil {
			return "", err
		}
		return "", nil
	}
	dbos.RegisterWorkflow(dctx, h.fn, dbos.WithWorkflowName(WorkflowName))
	return h, nil
}

// Start starts a workflow run; an existing ID is a no-op.
func (h *Host) Start(_ context.Context, in core.RunInput) error {
	if _, err := dbos.RunWorkflow(h.ctx, h.fn, in, dbos.WithWorkflowID(in.WorkflowRunID)); err != nil {
		return fmt.Errorf("start %s: %w", in.WorkflowRunID, err)
	}
	return nil
}

// Send delivers a message to a workflow run.
func (h *Host) Send(_ context.Context, workflowRunID, topic string, msg any) error {
	b, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("send %s/%s: %w", workflowRunID, topic, err)
	}
	if err := dbos.Send(h.ctx, workflowRunID, json.RawMessage(b), topic); err != nil {
		return fmt.Errorf("send %s/%s: %w", workflowRunID, topic, unknownWorkflow(err))
	}
	return nil
}

// track registers a running execution; the returned function ends it.
func (h *Host) track(id string, stop context.CancelCauseFunc) func() {
	ex := &execution{stop: stop, done: make(chan struct{})}
	h.mu.Lock()
	h.running[id] = ex
	h.mu.Unlock()
	return func() {
		h.mu.Lock()
		if h.running[id] == ex {
			delete(h.running, id)
		}
		h.mu.Unlock()
		stop(nil)
		close(ex.done)
	}
}

// Cancel stops a workflow run for good: DBOS marks its workflow CANCELLED,
// so it is never recovered, and the execution of this process, if any, is
// interrupted; Cancel returns once it stopped.
func (h *Host) Cancel(ctx context.Context, workflowRunID string) error {
	if err := dbos.CancelWorkflow(h.ctx, workflowRunID); err != nil {
		return fmt.Errorf("cancel %s: %w", workflowRunID, unknownWorkflow(err))
	}
	handle, err := dbos.RetrieveWorkflow[string](h.ctx, workflowRunID)
	if err != nil {
		return fmt.Errorf("cancel %s: %w", workflowRunID, unknownWorkflow(err))
	}
	st, err := handle.GetStatus()
	if err != nil {
		return fmt.Errorf("cancel %s: %w", workflowRunID, err)
	}
	if st.Status != dbos.WorkflowStatusCancelled {
		// a terminal status is kept by CancelWorkflow
		return fmt.Errorf("cancel %s: %w (%s)", workflowRunID, core.ErrWorkflowRunEnded, st.Status)
	}
	h.mu.Lock()
	ex := h.running[workflowRunID]
	h.mu.Unlock()
	if ex == nil {
		return nil
	}
	ex.stop(errCancelled)
	select {
	case <-ex.done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("cancel %s: %w", workflowRunID, ctx.Err())
	}
}

// unknownWorkflow marks a DBOS NonExistentWorkflow error with
// core.ErrNotFound, so callers can drop the message instead of retrying.
func unknownWorkflow(err error) error {
	if errors.Is(err, dbos.ErrNonExistentWorkflow) {
		return fmt.Errorf("%w: %w", core.ErrNotFound, err)
	}
	return err
}

// Launch starts DBOS and recovers interrupted workflow runs.
func (h *Host) Launch(_ context.Context) error {
	if err := dbos.Launch(h.ctx); err != nil {
		return fmt.Errorf("launch: %w", err)
	}
	return nil
}

// Close shuts DBOS down.
func (h *Host) Close(_ context.Context) error {
	// Waiting workflow runs stay pending in the system database and are
	// recovered by the next Launch, so there is no point in waiting long.
	if err := dbos.Shutdown(h.ctx, time.Second); err != nil {
		if h.pool != nil {
			_ = h.pool.Close()
		}
		return fmt.Errorf("shutdown: %w", err)
	}
	if h.pool != nil {
		if err := h.pool.Close(); err != nil {
			return fmt.Errorf("close system database: %w", err)
		}
	}
	return nil
}

// openSQLitePool opens the DBOS system database pool for a "sqlite:<path>"
// URL with synchronous=FULL on every connection (DBOS's own pool sets
// NORMAL on one connection after opening, so a URL pragma would not stick).
// The other settings are those of DBOS's pool. It returns nil for a URL that
// is not a plain sqlite: file path, which DBOS opens itself.
func openSQLitePool(databaseURL string) (*sql.DB, error) {
	path, ok := strings.CutPrefix(databaseURL, "sqlite:")
	if !ok || path == "" || strings.ContainsAny(path, "?#") || strings.HasPrefix(path, ":memory:") ||
		strings.HasPrefix(path, "file:") || strings.HasPrefix(path, "//") {
		return nil, nil
	}
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, fmt.Errorf("create system database dir %q: %w", dir, err)
		}
	}
	dsn := "file:" + (&url.URL{Path: path}).EscapedPath() +
		"?_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)" +
		"&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open system database %q: %w", path, err)
	}
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(4)
	db.SetConnMaxLifetime(time.Hour)
	return db, nil
}

// Wait blocks until a workflow run finishes and returns the error of the
// workflow function (tests and orc dev). A deadline of ctx bounds the
// wait (DBOS takes a timeout, not a context, so cancellation without a
// deadline is not observed).
func (h *Host) Wait(ctx context.Context, workflowRunID string) error {
	handle, err := dbos.RetrieveWorkflow[string](h.ctx, workflowRunID)
	if err != nil {
		return fmt.Errorf("retrieve %s: %w", workflowRunID, err)
	}
	opts := []dbos.GetResultOption{dbos.WithHandlePollingInterval(20 * time.Millisecond)}
	if dl, ok := ctx.Deadline(); ok {
		opts = append(opts, dbos.WithHandleTimeout(max(time.Until(dl), time.Millisecond)))
	}
	if _, err := handle.GetResult(opts...); err != nil {
		return fmt.Errorf("result %s: %w", workflowRunID, err)
	}
	return nil
}

// stepResult carries the outcome of a step function. Errors are part of
// the recorded result, so live and replayed executions see the same
// error message and DBOS never retries.
type stepResult struct {
	Out json.RawMessage `json:"out,omitempty"`
	Err string          `json:"err,omitempty"`
}

// durable is the core.Durable of one workflow execution. After a
// nondeterminism error the execution is diverged: steps run without being
// journaled and Send goes through the host, so the engine can still
// record the end of the workflow run and notify the parent.
type durable struct {
	h        *Host
	ctx      dbos.Context
	mu       sync.Mutex
	diverged bool
}

var _ core.Durable = (*durable)(nil)

func (d *durable) isDiverged() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.diverged
}

// check maps DBOS determinism errors to core.ErrNondeterminism.
func (d *durable) check(op string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, &dbos.Error{Code: dbos.ErrorCodeUnexpectedStep}) || errors.Is(err, dbos.ErrStepNondeterminism) {
		d.mu.Lock()
		d.diverged = true
		d.mu.Unlock()
		return fmt.Errorf("%s: %w: %w", op, core.ErrNondeterminism, err)
	}
	return fmt.Errorf("%s: %w", op, err)
}

func runStep(ctx context.Context, fn core.StepFunc) (stepResult, error) {
	v, err := fn(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return stepResult{}, fmt.Errorf("step interrupted: %w", ctx.Err())
		}
		return stepResult{Err: err.Error()}, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return stepResult{Err: fmt.Sprintf("encode step result: %v", err)}, nil
	}
	return stepResult{Out: b}, nil
}

func (d *durable) Step(ctx context.Context, name string, fn core.StepFunc, out any) error {
	var res stepResult
	var err error
	if d.isDiverged() {
		res, err = runStep(ctx, fn)
	} else {
		res, err = dbos.RunAsStep(d.ctx, func(sctx context.Context) (stepResult, error) {
			return runStep(sctx, fn)
		}, dbos.WithStepName(name), dbos.WithStepMaxRetries(0))
	}
	if err != nil {
		return d.check("step "+name, err)
	}
	if res.Err != "" {
		return errors.New(res.Err) //nolint:err113 // recorded step error, replayed by message
	}
	if out == nil || len(res.Out) == 0 {
		return nil
	}
	if err := json.Unmarshal(res.Out, out); err != nil {
		return fmt.Errorf("step %s: decode: %w", name, err)
	}
	return nil
}

func (d *durable) Recv(_ context.Context, topic string, timeout time.Duration, out any) (bool, error) {
	if d.isDiverged() {
		return false, fmt.Errorf("recv %s: %w", topic, core.ErrNondeterminism)
	}
	forever := timeout == 0
	switch {
	case forever:
		timeout = foreverTimeout
	case timeout < 0:
		timeout = noWaitTimeout
	}
	for {
		msg, err := dbos.Recv[json.RawMessage](d.ctx, topic, timeout)
		if errors.Is(err, dbos.ErrTimeout) {
			if forever {
				continue
			}
			return false, nil
		}
		if err != nil {
			return false, d.check("recv "+topic, err)
		}
		if out != nil && len(msg) > 0 {
			if err := json.Unmarshal(msg, out); err != nil {
				return true, fmt.Errorf("recv %s: decode: %w", topic, err)
			}
		}
		return true, nil
	}
}

func (d *durable) Send(ctx context.Context, workflowRunID, topic string, msg any) error {
	if d.isDiverged() {
		return d.h.Send(ctx, workflowRunID, topic, msg)
	}
	b, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("send %s/%s: %w", workflowRunID, topic, err)
	}
	return d.check("send "+workflowRunID+"/"+topic, unknownWorkflow(dbos.Send(d.ctx, workflowRunID, json.RawMessage(b), topic)))
}

func (d *durable) StartChild(_ context.Context, in core.RunInput) error {
	if d.isDiverged() {
		return fmt.Errorf("start child %s: %w", in.WorkflowRunID, core.ErrNondeterminism)
	}
	opts := []dbos.WorkflowOption{dbos.WithWorkflowID(in.WorkflowRunID)}
	if c := in.Concurrency; c != nil {
		q, err := d.h.queueFor(c.Max)
		if err != nil {
			return fmt.Errorf("start child %s: %w", in.WorkflowRunID, err)
		}
		opts = append(opts, dbos.WithQueue(q), dbos.WithQueuePartitionKey(c.Partition))
	}
	_, err := dbos.RunWorkflow(dbos.WithoutCancel(d.ctx), d.h.fn, in, opts...)
	return d.check("start child "+in.WorkflowRunID, err)
}

// queueFor returns the queue that runs at most max workflows per partition,
// registering it on first use. The queue is persisted, so children waiting in
// it start after a restart.
func (h *Host) queueFor(max int) (dbos.Queue, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if q, ok := h.queues[max]; ok {
		return q, nil
	}
	q, err := dbos.RegisterQueue(h.ctx, fmt.Sprintf("async-max-%d", max), dbos.WithPartitionConcurrency(max))
	if err != nil {
		return nil, fmt.Errorf("register queue for max %d: %w", max, err)
	}
	h.queues[max] = q
	return q, nil
}
