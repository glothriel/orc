package worker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"orc/internal/core"
	"orc/internal/sys"
)

// PoolSandboxes makes and re-opens the sandboxes of the pool: the
// GatewayDriver.
type PoolSandboxes interface {
	core.GatewaySandboxes
	// Attach returns the sleeping sandbox of spec.ID that the driver kept
	// across a restart, or core.ErrSandboxGone.
	Attach(ctx context.Context, spec core.SandboxSpec) (core.GatewaySandbox, error)
}

// PoolConfig bounds the awake sandboxes.
type PoolConfig struct {
	// MaxRunning is the number of sandboxes that may be awake at once; jobs
	// beyond it wait in a FIFO queue. 0 or less: no bound.
	MaxRunning int
	// SleepAfter is how long a sandbox stays awake after its last lease
	// ended (default 5m).
	SleepAfter time.Duration
	// DiskRetry is how long a job whose sandbox creation or wake was
	// declined for lack of disk space waits before it tries again (default
	// 30s).
	DiskRetry time.Duration
	// ReleaseWait is how long the release of a sleeping sandbox with caches
	// waits for a slot before it discards the disks (default 5m).
	ReleaseWait time.Duration
	// Images are the image names the worker has; empty: the worker ignores
	// the images of jobs (the host driver). WorkerID names the worker in errors.
	Images   []string
	WorkerID string
	// PluginSetups are the plugins' plugin setups, run at every grant.
	PluginSetups []PluginSetup
	// DynamicPluginSetups, when set, adds plugin setups known only later
	// (script plugins, synced from the control plane); it is read at every grant.
	DynamicPluginSetups func() []PluginSetup
	// PluginSetupTimeout bounds the commands of one plugin per grant
	// (default 2m).
	PluginSetupTimeout time.Duration
	Clock              core.Clock
	Logger             *slog.Logger
}

// DefaultDiskRetry is the wait before a declined wake or creation is tried
// again.
const DefaultDiskRetry = 30 * time.Second

// DefaultReleaseWait is the longest wait of a release for a slot.
const DefaultReleaseWait = 5 * time.Minute

// DefaultSleepAfter is the grace period of an idle sandbox.
const DefaultSleepAfter = 5 * time.Minute

// WorkflowRunSandboxes keeps one sandbox per workflow run
// (core.WorkflowRunSandboxes): created (or attached again after a restart)
// by the workflow run's first job, shared by its jobs, destroyed by Release
// (workspace.release). Sandboxes that can sleep (core.Sleeper) are a pool:
// at most MaxRunning are awake, one sleeps SleepAfter after its last lease
// ended, and a job that needs a slot waits in a FIFO queue until a sandbox
// sleeps or is released. Sandboxes that cannot sleep are never counted.
type WorkflowRunSandboxes struct {
	sandboxes PoolSandboxes
	cfg       PoolConfig
	mu        sync.Mutex
	slots     map[string]*workflowRunSlot
	awake     int
	waiters   []*slotWaiter
	// ignoredCaches logs once that the driver ignores sandbox.caches.
	ignoredCaches sync.Once
}

var _ core.WorkflowRunSandboxes = (*WorkflowRunSandboxes)(nil)

type slotWaiter struct{ ch chan struct{} }

type workflowRunSlot struct {
	// lock is a mutex that waits for a context too.
	lock chan struct{}
	// done is closed by Release: it ends the waits of the slot.
	done chan struct{}

	// below: guarded by lock
	id       string
	sb       core.GatewaySandbox
	sleeper  core.Sleeper
	asleep   bool
	counted  bool // holds one of the awake counts
	released bool
	leases   int
	// switching counts jobs waiting to switch the image; new leases queue
	// behind them. changed is closed (and replaced) when leases or switching
	// change.
	switching int
	changed   chan struct{}
	switcher  core.ImageSwitcher
	cacher    core.CacheSwitcher
	releaser  core.CacheReleaser
	lastUse   time.Time
	gen       int           // of the grace timer; a change cancels it
	stop      chan struct{} // of the running grace timer
}

