package cp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/transport/inproc"
)

func childReq(id, run, owner string) core.JobRequest {
	return core.JobRequest{ID: id, WorkflowRunID: run, SandboxRunID: owner, Kind: "shell",
		Workspace: core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "b-" + run}}}}
}

// TestSandboxAffinity: a child job goes to the worker of its owner's sandbox,
// whatever its own affinity says, and the release of the owner reaches it.
func TestSandboxAffinity(t *testing.T) {
	f := newFixture(t)
	a := f.worker(t, "a", "org/api")
	b := f.worker(t, "b", "org/api")
	// the owner's own job lands on a
	f.start(t, "w0", core.JobRequest{ID: "own/1", WorkflowRunID: "own", Kind: "shell", Params: json.RawMessage(`{"worker":"a"}`),
		Workspace: core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "b-own"}}}})
	require.Equal(t, "a", recvJob(t, a).Worker)
	// the child's own repo affinity says b; the sandbox wins
	require.NoError(t, f.aff.Put(f.ctx, "c1", "org/api", "b"))
	f.start(t, "w1", childReq("c1/1", "c1", "own"))
	job := recvJob(t, a)
	require.Equal(t, "a", job.Worker)
	require.Equal(t, "own", job.SandboxRunID)
	_ = b
}

// TestSandboxAffinityFirstJobs: with no record, concurrent first jobs of
// siblings end on one worker, and the owner's release reaches that worker.
func TestSandboxAffinityFirstJobs(t *testing.T) {
	f := newFixture(t)
	a := f.worker(t, "a", "org/api")
	b := f.worker(t, "b", "org/api")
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
	worker, err := f.aff.Get(f.ctx, "own", "sandbox")
	require.NoError(t, err)
	for i := range n {
		job, err := f.jobs.Get(f.ctx, fmt.Sprintf("c%d/1", i))
		require.NoError(t, err)
		require.Equal(t, worker, job.Worker)
	}
	workers, err := f.aff.Workers(f.ctx, "own")
	require.NoError(t, err)
	require.Equal(t, []string{worker}, workers)
	_, _ = a, b
}

// TestSandboxAffinityOwnAndExplicit: an owner's job behaves as before and
// params.worker still wins over the sandbox.
func TestSandboxAffinityOwnAndExplicit(t *testing.T) {
	f := newFixture(t)
	a := f.worker(t, "a", "org/api")
	b := f.worker(t, "b", "org/api")
	require.NoError(t, f.aff.Put(f.ctx, "own", "sandbox", "a"))
	f.start(t, "w1", core.JobRequest{ID: "own/1", WorkflowRunID: "own", SandboxRunID: "own", Kind: "shell", Params: json.RawMessage(`{"worker":"b"}`)})
	require.Equal(t, "b", recvJob(t, b).Worker)
	f.start(t, "w2", core.JobRequest{ID: "c/1", WorkflowRunID: "c", SandboxRunID: "own", Kind: "shell", Params: json.RawMessage(`{"worker":"b"}`)})
	require.Equal(t, "b", recvJob(t, b).Worker)
	_ = a
}

func TestJobCarriesImage(t *testing.T) {
	f := newFixture(t)
	a := f.worker(t, "a", "org/api")
	req := childReq("r1/1", "r1", "")
	req.Image = "big"
	f.start(t, "w", req)
	require.Equal(t, "big", recvJob(t, a).Image)
}

func TestJobCarriesCaches(t *testing.T) {
	f := newFixture(t)
	a := f.worker(t, "a", "org/api")
	req := childReq("r1/1", "r1", "")
	req.Caches = map[string]string{"cargo": "~/.cargo/registry"}
	f.start(t, "w", req)
	require.Equal(t, req.Caches, recvJob(t, a).Caches)
}

type fakeCatalog struct{}

func (fakeCatalog) Select(req []string) ([]string, []core.Skill) {
	names := append([]string{"cp"}, req...)
	return names, []core.Skill{{Name: "cp", Files: map[string]string{"SKILL.md": "x"}}}
}

func TestJobCarriesSkills(t *testing.T) {
	f := newFixture(t)
	f.disp = cp.NewDispatcher(cp.DispatcherDeps{Registry: f.registry, Jobs: f.jobs, Affinity: f.aff, Server: f.hub, Clock: f.clock, Skills: fakeCatalog{}})
	a := f.worker(t, "a", "org/api")
	req := childReq("r1/1", "r1", "")
	req.Kind = "agent"
	req.Skills = []string{"w"}
	f.start(t, "w", req)
	job := recvJob(t, a)
	require.Equal(t, []string{"cp", "w"}, job.SkillNames)
	require.Equal(t, []core.Skill{{Name: "cp", Files: map[string]string{"SKILL.md": "x"}}}, job.Skills)
	// a shell job carries none
	f.start(t, "w2", childReq("r2/1", "r2", ""))
	job = recvJob(t, a)
	require.Empty(t, job.SkillNames)
	require.Empty(t, job.Skills)
}

func (f *fixture) accessDisp(check func(string, map[string]any) error) {
	f.disp = cp.NewDispatcher(cp.DispatcherDeps{Registry: f.registry, Jobs: f.jobs, Affinity: f.aff, Server: f.hub, Clock: f.clock,
		HandWritten: []string{"corp"}, CheckAccess: check})
}

func (f *fixture) proxyWorker(t *testing.T, id string, proxies ...string) *inproc.Client {
	t.Helper()
	c := f.hub.Client()
	require.NoError(t, c.Connect(f.ctx, core.WorkerInfo{ID: id, Repos: []string{"org/api"}, Proxies: proxies}))
	return c
}

