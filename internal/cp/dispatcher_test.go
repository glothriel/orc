package cp_test

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

func childReq(id, run, owner string) core.JobRequest {
	return core.JobRequest{ID: id, WorkflowRunID: run, SandboxRunID: owner, Kind: "shell",
		Workspace: core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "b-" + run}}}}
}

// TestSandboxAffinity: a child job goes to the edge of its owner's sandbox,
// whatever its own affinity says, and the release of the owner reaches it.
func TestSandboxAffinity(t *testing.T) {
	f := newFixture(t)
	a := f.edge(t, "a", "org/api")
	b := f.edge(t, "b", "org/api")
	// the owner's own job lands on a
	f.start(t, "w0", core.JobRequest{ID: "own/1", WorkflowRunID: "own", Kind: "shell", Params: json.RawMessage(`{"edge":"a"}`),
		Workspace: core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "b-own"}}}})
	require.Equal(t, "a", recvJob(t, a).Edge)
	// the child's own repo affinity says b; the sandbox wins
	require.NoError(t, f.aff.Put(f.ctx, "c1", "org/api", "b"))
	f.start(t, "w1", childReq("c1/1", "c1", "own"))
	job := recvJob(t, a)
	require.Equal(t, "a", job.Edge)
	require.Equal(t, "own", job.SandboxRunID)
	_ = b
}

// TestSandboxAffinityFirstJobs: with no record, concurrent first jobs of
// siblings end on one edge, and the owner's release reaches that edge.
func TestSandboxAffinityFirstJobs(t *testing.T) {
	f := newFixture(t)
	a := f.edge(t, "a", "org/api")
	b := f.edge(t, "b", "org/api")
	const n = 6
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			run := fmt.Sprintf("c%d", i)
			f.start(t, "w"+run, childReq(run+"/1", run, "own"))
		}()
	}
	wg.Wait()
	require.NoError(t, f.host.WaitIdle(f.ctx))
	edge, err := f.aff.Get(f.ctx, "own", "sandbox")
	require.NoError(t, err)
	for i := range n {
		job, err := f.jobs.Get(f.ctx, fmt.Sprintf("c%d/1", i))
		require.NoError(t, err)
		require.Equal(t, edge, job.Edge)
	}
	edges, err := f.aff.Edges(f.ctx, "own")
	require.NoError(t, err)
	require.Equal(t, []string{edge}, edges)
	_, _ = a, b
}

// TestSandboxAffinityOwnAndExplicit: an owner's job behaves as before and
// params.edge still wins over the sandbox.
func TestSandboxAffinityOwnAndExplicit(t *testing.T) {
	f := newFixture(t)
	a := f.edge(t, "a", "org/api")
	b := f.edge(t, "b", "org/api")
	require.NoError(t, f.aff.Put(f.ctx, "own", "sandbox", "a"))
	f.start(t, "w1", core.JobRequest{ID: "own/1", WorkflowRunID: "own", SandboxRunID: "own", Kind: "shell", Params: json.RawMessage(`{"edge":"b"}`)})
	require.Equal(t, "b", recvJob(t, b).Edge)
	f.start(t, "w2", core.JobRequest{ID: "c/1", WorkflowRunID: "c", SandboxRunID: "own", Kind: "shell", Params: json.RawMessage(`{"edge":"b"}`)})
	require.Equal(t, "b", recvJob(t, b).Edge)
	_ = a
}

func TestJobCarriesImage(t *testing.T) {
	f := newFixture(t)
	a := f.edge(t, "a", "org/api")
	req := childReq("r1/1", "r1", "")
	req.Image = "big"
	f.start(t, "w", req)
	require.Equal(t, "big", recvJob(t, a).Image)
}