// NewWorkflowRunSandboxes returns the workflow runs' sandboxes, made by
// sandboxes.
func NewWorkflowRunSandboxes(sandboxes PoolSandboxes, cfg PoolConfig) *WorkflowRunSandboxes {
	if cfg.SleepAfter <= 0 {
		cfg.SleepAfter = DefaultSleepAfter
	}
	if cfg.DiskRetry <= 0 {
		cfg.DiskRetry = DefaultDiskRetry
	}
	if cfg.ReleaseWait <= 0 {
		cfg.ReleaseWait = DefaultReleaseWait
	}
	if cfg.Clock == nil {
		cfg.Clock = sys.NewClock()
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	return &WorkflowRunSandboxes{sandboxes: sandboxes, cfg: cfg, slots: map[string]*workflowRunSlot{}}
}

func newSlot(id string) *workflowRunSlot {
	return &workflowRunSlot{lock: make(chan struct{}, 1), done: make(chan struct{}), changed: make(chan struct{}), id: id}
}

func (s *workflowRunSlot) acquire(ctx context.Context) error {
	// a free lock is taken even when ctx is done: select would pick at random
	select {
	case s.lock <- struct{}{}:
		return nil
	default:
	}
	select {
	case s.lock <- struct{}{}:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("sandbox: %w", ctx.Err())
	}
}

func (s *workflowRunSlot) unlock() { <-s.lock }

// jobLease is a job's hold on its workflow run's sandbox.
type jobLease struct {
	runID string
	// image is the image the job needs ("" keeps the sandbox's); shared
	// leases (of a child sharing its parent's sandbox) never switch.
	image string
	// caches are the caches the job names (name -> path).
	caches map[string]string
	shared bool
	mu     sync.Mutex
	slot   *workflowRunSlot
	ended  bool
}

type jobLeaseKey struct{}

// BeginJob returns a context with a lease taken on first use and end, which
// gives it up.
func (s *WorkflowRunSandboxes) BeginJob(ctx context.Context, sandboxRunID, image string, caches map[string]string) (context.Context, func()) {
	l := &jobLease{runID: sandboxRunID, image: image, caches: caches, shared: core.SharedSandboxImage(ctx)}
	var once sync.Once
	return context.WithValue(ctx, jobLeaseKey{}, l), func() { once.Do(func() { s.endLease(l) }) }
}

func (s *WorkflowRunSandboxes) endLease(l *jobLease) {
	l.mu.Lock()
	l.ended = true
	slot := l.slot
	l.mu.Unlock()
	if slot == nil {
		return
	}
	_ = slot.acquire(context.Background())
	defer slot.unlock()
	slot.leases--
	slot.notify()
	if slot.leases == 0 {
		s.idle(slot)
	}
}

// notify wakes the jobs that wait for a change of leases or switches. Call
// with the lock held.
func (s *workflowRunSlot) notify() {
	close(s.changed)
	s.changed = make(chan struct{})
}

// await waits for a notify and takes the lock again (also when ctx is done
// or the slot is released: the error says so, the lock is held either way).
// Call with the lock held.
func (s *workflowRunSlot) await(ctx context.Context) error {
	ch := s.changed
	s.unlock()
	var err error
	select {
	case <-ch:
	case <-ctx.Done():
		err = fmt.Errorf("waiting for the sandbox's image: %w", ctx.Err())
	case <-s.done:
		err = fmt.Errorf("waiting for the sandbox's image: %w", core.ErrReleased)
	}
	_ = s.acquire(context.WithoutCancel(ctx))
	return err
}

// freshLease returns the lease of ctx when it is for this workflow run and
// no call has taken it yet: a new job, which queues behind a pending switch.
// A lease already held never queues. Call with the slot's lock held.
func freshLease(ctx context.Context, runID string) *jobLease {
	l, ok := ctx.Value(jobLeaseKey{}).(*jobLease)
	if !ok || l.runID != runID {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ended || l.slot != nil {
		return nil
	}
	return l
}

// takeLease makes the lease of ctx (if it is for this workflow run) hold
// slot; it reports whether it does. Call with slot's lock held.
func takeLease(ctx context.Context, runID string, slot *workflowRunSlot) bool {
	l, ok := ctx.Value(jobLeaseKey{}).(*jobLease)
	if !ok || l.runID != runID {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ended {
		return false
	}
	if l.slot == nil {
		l.slot = slot
		slot.leases++
	}
	return true
}

// idle starts the grace period of a slot without leases. Call with the
// slot's lock held.
func (s *WorkflowRunSandboxes) idle(slot *workflowRunSlot) {
	slot.lastUse = s.cfg.Clock.Now()
	s.stopTimer(slot)
	if !slot.counted || slot.released {
		return
	}
	stop := make(chan struct{})
	slot.stop = stop
	slot.gen++
	gen := slot.gen
	after := s.cfg.Clock.After(s.cfg.SleepAfter)
	go func() {
		select {
		case <-after:
			s.graceOver(slot, gen)
		case <-stop:
		}
	}()
}

func (s *WorkflowRunSandboxes) stopTimer(slot *workflowRunSlot) {
	if slot.stop != nil {
		close(slot.stop)
		slot.stop = nil
	}
	slot.gen++
}

// sleepTimeout bounds a Sleep done by the grace timer, which holds the slot's
// lock: a hung snapshot must not block the workflow run's jobs. It covers the
// snapshot of a large VM's memory.
const sleepTimeout = 5 * time.Minute

// graceOver puts an idle sandbox to sleep and hands its slot to the first
// waiting job.
func (s *WorkflowRunSandboxes) graceOver(slot *workflowRunSlot, gen int) {
	_ = slot.acquire(context.Background())
	defer slot.unlock()
	if slot.gen != gen || slot.leases > 0 || !slot.counted || slot.released {
		return
	}
	slot.stop = nil
	ctx, cancel := context.WithTimeout(context.Background(), sleepTimeout)
	defer cancel()
	if err := slot.sleeper.Sleep(ctx); err != nil {
		s.cfg.Logger.Warn("sandbox sleep", "sandbox", slot.id, "error", err)
		s.idle(slot) // try again after another grace period
		return
	}
	slot.asleep = true
	slot.counted = false
	s.free()
}

// reserve takes an awake count, waiting in the FIFO queue when the pool is
// full; slot's done channel ends the wait too.
func (s *WorkflowRunSandboxes) reserve(ctx context.Context, slot *workflowRunSlot) error {
	s.mu.Lock()
	if s.cfg.MaxRunning <= 0 || (s.awake < s.cfg.MaxRunning && len(s.waiters) == 0) {
		s.awake++
		s.mu.Unlock()
		return nil
	}
	w := &slotWaiter{ch: make(chan struct{})}
	s.waiters = append(s.waiters, w)
	s.mu.Unlock()
	core.SandboxState(ctx, core.SandboxStateWaiting, "")
	var err error
	select {
	case <-w.ch:
		return nil
	case <-ctx.Done():
		err = fmt.Errorf("waiting for a sandbox: %w", ctx.Err())
	case <-slot.done:
		err = fmt.Errorf("waiting for a sandbox: %w", core.ErrReleased)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-w.ch: // handed a slot at the same time: pass it on
		s.freeLocked()
	default:
		if i := slices.Index(s.waiters, w); i >= 0 {
			s.waiters = slices.Delete(s.waiters, i, i+1)
		}
	}
	return err
}

func (s *WorkflowRunSandboxes) free() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.freeLocked()
}

// freeLocked gives up an awake count: the first waiter takes it over.
func (s *WorkflowRunSandboxes) freeLocked() {
	if len(s.waiters) > 0 {
		w := s.waiters[0]
		s.waiters = s.waiters[1:]
		close(w.ch)
		return
	}
	s.awake--
}

// bind records the sandbox of the slot and the capabilities it has.
func (slot *workflowRunSlot) bind(sb core.GatewaySandbox) {
	slot.sb = sb
	slot.sleeper, slot.switcher, slot.cacher, slot.releaser = nil, nil, nil, nil
	c := capsOf(sb)
	if c.sleep {
		slot.sleeper, _ = sb.(core.Sleeper)
	}
	if c.image {
		slot.switcher, _ = sb.(core.ImageSwitcher)
	}
	if c.caches {
		slot.cacher, _ = sb.(core.CacheSwitcher)
	}
	if c.releaseCaches {
		slot.releaser, _ = sb.(core.CacheReleaser)
	}
}

// slotFor returns the slot of a workflow run, made if there is none.
func (s *WorkflowRunSandboxes) slotFor(sandboxRunID string) *workflowRunSlot {
	s.mu.Lock()
	defer s.mu.Unlock()
	slot, ok := s.slots[sandboxRunID]
	if !ok {
		slot = newSlot(core.WorkflowRunSandboxID(sandboxRunID))
		s.slots[sandboxRunID] = slot
	}
	return slot
}

// Sandbox returns the workflow run's sandbox, awake: it is created (or
// attached again after a restart and woken) on first use, waiting for a
// slot when too many are awake. With a lease in ctx (BeginJob) the sandbox
// stays awake until the lease ends, else for the grace period.
func (s *WorkflowRunSandboxes) Sandbox(ctx context.Context, sandboxRunID string) (core.GatewaySandbox, error) {
	slot := s.slotFor(sandboxRunID)
	if err := slot.acquire(ctx); err != nil {
		return nil, err
	}
	defer slot.unlock()
	pending := false // this call counts in slot.switching
	defer func() {
		if pending {
			slot.switching--
			slot.notify()
		}
	}()
	for {
		if slot.released {
			return nil, fmt.Errorf("sandbox of workflow run %s: %w", sandboxRunID, core.ErrReleased)
		}
		l := freshLease(ctx, sandboxRunID)
		var image string
		var caches map[string]string
		var shared bool
		if l != nil {
			image, caches, shared = l.image, l.caches, l.shared
			if len(s.cfg.Images) == 0 {
				image = ""
			} else if image != "" && !slices.Contains(s.cfg.Images, image) {
				return nil, fmt.Errorf("sandbox of workflow run %s: image %q is not available on worker %s", sandboxRunID, image, s.cfg.WorkerID)
			}
			if slot.switching > 0 && !pending {
				// a new job queues behind a pending switch
				if err := slot.await(ctx); err != nil {
					return nil, err
				}
				continue
			}
		}
		s.stopTimer(slot)
		err := s.ensureAwake(ctx, slot, image, caches, shared)
		if errors.Is(err, errSwitchWait) {
			if !pending {
				pending = true
				slot.switching++
			}
			if err := slot.await(ctx); err != nil {
				return nil, err
			}
			continue
		}
		if err != nil {
			if slot.counted && slot.leases == 0 {
				s.idle(slot)
			}
			return nil, fmt.Errorf("sandbox of workflow run %s: %w", sandboxRunID, err)
		}
		break
	}
	if !takeLease(ctx, sandboxRunID, slot) && slot.leases == 0 {
		s.idle(slot)
	}
	return slot.sb, nil
}

// errSwitchWait: the image or the caches must change but leases are held.
var errSwitchWait = errors.New("waiting for the leases to end")

// ensureAwake makes the slot's sandbox exist and run on image ("" keeps the
// current one; shared never switches). It returns errSwitchWait when the
// image must change but a lease is held. Call with the slot's lock held.
func (s *WorkflowRunSandboxes) ensureAwake(ctx context.Context, slot *workflowRunSlot, image string, caches map[string]string, shared bool) error {
	if slot.sb == nil {
		spec := core.SandboxSpec{ID: slot.id}
		sb, err := s.sandboxes.Attach(ctx, spec)
		switch {
		case err == nil:
			slot.bind(sb)
			slot.asleep = slot.sleeper != nil
		case errors.Is(err, core.ErrSandboxGone):
			if core.CreateForbidden(ctx) {
				return err
			}
			spec.Image = image
			spec.Caches = cacheMounts(caches)
			return s.create(ctx, slot, spec)
		default:
			return fmt.Errorf("attach: %w", err)
		}
	}
	if image != "" && slot.switcher != nil && slot.sleeper != nil {
		if cur := slot.switcher.Image(); cur != image {
			if shared {
				return fmt.Errorf("the sandbox is on image %q, the job needs %q and shares the sandbox, which it cannot switch", cur, image)
			}
			if slot.leases > 0 {
				return errSwitchWait
			}
			if err := slot.switcher.SwitchImage(ctx, image); err != nil {
				return fmt.Errorf("switch image to %q: %w", image, err)
			}
			s.stopped(slot)
		}
	}
	if err := s.ensureCaches(ctx, slot, caches, shared); err != nil {
		return err
	}
	if !slot.asleep {
		return nil
	}
	if err := s.reserve(ctx, slot); err != nil {
		return err
	}
	for {
		core.SandboxState(ctx, core.SandboxStateWaking, "")
		err := slot.sleeper.Wake(ctx)
		if err == nil {
			break
		}
		if errors.Is(err, core.ErrNoDiskSpace) {
			// declined: nothing started; the job keeps its place and retries
			if werr := s.declined(ctx, slot, err); werr != nil {
				s.free()
				return werr
			}
			continue
		}
		_ = slot.sleeper.Sleep(context.WithoutCancel(ctx)) // no half-started VM
		s.free()
		return fmt.Errorf("wake: %w", err)
	}
	slot.asleep = false
	slot.counted = true
	return nil
}

// stopped records that the sandbox was stopped by a switch: it sleeps until
// the next wake and no longer holds an awake count. Call with the slot's lock
// held.
func (s *WorkflowRunSandboxes) stopped(slot *workflowRunSlot) {
	if slot.counted {
		slot.counted = false
		s.free()
	}
	slot.asleep = true
}

// ensureCaches attaches the caches of the job that the sandbox lacks: the
// owner's job waits until no lease is held and switches the sandbox, a shared
// job fails. A name attached with another absolute path fails the job. A
// sandbox without caches ignores them (logged once). Call with the slot's lock
// held.
func (s *WorkflowRunSandboxes) ensureCaches(ctx context.Context, slot *workflowRunSlot, caches map[string]string, shared bool) error {
	if len(caches) == 0 {
		return nil
	}
	if slot.cacher == nil || slot.sleeper == nil {
		s.warnIgnoredCaches()
		return nil
	}
	have := map[string]string{}
	for _, m := range slot.cacher.Caches() {
		have[m.Name] = m.Path
	}
	var missing []string
	for _, name := range slices.Sorted(maps.Keys(caches)) {
		path, ok := have[name]
		switch {
		case !ok:
			missing = append(missing, name)
		case path != "" && strings.HasPrefix(path, "/") && strings.HasPrefix(caches[name], "/") && path != caches[name]:
			return fmt.Errorf("cache %q is attached to the sandbox at %s, the job names %s", name, path, caches[name])
		}
	}
	if len(missing) == 0 {
		return nil
	}
	if shared {
		return fmt.Errorf("the job needs the %s of the sandbox it shares, which lack(s) them and cannot add caches: name them in the workflow run that owns the sandbox", cachesWord(missing))
	}
	if slot.leases > 0 {
		return errSwitchWait
	}
	if err := slot.cacher.SwitchCaches(ctx, cacheMounts(caches)); err != nil {
		return fmt.Errorf("switch caches: %w", err)
	}
	s.stopped(slot)
	return nil
}

func (s *WorkflowRunSandboxes) warnIgnoredCaches() {
	s.ignoredCaches.Do(func() {
		s.cfg.Logger.Warn("sandbox.caches is ignored: the sandbox driver has no caches")
	})
}

func cachesWord(names []string) string {
	if len(names) == 1 {
		return "cache " + strconv.Quote(names[0])
	}
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = strconv.Quote(n)
	}
	return "caches " + strings.Join(quoted, ", ")
}

// cacheMounts are the caches of a job as mounts, sorted by name.
func cacheMounts(caches map[string]string) []core.CacheMount {
	out := make([]core.CacheMount, 0, len(caches))
	for _, name := range slices.Sorted(maps.Keys(caches)) {
		out = append(out, core.CacheMount{Name: name, Path: caches[name]})
	}
	return out
}

// create makes the workflow run's sandbox. A new one is taken to be a
// sleeper until it shows it is not, so the slot is reserved first.
func (s *WorkflowRunSandboxes) create(ctx context.Context, slot *workflowRunSlot, spec core.SandboxSpec) error {
	if err := s.reserve(ctx, slot); err != nil {
		return err
	}
	var sb core.GatewaySandbox
	for {
		var err error
		sb, err = s.sandboxes.Create(ctx, spec)
		if err == nil {
			break
		}
		if errors.Is(err, core.ErrNoDiskSpace) {
			if werr := s.declined(ctx, slot, err); werr == nil {
				continue
			} else {
				err = werr
			}
		}
		s.free()
		return err
	}
	slot.bind(sb)
	if len(spec.Caches) > 0 && slot.cacher == nil {
		s.warnIgnoredCaches()
	}
	if slot.sleeper == nil {
		s.free()
		return nil
	}
	slot.counted = true
	return nil
}

// declined reports that a creation or wake was declined for lack of disk
// space (the reason shows in the job's sandbox event) and waits DiskRetry
// before the caller tries again; cancelling ctx or releasing the workflow
// run ends the wait with an error.
func (s *WorkflowRunSandboxes) declined(ctx context.Context, slot *workflowRunSlot, reason error) error {
	s.cfg.Logger.Warn("sandbox declined", "sandbox", slot.id, "error", reason)
	core.SandboxState(ctx, core.SandboxStateWaiting, reason.Error())
	select {
	case <-s.cfg.Clock.After(s.cfg.DiskRetry):
		return nil
	case <-ctx.Done():
		return fmt.Errorf("waiting for disk space: %w", ctx.Err())
	case <-slot.done:
		return fmt.Errorf("waiting for disk space: %w", core.ErrReleased)
	}
}

// Release ends the workflow run's sandbox, also one that no job of this
// process has used yet (by its ID, through the driver). A sandbox with caches
// returns its disks when succeeded (the workflow run ended success) and
// discards them otherwise; a sleeping one waits for a slot first, at most
// ReleaseWait, and discards on timeout or when ctx ends.
func (s *WorkflowRunSandboxes) Release(ctx context.Context, sandboxRunID string, succeeded bool) error {
	slot := s.slotFor(sandboxRunID)
	s.mu.Lock()
	select {
	case <-slot.done:
	default:
		close(slot.done) // ends the waits of the slot
	}
	s.mu.Unlock()
	waitCtx := ctx
	ctx = context.WithoutCancel(ctx)
	if err := slot.acquire(ctx); err != nil {
		return err
	}
	defer slot.unlock()
	slot.released = true
	s.stopTimer(slot)
	sb := slot.sb
	asleep := slot.asleep
	slot.sb = nil
	if sb == nil {
		// a sandbox of an earlier process that no job has opened yet; the
		// driver keeps only sleeping ones
		var err error
		sb, err = s.sandboxes.Attach(ctx, core.SandboxSpec{ID: slot.id})
		if errors.Is(err, core.ErrSandboxGone) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("sandbox of workflow run %s: %w", sandboxRunID, err)
		}
		asleep = true
		slot.bind(sb)
		slot.sb = nil
	}
	counted := slot.counted
	slot.counted = false
	var errs []error
	if slot.releaser != nil && slot.cacher != nil && len(slot.cacher.Caches()) > 0 {
		if succeeded && asleep && slot.sleeper != nil {
			var err error
			if counted, err = s.reserveForRelease(waitCtx); err != nil {
				s.cfg.Logger.Warn("sandbox release: no slot to clean up the caches, discarding them", "sandbox", slot.id, "error", err)
				succeeded = false
			}
		}
		if err := slot.releaser.ReleaseCaches(ctx, succeeded); err != nil {
			errs = append(errs, err)
		}
	}
	if counted {
		s.free()
	}
	if err := sb.Destroy(ctx); err != nil {
		errs = append(errs, err)
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("sandbox of workflow run %s: %w", sandboxRunID, err)
	}
	return nil
}