func accessReq(id string, extra map[string]any, access map[string]any) core.JobRequest {
	p := map[string]any{"access": access}
	for k, v := range extra {
		p[k] = v
	}
	b, _ := json.Marshal(p)
	return core.JobRequest{ID: id, WorkflowRunID: "e" + id, Kind: "shell", Params: b,
		Workspace: core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", ReadOnly: true}}}}
}

func TestEgressHandWrittenMissingOnRequestedWorker(t *testing.T) {
	f := newFixture(t)
	f.accessDisp(nil)
	f.proxyWorker(t, "a", "other")
	f.start(t, "1", accessReq("j1", map[string]any{"worker": "a"}, map[string]any{"corp": map[string]any{}}))
	require.ErrorContains(t, <-f.errs, `worker a has no proxy "corp"`)
}

func TestEgressChoosesWorkerWithProxy(t *testing.T) {
	f := newFixture(t)
	f.accessDisp(nil)
	f.proxyWorker(t, "a", "other")
	b := f.proxyWorker(t, "b", "corp")
	f.start(t, "1", accessReq("j1", nil, map[string]any{"corp": map[string]any{}}))
	require.Equal(t, "b", recvJob(t, b).Worker)
}

func TestEgressNoWorkerHasProxy(t *testing.T) {
	f := newFixture(t)
	f.accessDisp(nil)
	f.proxyWorker(t, "a", "other")
	f.start(t, "1", accessReq("j1", nil, map[string]any{"corp": map[string]any{}}))
	require.ErrorContains(t, <-f.errs, "corp")
}

func TestAccessPluginNamesAndNoInfoNotChecked(t *testing.T) {
	f := newFixture(t)
	f.accessDisp(nil)
	a := f.proxyWorker(t, "a") // no proxy info
	f.start(t, "1", accessReq("j1", nil, map[string]any{"corp": map[string]any{}, "github": map[string]any{}}))
	require.Equal(t, "a", recvJob(t, a).Worker)
	f.start(t, "2", accessReq("j2", map[string]any{"worker": "a"}, map[string]any{"github": map[string]any{}}))
	require.Equal(t, "a", recvJob(t, a).Worker)
}

func TestEgressSettingsRejected(t *testing.T) {
	f := newFixture(t)
	f.accessDisp(func(proxy string, s map[string]any) error {
		return fmt.Errorf("repository %v is not in plugins.github.repos", s["repo"])
	})
	f.proxyWorker(t, "a")
	f.start(t, "1", accessReq("j1", nil, map[string]any{"github": map[string]any{"repo": "x/y"}}))
	require.ErrorContains(t, <-f.errs, "sandbox.access.github: repository x/y is not in plugins.github.repos")
}

// inlineDurable runs steps inline; Recv has no message until the result is
// sent on its topic (Send by the registry's Results).
type inlineDurable struct {
	steps []string
	inbox map[string]core.JobResult
}

func (d *inlineDurable) Step(ctx context.Context, name string, fn core.StepFunc, out any) error {
	d.steps = append(d.steps, name)
	v, err := fn(ctx)
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	b, _ := json.Marshal(v)
	return json.Unmarshal(b, out)
}

func (d *inlineDurable) Recv(_ context.Context, topic string, _ time.Duration, out any) (bool, error) {
	res, ok := d.inbox[topic]
	if !ok {
		return false, nil
	}
	if r, isRes := out.(*core.JobResult); isRes {
		*r = res
	}
	return ok, nil
}

func (d *inlineDurable) Send(context.Context, string, string, any) error { return nil }
func (d *inlineDurable) StartChild(context.Context, core.RunInput) error { return nil }

type inboxSender struct{ d *inlineDurable }

func (s inboxSender) Send(_ context.Context, _, topic string, msg any) error {
	res, _ := msg.(core.JobResult)
	s.d.inbox[topic] = res
	return nil
}

// TestRunRedeliversStoredResult: the job is finished in the store but its
// message is gone: Run returns the stored result at once, the job is not
// sent again and the recorded steps are the same.
func TestRunRedeliversStoredResult(t *testing.T) {
	f := newFixture(t)
	a := f.worker(t, "a", "org/api")
	req := childReq("r1/1", "r1", "")
	require.NoError(t, f.jobs.Put(f.ctx, core.Job{ID: req.ID, WorkflowRunID: "r1", Kind: "shell", Worker: "a"}))
	stored := core.JobResult{Status: core.JobOK, Worker: "a"}
	_, err := f.jobs.SetResult(f.ctx, req.ID, stored)
	require.NoError(t, err)

	d := &inlineDurable{inbox: map[string]core.JobResult{}}
	reg := cp.NewRegistry(cp.RegistryDeps{Jobs: f.jobs, Events: f.events, Results: inboxSender{d}, Server: f.hub, Clock: f.clock})
	disp := cp.NewDispatcher(cp.DispatcherDeps{Registry: reg, Jobs: f.jobs, Affinity: f.aff, Server: f.hub, Clock: f.clock})
	res, err := disp.Run(f.ctx, d, req)
	require.NoError(t, err)
	require.Equal(t, stored, res)
	require.Equal(t, []string{"dispatch:r1/1"}, d.steps)

	// nothing was sent to the worker
	ctx, cancel := context.WithTimeout(f.ctx, 50*time.Millisecond)
	defer cancel()
	_, err = a.Recv(ctx)
	require.Error(t, err)
}
