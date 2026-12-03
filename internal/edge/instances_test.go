package edge_test

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/edge"
)

// countingSandboxes makes sandboxes and records their life.
type countingSandboxes struct {
	mu      sync.Mutex
	created []string
	sbs     []*countedSandbox
}

type countedSandbox struct {
	core.ServiceSandbox
	destroyed int
}

func (c *countedSandbox) Destroy(context.Context) error {
	c.destroyed++
	return nil
}

func (c *countingSandboxes) Create(_ context.Context, spec core.SandboxSpec) (core.ServiceSandbox, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.created = append(c.created, spec.ID)
	sb := &countedSandbox{}
	c.sbs = append(c.sbs, sb)
	return sb, nil
}

func TestInstanceSandboxes(t *testing.T) {
	ctx := context.Background()
	drv := &countingSandboxes{}
	is := edge.NewInstanceSandboxes(drv)

	// the instance's jobs share one sandbox, also when they start at once
	var wg sync.WaitGroup
	got := make([]core.ServiceSandbox, 8)
	for i := range got {
		wg.Go(func() {
			sb, err := is.Sandbox(ctx, "demo/1")
			require.NoError(t, err)
			got[i] = sb
		})
	}
	wg.Wait()
	for _, sb := range got {
		require.Same(t, got[0], sb)
	}
	other, err := is.Sandbox(ctx, "demo/2")
	require.NoError(t, err)
	require.NotSame(t, got[0], other)
	require.Equal(t, []string{edge.InstanceSandboxID("demo/1"), edge.InstanceSandboxID("demo/2")}, drv.created)
	require.Regexp(t, `^inst-[0-9a-f]{16}$`, drv.created[0])

	// release destroys it once; the instance gets no new one
	require.NoError(t, is.Release(ctx, "demo/1"))
	require.NoError(t, is.Release(ctx, "demo/1"))
	require.Equal(t, 1, drv.sbs[0].destroyed)
	require.Zero(t, drv.sbs[1].destroyed)
	_, err = is.Sandbox(ctx, "demo/1")
	require.ErrorIs(t, err, core.ErrReleased)

	// a release before any job
	require.NoError(t, is.Release(ctx, "demo/3"))
	_, err = is.Sandbox(ctx, "demo/3")
	require.ErrorIs(t, err, core.ErrReleased)
	require.Len(t, drv.created, 2)
}