// reserveForRelease takes an awake count for the cleanup of a sleeping
// sandbox, waiting at most ReleaseWait; it reports whether it holds one.
func (s *WorkflowRunSandboxes) reserveForRelease(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.ReleaseWait)
	defer cancel()
	// the slot's done channel is closed by Release itself: it must not end this wait
	if err := s.reserve(ctx, &workflowRunSlot{done: make(chan struct{})}); err != nil {
		return false, err
	}
	return true, nil
}

// holds reports whether a slot of the pool holds the sandbox.
func (s *WorkflowRunSandboxes) holds(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, slot := range s.slots {
		if slot.id == id {
			return true
		}
	}
	return false
}

// DestroyKept destroys the kept sandboxes with the given IDs (the sandboxes
// of ended or unknown workflow runs, see Register). An ID the driver does not
// keep is skipped. It returns the first error after trying all.
func (s *WorkflowRunSandboxes) DestroyKept(ctx context.Context, ids []string) error {
	ctx = context.WithoutCancel(ctx)
	var first error
	for _, id := range ids {
		if s.holds(id) {
			continue // a workflow run of this worker still has it
		}
		sb, err := s.sandboxes.Attach(ctx, core.SandboxSpec{ID: id})
		if errors.Is(err, core.ErrSandboxGone) {
			continue
		}
		if err == nil {
			err = sb.Destroy(ctx)
		}
		if err != nil && first == nil {
			first = fmt.Errorf("sandbox %s: %w", id, err)
		}
	}
	return first
}

