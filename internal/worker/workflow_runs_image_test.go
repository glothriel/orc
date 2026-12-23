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

// imageSandbox is a sandbox that sleeps and switches its image.
type imageSandbox struct {
	core.GatewaySandbox
	mu       sync.Mutex
	image    string
	asleep   bool
	switches []string
	wakes    int
}

func (s *imageSandbox) Image() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.image
}

func (s *imageSandbox) SwitchImage(_ context.Context, image string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.image, s.asleep = image, true
	s.switches = append(s.switches, image)
	return nil
}

func (s *imageSandbox) Sleep(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asleep = true
	return nil
}

func (s *imageSandbox) Wake(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asleep = false
	s.wakes++
	return nil
}

func (s *imageSandbox) Destroy(context.Context) error { return nil }

func (s *imageSandbox) switched() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.switches...)
}

type imageSandboxes struct {
	mu      sync.Mutex
	sb      *imageSandbox
	kept    *imageSandbox
	created []string // images of the creations
}

func (d *imageSandboxes) Create(_ context.Context, spec core.SandboxSpec) (core.GatewaySandbox, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.created = append(d.created, spec.Image)
	d.sb = &imageSandbox{image: spec.Image}
	return d.sb, nil
}

func (d *imageSandboxes) Attach(context.Context, core.SandboxSpec) (core.GatewaySandbox, error) {
	if d.kept == nil {
		return nil, core.ErrSandboxGone
	}
	return d.kept, nil
}

func imagePool(drv *imageSandboxes) *worker.WorkflowRunSandboxes {
	return worker.NewWorkflowRunSandboxes(drv, worker.PoolConfig{Images: []string{"default", "big"}, WorkerID: "e1"})
}

func takeAsync(ctx context.Context, p *worker.WorkflowRunSandboxes, image string) (done chan error, end func(), jctx context.Context) {
	jctx, end = p.BeginJob(ctx, "a", image, nil)
	done = make(chan error, 1)
	go func() {
		_, err := p.Sandbox(jctx, "a")
		done <- err
	}()
	return done, end, jctx
}

func imgPending(t *testing.T, done chan error) {
	t.Helper()
	select {
	case err := <-done:
		t.Fatalf("returned early: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestImageSwitchWaitsForLeases(t *testing.T) {
	ctx := context.Background()
	drv := &imageSandboxes{}
	p := imagePool(drv)

	d1, end1, j1 := takeAsync(ctx, p, "default")
	require.NoError(t, <-d1)
	require.Equal(t, []string{"default"}, drv.created)

	// the switch waits for the lease; a new job of the old image queues behind it
	d2, end2, _ := takeAsync(ctx, p, "big")
	imgPending(t, d2)
	d3, end3, _ := takeAsync(ctx, p, "default")
	imgPending(t, d3)
	require.Empty(t, drv.sb.switched())

	// the running job's own later call never queues
	_, err := p.Sandbox(j1, "a")
	require.NoError(t, err)

	end1()
	require.NoError(t, <-d2)
	require.Equal(t, []string{"big"}, drv.sb.switched())
	require.Equal(t, 1, drv.sb.wakes)
	require.False(t, drv.sb.asleep)
	imgPending(t, d3) // behind the lease of the switched job

	end2()
	require.NoError(t, <-d3)
	require.Equal(t, []string{"big", "default"}, drv.sb.switched())
	end3()
}

func TestImageKeepAndSame(t *testing.T) {
	ctx := context.Background()
	drv := &imageSandboxes{}
	p := imagePool(drv)
	d1, end1, _ := takeAsync(ctx, p, "big")
	require.NoError(t, <-d1)
	require.Equal(t, []string{"big"}, drv.created)
	// the same image and "" never switch, also while a lease is held
	d2, end2, _ := takeAsync(ctx, p, "big")
	require.NoError(t, <-d2)
	d3, end3, _ := takeAsync(ctx, p, "")
	require.NoError(t, <-d3)
	require.Empty(t, drv.sb.switched())
	end1()
	end2()
	end3()
}

func TestImageUnknown(t *testing.T) {
	drv := &imageSandboxes{}
	p := imagePool(drv)
	jctx, end := p.BeginJob(context.Background(), "a", "nope", nil)
	defer end()
	_, err := p.Sandbox(jctx, "a")
	require.EqualError(t, err, `sandbox of workflow run a: image "nope" is not available on worker e1`)
	require.Empty(t, drv.created)
}

func TestImageSharedMismatch(t *testing.T) {
	ctx := context.Background()
	drv := &imageSandboxes{}
	p := imagePool(drv)
	d1, end1, _ := takeAsync(ctx, p, "default")
	require.NoError(t, <-d1)
	end1()

	sctx, end := p.BeginJob(core.WithSharedSandboxImage(ctx), "a", "big", nil)
	defer end()
	_, err := p.Sandbox(sctx, "a")
	require.ErrorContains(t, err, `"default"`)
	require.ErrorContains(t, err, `"big"`)
	require.Empty(t, drv.sb.switched())

	// the same image is fine
	sctx2, end2 := p.BeginJob(core.WithSharedSandboxImage(ctx), "a", "default", nil)
	defer end2()
	_, err = p.Sandbox(sctx2, "a")
	require.NoError(t, err)
}

func TestImageSleepingSwitchesOnWake(t *testing.T) {
	ctx := context.Background()
	kept := &imageSandbox{image: "default", asleep: true}
	drv := &imageSandboxes{kept: kept}
	p := imagePool(drv)
	d, end, _ := takeAsync(ctx, p, "big")
	require.NoError(t, <-d)
	defer end()
	require.Equal(t, []string{"big"}, kept.switched())
	require.Equal(t, 1, kept.wakes)
	require.False(t, kept.asleep)
}

func TestImageIgnoredWithoutImages(t *testing.T) {
	ctx := context.Background()
	drv := &imageSandboxes{}
	p := worker.NewWorkflowRunSandboxes(drv, worker.PoolConfig{})
	jctx, end := p.BeginJob(ctx, "a", "anything", nil)
	defer end()
	_, err := p.Sandbox(jctx, "a")
	require.NoError(t, err)
	require.Equal(t, []string{""}, drv.created)
}
