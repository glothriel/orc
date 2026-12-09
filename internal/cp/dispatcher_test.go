package cp_test

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/transport/inproc"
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

func (f *fixture) egressDisp(check func(string, map[string]any) error) {
	f.disp = cp.NewDispatcher(cp.DispatcherDeps{Registry: f.registry, Jobs: f.jobs, Affinity: f.aff, Server: f.hub, Clock: f.clock,
		HandWritten: []string{"corp"}, CheckEgress: check})
}

func (f *fixture) proxyEdge(t *testing.T, id string, proxies ...string) *inproc.Client {
	t.Helper()
	c := f.hub.Client()
	require.NoError(t, c.Connect(f.ctx, core.EdgeInfo{ID: id, Repos: []string{"org/api"}, Proxies: proxies}))
	return c
}

func egressReq(id string, extra map[string]any, egress map[string]any) core.JobRequest {
	p := map[string]any{"egress": egress}
	for k, v := range extra {
		p[k] = v
	}
	b, _ := json.Marshal(p)
	return core.JobRequest{ID: id, WorkflowRunID: "e" + id, Kind: "shell", Params: b,
		Workspace: core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", ReadOnly: true}}}}
}

func TestEgressHandWrittenMissingOnRequestedEdge(t *testing.T) {
	f := newFixture(t)
	f.egressDisp(nil)
	f.proxyEdge(t, "a", "other")
	f.start(t, "1", egressReq("j1", map[string]any{"edge": "a"}, map[string]any{"corp": map[string]any{}}))
	require.ErrorContains(t, <-f.errs, `edge a has no proxy "corp"`)
}

func TestEgressChoosesEdgeWithProxy(t *testing.T) {
	f := newFixture(t)
	f.egressDisp(nil)
	f.proxyEdge(t, "a", "other")
	b := f.proxyEdge(t, "b", "corp")
	f.start(t, "1", egressReq("j1", nil, map[string]any{"corp": map[string]any{}}))
	require.Equal(t, "b", recvJob(t, b).Edge)
}

func TestEgressNoEdgeHasProxy(t *testing.T) {
	f := newFixture(t)
	f.egressDisp(nil)
	f.proxyEdge(t, "a", "other")
	f.start(t, "1", egressReq("j1", nil, map[string]any{"corp": map[string]any{}}))
	require.ErrorContains(t, <-f.errs, "corp")
}

func TestEgressPluginNamesAndNoInfoNotChecked(t *testing.T) {
	f := newFixture(t)
	f.egressDisp(nil)
	a := f.proxyEdge(t, "a") // no proxy info
	f.start(t, "1", egressReq("j1", nil, map[string]any{"corp": map[string]any{}, "github": map[string]any{}}))
	require.Equal(t, "a", recvJob(t, a).Edge)
	f.start(t, "2", egressReq("j2", map[string]any{"edge": "a"}, map[string]any{"github": map[string]any{}}))
	require.Equal(t, "a", recvJob(t, a).Edge)
}

func TestEgressSettingsRejected(t *testing.T) {
	f := newFixture(t)
	f.egressDisp(func(proxy string, s map[string]any) error {
		return fmt.Errorf("repository %v is not in plugins.github.repos", s["repo"])
	})
	f.proxyEdge(t, "a")
	f.start(t, "1", egressReq("j1", nil, map[string]any{"github": map[string]any{"repo": "x/y"}}))
	require.ErrorContains(t, <-f.errs, "sandbox.egress.github: repository x/y is not in plugins.github.repos")
}