// Exec returns an Exec of the workflow run's sandbox with a grant of access,
// after the plugin setups ran. A failing plugin setup revokes the grant.
func (s *WorkflowRunSandboxes) Exec(ctx context.Context, sandboxRunID string, access core.JobGrant) (core.Exec, func(), error) {
	return s.exec(ctx, sandboxRunID, access, true)
}

// ExecWithoutPluginSetup is Exec without the plugin setups.
func (s *WorkflowRunSandboxes) ExecWithoutPluginSetup(ctx context.Context, sandboxRunID string, access core.JobGrant) (core.Exec, func(), error) {
	return s.exec(ctx, sandboxRunID, access, false)
}

func (s *WorkflowRunSandboxes) exec(ctx context.Context, sandboxRunID string, access core.JobGrant, setups bool) (core.Exec, func(), error) {
	sb, grant, err := s.grant(ctx, sandboxRunID, access, setups)
	if err != nil {
		return nil, nil, err
	}
	var once sync.Once
	return SandboxExec{Sandbox: sb, Env: grant.Env}, func() { once.Do(func() { sb.Revoke(grant.Token) }) }, nil
}

// Grant returns the workflow run's sandbox and a grant of access, after the
// plugin setups ran. A failing plugin setup revokes the grant.
func (s *WorkflowRunSandboxes) Grant(ctx context.Context, sandboxRunID string, access core.JobGrant) (core.GatewaySandbox, core.SandboxGrant, error) {
	return s.grant(ctx, sandboxRunID, access, true)
}

