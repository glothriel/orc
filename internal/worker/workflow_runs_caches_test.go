package worker_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/worker"
)

// cacheSandbox is a sandbox that sleeps and has caches.
type cacheSandbox struct {
	core.GatewaySandbox
	mu        sync.Mutex
	caches    []core.CacheMount
	asleep    bool
	switches  [][]core.CacheMount
	wakes     int
	released  []bool
	destroyed int
}

func (s *cacheSandbox) Sleep(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asleep = true
	return nil
}

func (s *cacheSandbox) Wake(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asleep = false
	s.wakes++
	return nil
}

func (s *cacheSandbox) Caches() []core.CacheMount {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]core.CacheMount(nil), s.caches...)
}

func (s *cacheSandbox) SwitchCaches(_ context.Context, caches []core.CacheMount) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.caches, s.asleep = caches, true
	s.switches = append(s.switches, caches)
	return nil
}

func (s *cacheSandbox) ReleaseCaches(_ context.Context, succeeded bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.released = append(s.released, succeeded)
	return nil
}

func (s *cacheSandbox) Destroy(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.destroyed++
	return nil
}

func (s *cacheSandbox) state() (asleep bool, switches [][]core.CacheMount, released []bool, destroyed int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.asleep, append([][]core.CacheMount(nil), s.switches...), append([]bool(nil), s.released...), s.destroyed
}

type cacheSandboxes struct {
	mu    sync.Mutex
	made  map[string]*cacheSandbox
	kept  map[string]*cacheSandbox
	specs []core.SandboxSpec
	plain bool // sandboxes that sleep but have no caches
}

func (d *cacheSandboxes) Create(_ context.Context, spec core.SandboxSpec) (core.GatewaySandbox, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.specs = append(d.specs, spec)
	sb := &cacheSandbox{caches: spec.Caches}
	if d.made == nil {
		d.made = map[string]*cacheSandbox{}
	}
	d.made[spec.ID] = sb
	if d.plain {
		return &sleepySandbox{}, nil
	}
	return sb, nil
}

func (d *cacheSandboxes) Attach(_ context.Context, spec core.SandboxSpec) (core.GatewaySandbox, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if sb := d.kept[spec.ID]; sb != nil {
		return sb, nil
	}
	return nil, core.ErrSandboxGone
}

func (d *cacheSandboxes) sandbox(owner string) *cacheSandbox {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.made[core.WorkflowRunSandboxID(owner)]
}

func cachePool(drv *cacheSandboxes, cfg worker.PoolConfig) *worker.WorkflowRunSandboxes {
	cfg.Images = []string{"default"}
	return worker.NewWorkflowRunSandboxes(drv, cfg)
}

func takeCaches(ctx context.Context, p *worker.WorkflowRunSandboxes, owner string, caches map[string]string) (done chan error, end func()) {
	jctx, end := p.BeginJob(ctx, owner, "", caches)
	done = make(chan error, 1)
	go func() {
		_, err := p.Sandbox(jctx, owner)
		done <- err
	}()
	return done, end
}

