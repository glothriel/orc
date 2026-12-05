package edge_test

import (
	"context"
	"io"
	"sync"
	"testing"
	"time"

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
	granted   []core.SandboxAccess
	revoked   []string
	ran       []core.SandboxExec
}

func (c *countedSandbox) Grant(access core.SandboxAccess) (core.SandboxGrant, error) {
	c.granted = append(c.granted, access)
	return core.SandboxGrant{Token: "tok", Env: map[string]string{"GRANT": "1", "X": "grant"}}, nil
}

func (c *countedSandbox) Revoke(token string) { c.revoked = append(c.revoked, token) }

// Exec answers like a shell that echoes its last argument and exits 3.
func (c *countedSandbox) Exec(ctx context.Context, spec core.SandboxExec) (int, error) {
	c.ran = append(c.ran, spec)
	_, _ = io.WriteString(spec.Stdout, spec.Args[len(spec.Args)-1])
	_, _ = io.WriteString(spec.Stderr, "err")
	if spec.Args[0] == "sleep" {
		<-ctx.Done()
		return -1, ctx.Err()
	}
	return 3, nil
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

func TestWorkflowRunSandboxes(t *testing.T) {
	ctx := context.Background()
	drv := &countingSandboxes{}
	is := edge.NewWorkflowRunSandboxes(drv)

	// the workflow run's jobs share one sandbox, also when they start at once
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
	require.Equal(t, []string{edge.WorkflowRunSandboxID("demo/1"), edge.WorkflowRunSandboxID("demo/2")}, drv.created)
	require.Regexp(t, `^inst-[0-9a-f]{16}$`, drv.created[0])

	// release destroys it once; the workflow run gets no new one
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

// TestWorkflowRunExec: the edge's commands run in the workflow run's sandbox
// with a grant of their own, revoked by done.
func TestWorkflowRunExec(t *testing.T) {
	ctx := context.Background()
	drv := &countingSandboxes{}
	is := edge.NewWorkflowRunSandboxes(drv)
	access := core.SandboxAccess{Job: "demo/1/push/1", Push: []core.PushRef{{Repo: "acme/app", Branch: "bot/1"}}}
	ex, done, err := is.Exec(ctx, "demo/1", access)
	require.NoError(t, err)
	sb := drv.sbs[0]
	require.Equal(t, []core.SandboxAccess{access}, sb.granted)

	res, err := ex.Run(ctx, core.ExecSpec{Command: "git", Args: []string{"status"}, Dir: "/w/app", Env: []string{"X=mine"}})
	require.NoError(t, err)
	require.Equal(t, core.ExecResult{ExitCode: 3, Stdout: "status", Stderr: "err"}, res)
	require.Equal(t, []string{"git", "status"}, sb.ran[0].Args)
	require.Equal(t, "/w/app", sb.ran[0].Dir)
	require.Equal(t, map[string]string{"GRANT": "1", "X": "mine"}, sb.ran[0].Env, "the command's environment over the grant's")

	_, err = ex.Run(ctx, core.ExecSpec{Command: "make test", Shell: true})
	require.NoError(t, err)
	require.Equal(t, []string{"bash", "-lc", "make test"}, sb.ran[1].Args)

	res, err = ex.Run(ctx, core.ExecSpec{Command: "sleep", Timeout: 10 * time.Millisecond})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Equal(t, "sleep", res.Stdout, "the output so far")

	done()
	done()
	require.Equal(t, []string{"tok"}, sb.revoked)

	require.NoError(t, is.Release(ctx, "demo/1"))
	_, _, err = is.Exec(ctx, "demo/1", access)
	require.ErrorIs(t, err, core.ErrReleased)
}