func (s *WorkflowRunSandboxes) grant(ctx context.Context, sandboxRunID string, access core.JobGrant, setups bool) (core.GatewaySandbox, core.SandboxGrant, error) {
	sb, err := s.Sandbox(ctx, sandboxRunID)
	if err != nil {
		return nil, core.SandboxGrant{}, err
	}
	grant, err := sb.Grant(access)
	if err != nil {
		return nil, core.SandboxGrant{}, fmt.Errorf("sandbox of workflow run %s: %w", sandboxRunID, err)
	}
	if setups {
		setups := s.cfg.PluginSetups
		if s.cfg.DynamicPluginSetups != nil {
			setups = append(slices.Clone(setups), s.cfg.DynamicPluginSetups()...)
		}
		if err := runPluginSetups(ctx, SandboxExec{Sandbox: sb, Env: grant.Env}, setups, s.cfg.PluginSetupTimeout, access); err != nil {
			sb.Revoke(grant.Token)
			return nil, core.SandboxGrant{}, err
		}
	}
	return sb, grant, nil
}

// SandboxExec is a core.Exec whose commands run in a sandbox, with Env
// (a grant's) under each command's own.
type SandboxExec struct {
	Sandbox core.Sandbox
	Env     map[string]string
}

var _ core.Exec = SandboxExec{}

// Run runs the command in the sandbox; a non-zero exit code is not an
// error. Shell runs Command through "bash -lc".
func (e SandboxExec) Run(ctx context.Context, spec core.ExecSpec) (core.ExecResult, error) {
	if spec.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, spec.Timeout)
		defer cancel()
	}
	args := append([]string{spec.Command}, spec.Args...)
	if spec.Shell {
		args = []string{"bash", "-lc", spec.Command}
	}
	env := maps.Clone(e.Env)
	if env == nil {
		env = map[string]string{}
	}
	for _, kv := range spec.Env {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	var stdout, stderr bytes.Buffer
	code, err := e.Sandbox.Exec(ctx, core.SandboxExec{Args: args, Env: env, Dir: spec.Dir, Stdout: &stdout, Stderr: &stderr})
	res := core.ExecResult{ExitCode: code, Stdout: stdout.String(), Stderr: stderr.String()}
	if ctx.Err() != nil {
		return res, fmt.Errorf("exec %s: %w", args[0], ctx.Err())
	}
	if err != nil {
		return res, fmt.Errorf("exec %s: %w", args[0], err)
	}
	return res, nil
}