func cachesPending(t *testing.T, done chan error) {
	t.Helper()
	select {
	case err := <-done:
		t.Fatalf("returned early: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestCachesAtCreate(t *testing.T) {
	ctx := context.Background()
	drv := &cacheSandboxes{}
	p := cachePool(drv, worker.PoolConfig{})

	d1, end1 := takeCaches(ctx, p, "a", map[string]string{"go": "/go", "cargo": "~/.cargo"})
	require.NoError(t, <-d1)
	require.Equal(t, []core.CacheMount{{Name: "cargo", Path: "~/.cargo"}, {Name: "go", Path: "/go"}}, drv.specs[0].Caches, "sorted by name")

	// the same caches, fewer, or none switch nothing
	d2, end2 := takeCaches(ctx, p, "a", map[string]string{"go": "/go"})
	require.NoError(t, <-d2)
	d3, end3 := takeCaches(ctx, p, "a", nil)
	require.NoError(t, <-d3)

	end1()
	end2()
	end3()
}

// TestCachesSwitchRunsAfterLeasesEnd: a new cache waits while a job holds the
// sandbox, then the sandbox is switched and woken cold.
func TestCachesSwitchRunsAfterLeasesEnd(t *testing.T) {
	ctx := context.Background()
	drv := &cacheSandboxes{}
	p := cachePool(drv, worker.PoolConfig{})
	d1, end1 := takeCaches(ctx, p, "a", map[string]string{"go": "/go"})
	require.NoError(t, <-d1)
	d2, end2 := takeCaches(ctx, p, "a", map[string]string{"go": "/go", "docker": "/var/lib/docker"})
	cachesPending(t, d2)
	end1()
	require.NoError(t, <-d2)
	asleep, sw, _, _ := drv.sandbox("a").state()
	require.Len(t, sw, 1)
	require.Equal(t, []core.CacheMount{{Name: "docker", Path: "/var/lib/docker"}, {Name: "go", Path: "/go"}}, sw[0])
	require.False(t, asleep, "woken cold after the switch")
	require.Equal(t, 1, drv.sandbox("a").wakes)
	end2()
}

func TestCachesSharedChild(t *testing.T) {
	ctx := context.Background()
	drv := &cacheSandboxes{}
	p := cachePool(drv, worker.PoolConfig{})
	d1, end1 := takeCaches(ctx, p, "a", map[string]string{"go": "/go"})
	require.NoError(t, <-d1)
	defer end1()

	shared := core.WithSharedSandboxImage(ctx)
	// a cache the sandbox has is fine
	d2, end2 := takeCaches(shared, p, "a", map[string]string{"go": "/go"})
	require.NoError(t, <-d2)
	defer end2()
	// one it lacks fails clearly and switches nothing
	d3, end3 := takeCaches(shared, p, "a", map[string]string{"go": "/go", "cargo": "~/.cargo"})
	defer end3()
	err := <-d3
	require.ErrorContains(t, err, `cache "cargo"`)
	require.ErrorContains(t, err, "cannot add caches")
	_, sw, _, _ := drv.sandbox("a").state()
	require.Empty(t, sw)
}

func TestCachesPathConflict(t *testing.T) {
	ctx := context.Background()
	drv := &cacheSandboxes{}
	p := cachePool(drv, worker.PoolConfig{})
	d1, end1 := takeCaches(ctx, p, "a", map[string]string{"docker": "/var/lib/docker"})
	require.NoError(t, <-d1)
	end1()
	d2, end2 := takeCaches(ctx, p, "a", map[string]string{"docker": "/data"})
	defer end2()
	require.ErrorContains(t, <-d2, `cache "docker" is attached to the sandbox at /var/lib/docker`)
	// a relative path is mounted per job and may differ
	d3, end3 := takeCaches(ctx, p, "a", map[string]string{"docker": "x"})
	defer end3()
	require.NoError(t, <-d3)
}

func TestCachesIgnoredWithoutCapability(t *testing.T) {
	ctx := context.Background()
	drv := &cacheSandboxes{plain: true}
	p := cachePool(drv, worker.PoolConfig{})
	d1, end1 := takeCaches(ctx, p, "a", map[string]string{"go": "/go"})
	require.NoError(t, <-d1)
	d2, end2 := takeCaches(ctx, p, "a", map[string]string{"cargo": "~/.cargo"})
	require.NoError(t, <-d2)
	end1()
	end2()
	require.NoError(t, p.Release(ctx, "a", true))
}

func TestReleaseOutcome(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		succeeded bool
		caches    map[string]string
		want      []bool
	}{
		{true, map[string]string{"go": "/go"}, []bool{true}},
		{false, map[string]string{"go": "/go"}, []bool{false}},
		{true, nil, nil}, // no caches: nothing to return
	} {
		drv := &cacheSandboxes{}
		p := cachePool(drv, worker.PoolConfig{})
		d, end := takeCaches(ctx, p, "a", tc.caches)
		require.NoError(t, <-d)
		end()
		sb := drv.sandbox("a")
		require.NoError(t, p.Release(ctx, "a", tc.succeeded))
		_, _, released, destroyed := sb.state()
		require.Equal(t, tc.want, released, "%v", tc)
		require.Equal(t, 1, destroyed)
	}
}

func keptCacheSandbox(drv *cacheSandboxes, owner string) *cacheSandbox {
	sb := &cacheSandbox{asleep: true, caches: []core.CacheMount{{Name: "go", Path: "/go"}}}
	if drv.kept == nil {
		drv.kept = map[string]*cacheSandbox{}
	}
	drv.kept[core.WorkflowRunSandboxID(owner)] = sb
	return sb
}

// TestReleaseSleepingWaitsForSlot: the cleanup of a sleeping sandbox takes a
// slot like a wake; with none free for ReleaseWait, or when ctx ends, the
// disks are discarded.
func TestReleaseSleepingWaitsForSlot(t *testing.T) {
	ctx := context.Background()
	drv := &cacheSandboxes{}
	p := cachePool(drv, worker.PoolConfig{MaxRunning: 1, ReleaseWait: 400 * time.Millisecond, SleepAfter: 50 * time.Millisecond})
	kept := keptCacheSandbox(drv, "old")
	// "busy" takes the only slot
	d, end := takeCaches(ctx, p, "busy", nil)
	require.NoError(t, <-d)
	defer end()

	// timeout: discard
	start := time.Now()
	require.NoError(t, p.Release(ctx, "old", true))
	require.GreaterOrEqual(t, time.Since(start), 400*time.Millisecond)
	_, _, released, destroyed := kept.state()
	require.Equal(t, []bool{false}, released)
	require.Equal(t, 1, destroyed)

	// cancel: discard
	kept2 := keptCacheSandbox(drv, "old2")
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	require.NoError(t, p.Release(cctx, "old2", true))
	_, _, released, _ = kept2.state()
	require.Equal(t, []bool{false}, released)

	// a free slot: cleaned up and returned, and the slot is given back
	end()
	kept3 := keptCacheSandbox(drv, "old3")
	require.NoError(t, p.Release(ctx, "old3", true))
	_, _, released, _ = kept3.state()
	require.Equal(t, []bool{true}, released)
	d2, end2 := takeCaches(ctx, p, "next", nil)
	require.NoError(t, <-d2, "the release gave its slot back")
	end2()
}

func TestReleaseSleepingFailedNeedsNoSlot(t *testing.T) {
	ctx := context.Background()
	drv := &cacheSandboxes{}
	p := cachePool(drv, worker.PoolConfig{MaxRunning: 1, ReleaseWait: time.Minute})
	kept := keptCacheSandbox(drv, "old")
	d, end := takeCaches(ctx, p, "busy", nil)
	require.NoError(t, <-d)
	defer end()
	require.NoError(t, p.Release(ctx, "old", false))
	_, _, released, _ := kept.state()
	require.Equal(t, []bool{false}, released)
}

func TestDestroyKeptOrphan(t *testing.T) {
	ctx := context.Background()
	drv := &cacheSandboxes{}
	p := cachePool(drv, worker.PoolConfig{})
	kept := keptCacheSandbox(drv, "orphan")
	require.NoError(t, p.DestroyKept(ctx, []string{core.WorkflowRunSandboxID("orphan"), "inst-gone"}))
	_, _, released, destroyed := kept.state()
	require.Empty(t, released, "Destroy discards the disks itself, nothing is returned")
	require.Equal(t, 1, destroyed)
}
