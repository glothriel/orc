//go:build integration

package handlers_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"orc/internal/core"
	"orc/internal/core/mocks"
	"orc/internal/cp"
	"orc/internal/dsl"
	"orc/internal/sandbox/host"
	storemem "orc/internal/store/memory"
	sysmem "orc/internal/sys/memory"
	"orc/internal/worker"
	"orc/internal/worker/handlers"
	"orc/internal/worker/workspace"
)

func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)
	return strings.TrimSpace(string(out))
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for p, c := range files {
		full := filepath.Join(dir, p)
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(c), 0o644))
	}
}

// remote creates <remotes>/<repo>.git with files on main.
func remote(t *testing.T, remotes, repo string, files map[string]string) string {
	t.Helper()
	return remoteOn(t, remotes, repo, "main", files)
}

// remoteOn creates <remotes>/<repo>.git with files on its default branch.
func remoteOn(t *testing.T, remotes, repo, branch string, files map[string]string) string {
	t.Helper()
	work := t.TempDir()
	gitRun(t, work, "init", "-q", "-b", branch)
	writeFiles(t, work, files)
	gitRun(t, work, "add", "-A")
	gitRun(t, work, "commit", "-q", "-m", "init")
	bare := filepath.Join(remotes, repo+".git")
	require.NoError(t, os.MkdirAll(filepath.Dir(bare), 0o755))
	gitRun(t, remotes, "clone", "-q", "--bare", work, bare)
	return bare
}

// commitTo commits files on a branch of a bare repository.
func commitTo(t *testing.T, bare, branch string, files map[string]string) {
	t.Helper()
	work := filepath.Join(t.TempDir(), "w")
	gitRun(t, filepath.Dir(work), "clone", "-q", bare, work)
	gitRun(t, work, "checkout", "-q", "-B", branch, "origin/"+branch)
	writeFiles(t, work, files)
	gitRun(t, work, "add", "-A")
	gitRun(t, work, "commit", "-q", "-m", "change on "+branch)
	gitRun(t, work, "push", "-q", "origin", branch)
}

// manifest has no base: the base is the default branch (main).
const manifest = "validate: [test -f ok.txt, echo validated]\nsetup: [touch .orc/setup-ran]\n"

type fixture struct {
	ctx     context.Context //nolint:containedctx // test lifetime
	remotes string
	root    string
	ws      *workspace.Git
	sbs     *worker.WorkflowRunSandboxes
	sink    *mocks.MockProgressSink
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	return newFixtureAs(t, workspace.Identity{Name: "orc", Email: "orc@localhost"})
}

func newFixtureAs(t *testing.T, id workspace.Identity) *fixture {
	t.Helper()
	remotes := t.TempDir()
	remote(t, remotes, "org/api", map[string]string{".orc/repo.yaml": manifest, "a.txt": "base\n"})
	remoteOn(t, remotes, "org/web", "master", map[string]string{"web.txt": "web\n"}) // no manifest
	ctrl := gomock.NewController(t)
	sink := mocks.NewMockProgressSink(ctrl)
	sink.EXPECT().Emit(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
	// the workflow runs' sandboxes on the host driver: their files are on the
	// host, where the test looks at them
	root := filepath.Join(t.TempDir(), "root")
	sbs := worker.NewWorkflowRunSandboxes(worker.GatewayDriver{Driver: host.Driver{Root: root}}, worker.PoolConfig{})
	return &fixture{ctx: context.Background(), remotes: remotes, root: root, sbs: sbs, sink: sink,
		ws: workspace.New(sbs, "file://"+remotes+"/{repo}.git", "git", id, dsl.ParseManifest)}
}

// release ends a workflow run as workspace.release does.
func (f *fixture) release(t *testing.T, workflowRunID string) {
	t.Helper()
	_, err := handlers.NewRelease(f.ws, f.sbs).Handle(f.ctx, core.Job{ID: workflowRunID + "/release", WorkflowRunID: workflowRunID}, core.WorkspaceDir{}, f.sink)
	require.NoError(t, err)
}

func (f *fixture) acquire(t *testing.T, ref core.WorkspaceRef) (core.WorkspaceDir, func()) {
	t.Helper()
	ws, release, err := f.ws.Acquire(f.ctx, "inst/1", "inst/1", ref, nil)
	require.NoError(t, err)
	return ws, release
}

func jobWith(params string) core.Job {
	return core.Job{ID: "inst/1/n/1", WorkflowRunID: "inst/1", Params: json.RawMessage(params)}
}

func TestWorkspaceCheckPushRelease(t *testing.T) {
	f := newFixture(t)
	ref := core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "bot/x", From: "feature/none"}}}
	ws, release := f.acquire(t, ref)
	require.Equal(t, "main", ws.Repos[0].Manifest.Base, "a manifest without base: the default branch")
	require.Equal(t, "org/api", ws.Repos[0].Manifest.Repo)
	require.FileExists(t, filepath.Join(ws.Path, ".orc", "setup-ran"))
	require.Equal(t, "bot/x", gitRun(t, ws.Path, "rev-parse", "--abbrev-ref", "HEAD"))

	check := handlers.NewShell(f.sbs, handlers.Base{GitProxy: "git"})
	res, err := check.Handle(f.ctx, jobWith(`{"run":"validate"}`), ws, f.sink)
	require.NoError(t, err)
	require.Equal(t, core.JobFailed, res.Status)
	require.Equal(t, "fail", res.Port)
	require.Equal(t, 1, res.Output["exit_code"])

	res, err = check.Handle(f.ctx, jobWith(`{"cmd":"echo ok > ok.txt"}`), ws, f.sink)
	require.NoError(t, err)
	require.Equal(t, "pass", res.Port)
	res, err = check.Handle(f.ctx, jobWith(`{"run":"validate"}`), ws, f.sink)
	require.NoError(t, err)
	require.Equal(t, "pass", res.Port)
	require.Contains(t, res.Output["output"], "validated")

	res, err = handlers.NewPush(f.sbs, handlers.Base{GitProxy: "git"}).Handle(f.ctx, jobWith(`{"message":"n#1"}`), ws, f.sink)
	require.NoError(t, err)
	bare := filepath.Join(f.remotes, "org/api.git")
	require.Equal(t, res.Output["sha"], gitRun(t, bare, "rev-parse", "bot/x"))
	require.Equal(t, "n#1", gitRun(t, bare, "log", "-1", "--format=%s", "bot/x"))
	require.NotContains(t, gitRun(t, bare, "ls-tree", "-r", "--name-only", "bot/x"), "setup-ran", ".orc state is excluded")
	// clean tree: push only
	res2, err := handlers.NewPush(f.sbs, handlers.Base{GitProxy: "git"}).Handle(f.ctx, jobWith(`{}`), ws, f.sink)
	require.NoError(t, err)
	require.Equal(t, res.Output["sha"], res2.Output["sha"])
	release()

	// a second acquire reuses the worktree without reset (the lock was released)
	ws2, release2 := f.acquire(t, ref)
	require.FileExists(t, filepath.Join(ws2.Path, "ok.txt"))
	release2()

	_, err = handlers.NewRelease(f.ws, f.sbs).Handle(f.ctx, jobWith(`{}`), core.WorkspaceDir{}, f.sink)
	require.NoError(t, err)
	require.NoDirExists(t, ws.Path)
	require.NoDirExists(t, filepath.Join(f.root, core.WorkflowRunSandboxID("inst/1")), "the workflow run's sandbox goes with its workspace")
}

func TestSyncBase(t *testing.T) {
	f := newFixture(t)
	bare := filepath.Join(f.remotes, "org/api.git")
	commitTo(t, bare, "main", map[string]string{"b.txt": "from main\n"})
	ref := core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "bot/y"}}}
	sync := handlers.NewSyncBase(f.sbs, handlers.Base{GitProxy: "git"})

	ws, release := f.acquire(t, ref)
	res, err := sync.Handle(f.ctx, jobWith(`{}`), ws, f.sink)
	require.NoError(t, err)
	require.Equal(t, "up-to-date", res.Port)
	writeFiles(t, ws.Path, map[string]string{"a.txt": "branch change\n"})
	_, err = handlers.NewPush(f.sbs, handlers.Base{GitProxy: "git"}).Handle(f.ctx, jobWith(`{"message":"branch"}`), ws, f.sink)
	require.NoError(t, err)
	release()

	// clean merge
	commitTo(t, bare, "main", map[string]string{"c.txt": "more\n"})
	ws, release = f.acquire(t, ref)
	res, err = sync.Handle(f.ctx, jobWith(`{}`), ws, f.sink)
	require.NoError(t, err)
	require.Equal(t, "merged", res.Port)
	require.FileExists(t, filepath.Join(ws.Path, "c.txt"))
	release()

	// conflict stays in the tree with .orc/conflicts.md
	commitTo(t, bare, "main", map[string]string{"a.txt": "main change\n"})
	ws, release = f.acquire(t, ref)
	defer release()
	res, err = sync.Handle(f.ctx, jobWith(`{}`), ws, f.sink)
	require.NoError(t, err)
	require.Equal(t, "conflict", res.Port)
	require.Equal(t, []any{"a.txt"}, res.Output["conflicts"])
	md, err := os.ReadFile(filepath.Join(ws.Path, handlers.ConflictsFile))
	require.NoError(t, err)
	require.Contains(t, string(md), "- a.txt")
	require.Contains(t, gitRun(t, ws.Path, "status", "--porcelain"), "UU a.txt")

	// resolving and pushing commits the merge
	writeFiles(t, ws.Path, map[string]string{"a.txt": "resolved\n"})
	_, err = handlers.NewPush(f.sbs, handlers.Base{GitProxy: "git"}).Handle(f.ctx, jobWith(`{"message":"resolve"}`), ws, f.sink)
	require.NoError(t, err)
	require.Equal(t, "resolved", gitRun(t, bare, "show", "bot/y:a.txt"))
}

// TestRebase: the branch's own commits become one commit with the
// message on top of onto; a conflict stops the rebase (the agent handler
// and git.push leave it alone) and the next run continues it; a push of
// the rewritten branch needs force, with lease.
func TestRebase(t *testing.T) {
	f := newFixture(t)
	bare := filepath.Join(f.remotes, "org/api.git")
	gitRun(t, bare, "branch", "feature/x", "main")
	ref := core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "bot/r", From: "feature/x"}}}
	rebase := handlers.NewRebase(f.sbs, handlers.Base{GitProxy: "git"})
	push := handlers.NewPush(f.sbs, handlers.Base{GitProxy: "git"})
	// a message starting with "#" is not a comment ("#53 T2: ...")
	job := jobWith(`{"onto":"feature/x","message":"#53 R1: the task"}`)
	own := func(dir string) string { return gitRun(t, dir, "rev-list", "--count", "origin/feature/x..HEAD") }

	ws, release := f.acquire(t, ref)
	writeFiles(t, ws.Path, map[string]string{"a.txt": "branch\n"})
	_, err := push.Handle(f.ctx, jobWith(`{"message":"one"}`), ws, f.sink)
	require.NoError(t, err)
	writeFiles(t, ws.Path, map[string]string{"b.txt": "two\n", "ok.txt": "uncommitted\n"})
	_, err = push.Handle(f.ctx, jobWith(`{"message":"two"}`), ws, f.sink)
	require.NoError(t, err)
	writeFiles(t, ws.Path, map[string]string{"c.txt": "uncommitted\n"})

	// squash: two commits and an uncommitted change become one commit
	res, err := rebase.Handle(f.ctx, job, ws, f.sink)
	require.NoError(t, err)
	require.Equal(t, "rebased", res.Port)
	require.Equal(t, "1", own(ws.Path))
	require.Equal(t, "#53 R1: the task", gitRun(t, ws.Path, "log", "-1", "--format=%B"))
	require.FileExists(t, filepath.Join(ws.Path, "c.txt"))
	res, err = rebase.Handle(f.ctx, job, ws, f.sink)
	require.NoError(t, err)
	require.Equal(t, "up-to-date", res.Port)
	_, err = push.Handle(f.ctx, jobWith(`{"message":"x"}`), ws, f.sink)
	require.Error(t, err, "the rewritten branch needs force")
	res, err = push.Handle(f.ctx, jobWith(`{"force":true}`), ws, f.sink)
	require.NoError(t, err)
	require.Equal(t, res.Output["sha"], gitRun(t, bare, "rev-parse", "bot/r"))
	release()

	// onto moved, no conflict: rebased on top of it
	commitTo(t, bare, "feature/x", map[string]string{"x.txt": "feature\n"})
	ws, release = f.acquire(t, ref)
	res, err = rebase.Handle(f.ctx, job, ws, f.sink)
	require.NoError(t, err)
	require.Equal(t, "rebased", res.Port)
	require.Equal(t, gitRun(t, ws.Path, "rev-parse", "origin/feature/x"), gitRun(t, ws.Path, "rev-parse", "HEAD^"))
	require.FileExists(t, filepath.Join(ws.Path, "x.txt"))
	_, err = push.Handle(f.ctx, jobWith(`{"force":true}`), ws, f.sink)
	require.NoError(t, err)
	release()

	// conflict: left in progress, then resolved and continued
	commitTo(t, bare, "feature/x", map[string]string{"a.txt": "feature change\n"})
	ws, release = f.acquire(t, ref)
	defer release()
	res, err = rebase.Handle(f.ctx, job, ws, f.sink)
	require.NoError(t, err)
	require.Equal(t, "conflict", res.Port)
	require.Equal(t, []any{"a.txt"}, res.Output["conflicts"])
	md, err := os.ReadFile(filepath.Join(ws.Path, handlers.ConflictsFile))
	require.NoError(t, err)
	require.Contains(t, string(md), "- a.txt")
	_, err = push.Handle(f.ctx, jobWith(`{"force":true}`), ws, f.sink)
	require.ErrorContains(t, err, "rebase is in progress")
	writeFiles(t, ws.Path, map[string]string{"a.txt": "resolved\n"})
	res, err = rebase.Handle(f.ctx, job, ws, f.sink)
	require.NoError(t, err)
	require.Equal(t, "rebased", res.Port)
	require.Equal(t, "1", own(ws.Path))
	require.Equal(t, "#53 R1: the task", gitRun(t, ws.Path, "log", "-1", "--format=%B"))
	require.Equal(t, "resolved", gitRun(t, ws.Path, "show", "HEAD:a.txt"))

	// force with lease: the remote branch moved since the fetch
	commitTo(t, bare, "bot/r", map[string]string{"z.txt": "someone else\n"})
	_, err = push.Handle(f.ctx, jobWith(`{"force":true}`), ws, f.sink)
	require.ErrorContains(t, err, "stale info")

	_, err = rebase.Handle(f.ctx, jobWith(`{"onto":"feature/x"}`), ws, f.sink)
	require.ErrorContains(t, err, "onto and message are required")
	_, err = rebase.Handle(f.ctx, jobWith(`{"onto":"nope","message":"m"}`), ws, f.sink)
	require.Error(t, err)
}

// TestRebaseNoOwnWork: a branch without own commits follows onto.
func TestRebaseNoOwnWork(t *testing.T) {
	f := newFixture(t)
	bare := filepath.Join(f.remotes, "org/api.git")
	gitRun(t, bare, "branch", "feature/x", "main")
	ref := core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "bot/e", From: "feature/x"}}}
	_, release := f.acquire(t, ref)
	release()
	commitTo(t, bare, "feature/x", map[string]string{"x.txt": "feature\n"})
	ws, release := f.acquire(t, ref)
	defer release()
	res, err := handlers.NewRebase(f.sbs, handlers.Base{GitProxy: "git"}).Handle(f.ctx, jobWith(`{"onto":"feature/x","message":"m"}`), ws, f.sink)
	require.NoError(t, err)
	require.Equal(t, "up-to-date", res.Port)
	require.Equal(t, gitRun(t, ws.Path, "rev-parse", "origin/feature/x"), res.Output["sha"])
	require.FileExists(t, filepath.Join(ws.Path, "x.txt"))
}

func TestShellTimeout(t *testing.T) {
	f := newFixture(t)
	ws, release := f.acquire(t, core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "bot/t"}}})
	defer release()
	res, err := handlers.NewShell(f.sbs, handlers.Base{GitProxy: "git"}).Handle(f.ctx, jobWith(`{"cmd":"sleep 10","timeout_s":0.2}`), ws, f.sink)
	require.NoError(t, err)
	require.Equal(t, core.JobFailed, res.Status)
	require.Equal(t, "fail", res.Port)
	require.Equal(t, -1, res.Output["exit_code"])
	require.Contains(t, res.Output["output"], "timeout after 0.2s")
}

func TestCheckEnv(t *testing.T) {
	f := newFixture(t)
	ws, release := f.acquire(t, core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "bot/e"}}})
	defer release()
	check := handlers.NewShell(f.sbs, handlers.Base{GitProxy: "git"})
	res, err := check.Handle(f.ctx, jobWith(`{"cmd":"test \"$FOO\" = x && test \"$ORC_WORKSPACE\" = '`+ws.Root+`'","env":{"FOO":"x","ORC_WORKSPACE":"/evil"}}`), ws, f.sink)
	require.NoError(t, err)
	require.Equal(t, "pass", res.Port, res.Output["output"])
	res, err = check.Handle(f.ctx, jobWith(`{"cmd":"test -z \"$FOO\""}`), ws, f.sink)
	require.NoError(t, err)
	require.Equal(t, "pass", res.Port, "no env: nothing extra")
}

func TestMultiRepoReadOnly(t *testing.T) {
	f := newFixture(t)
	ref := core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", ReadOnly: true}, {Repo: "org/web", ReadOnly: true}}}
	ws, release := f.acquire(t, ref)
	require.Len(t, ws.Repos, 2)
	require.True(t, ws.Repos[0].ReadOnly)
	require.FileExists(t, filepath.Join(ws.Path, "org__api", "a.txt"))
	require.FileExists(t, filepath.Join(ws.Path, "org__web", "web.txt"))
	require.Equal(t, "HEAD", gitRun(t, ws.Repos[0].Path, "rev-parse", "--abbrev-ref", "HEAD"), "detached at the base")
	_, err := ws.Target()
	require.ErrorContains(t, err, "exactly one writable repository")
	release()
	_, release = f.acquire(t, ref)
	release()
	f.release(t, "inst/1")
	require.NoDirExists(t, ws.Path)
}

// TestMixedWorkspace: a writable repository on a branch next to a
// read-only one; the writable worktree is the workflow run's worktree of that
// repository, shared with single-repository jobs.
func TestMixedWorkspace(t *testing.T) {
	f := newFixture(t)
	ref := core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/web", Branch: "spec/1"}, {Repo: "org/api", ReadOnly: true}}}
	ws, release := f.acquire(t, ref)
	require.FileExists(t, filepath.Join(ws.Path, "org__api", "a.txt"))
	require.Equal(t, "spec/1", gitRun(t, filepath.Join(ws.Path, "org__web"), "rev-parse", "--abbrev-ref", "HEAD"))
	target, err := ws.Target()
	require.NoError(t, err)
	require.Equal(t, "org/web", target.Repo)

	// written through the view, checked and pushed in the writable repository
	writeFiles(t, filepath.Join(ws.Path, "org__web"), map[string]string{"spec.md": "# Spec\n"})
	res, err := handlers.NewShell(f.sbs, handlers.Base{GitProxy: "git"}).Handle(f.ctx, jobWith(`{"cmd":"test -f spec.md"}`), ws, f.sink)
	require.NoError(t, err)
	require.Equal(t, "pass", res.Port)
	// a sibling repository is reachable through $ORC_WORKSPACE
	res, err = handlers.NewShell(f.sbs, handlers.Base{GitProxy: "git"}).Handle(f.ctx, jobWith(`{"cmd":"test -f \"$ORC_WORKSPACE/org__api/a.txt\""}`), ws, f.sink)
	require.NoError(t, err)
	require.Equal(t, "pass", res.Port)
	_, err = handlers.NewPush(f.sbs, handlers.Base{GitProxy: "git"}).Handle(f.ctx, jobWith(`{"message":"spec"}`), ws, f.sink)
	require.NoError(t, err)
	require.Equal(t, "# Spec", gitRun(t, filepath.Join(f.remotes, "org/web.git"), "show", "spec/1:spec.md"))

	// the same worktree is locked while the multi-repository job runs
	ctx, cancel := context.WithCancel(f.ctx)
	cancel()
	_, _, err = f.ws.Acquire(ctx, "inst/1", "inst/1", core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/web", Branch: "spec/1"}}}, nil)
	require.ErrorContains(t, err, "workspace lock")
	release()

	single, release := f.acquire(t, core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/web", Branch: "spec/1"}}})
	require.Equal(t, target.Path, single.Path)
	require.Equal(t, target.Path, single.Repos[0].Path)
	release()

	_, release = f.acquire(t, ref)
	release()
	f.release(t, "inst/1")
	require.NoDirExists(t, ws.Path)
	require.NoDirExists(t, target.Path)
}

func TestWorkspaceErrors(t *testing.T) {
	f := newFixture(t)
	_, _, err := f.ws.Acquire(f.ctx, "i", "i", core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/missing", Branch: "b"}}}, nil)
	require.ErrorContains(t, err, "clone")
	remote(t, f.remotes, "org/badmanifest", map[string]string{".orc/repo.yaml": "colour: blue\n"})
	_, _, err = f.ws.Acquire(f.ctx, "i", "i", core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/badmanifest", ReadOnly: true}}}, nil)
	require.ErrorContains(t, err, "manifest of org/badmanifest", "a manifest that does not parse is an error")
	_, _, err = f.ws.Acquire(f.ctx, "i", "i", core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/badmanifest", Branch: "b"}}}, nil)
	require.ErrorContains(t, err, "colour")
	remote(t, f.remotes, "org/badsetup", map[string]string{".orc/repo.yaml": "setup: [exit 3]\n"})
	_, _, err = f.ws.Acquire(f.ctx, "i", "i", core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/badsetup", Branch: "b"}}}, nil)
	require.ErrorContains(t, err, "exited with 3")

	_, release := f.acquire(t, core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "b"}}})
	ctx, cancel := context.WithCancel(f.ctx)
	cancel()
	_, _, err = f.ws.Acquire(ctx, "inst/1", "inst/1", core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "b"}}}, nil)
	require.ErrorContains(t, err, "workspace lock", "the worktree is locked by the first job")
	release()

	_, err = handlers.NewShell(f.sbs, handlers.Base{GitProxy: "git"}).Handle(f.ctx, jobWith(`{"run":"validate"}`), core.WorkspaceDir{}, f.sink)
	require.ErrorContains(t, err, "exactly one writable repository")
	one := core.WorkspaceDir{Repos: []core.RepoDir{{Repo: "org/api"}}}
	_, err = handlers.NewShell(f.sbs, handlers.Base{GitProxy: "git"}).Handle(f.ctx, jobWith(`{"run":"lint"}`), one, f.sink)
	require.ErrorContains(t, err, "unknown run")
	_, err = handlers.NewShell(f.sbs, handlers.Base{GitProxy: "git"}).Handle(f.ctx, jobWith(`[`), core.WorkspaceDir{}, f.sink)
	require.Error(t, err)
}

// TestNoManifest: a repository without .orc/repo.yaml (org/web, default
// branch master) has the empty manifest: read-only and branch checkouts
// of its default branch, no setup, a validate without commands passes,
// git.sync-base merges the default branch.
func TestNoManifest(t *testing.T) {
	f := newFixture(t)
	bare := filepath.Join(f.remotes, "org/web.git")
	empty := core.RepoManifest{Repo: "org/web", Base: "master"}

	ro, release := f.acquire(t, core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/web", ReadOnly: true}}})
	require.Equal(t, empty, ro.Repos[0].Manifest)
	require.True(t, ro.Repos[0].ReadOnly)
	require.Equal(t, gitRun(t, bare, "rev-parse", "master"), gitRun(t, ro.Path, "rev-parse", "HEAD"), "detached at the default branch")
	release()

	ref := core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/web", Branch: "bot/w"}}}
	ws, release := f.acquire(t, ref)
	require.Equal(t, empty, ws.Repos[0].Manifest)
	require.Equal(t, "bot/w", gitRun(t, ws.Path, "rev-parse", "--abbrev-ref", "HEAD"))
	require.FileExists(t, filepath.Join(ws.Path, "web.txt"), "started from the default branch")
	res, err := handlers.NewShell(f.sbs, handlers.Base{GitProxy: "git"}).Handle(f.ctx, jobWith(`{"run":"validate"}`), ws, f.sink)
	require.NoError(t, err)
	require.Equal(t, "pass", res.Port, "no validate commands")
	release()

	commitTo(t, bare, "master", map[string]string{"more.txt": "more\n"})
	ws, release = f.acquire(t, ref)
	res, err = handlers.NewSyncBase(f.sbs, handlers.Base{GitProxy: "git"}).Handle(f.ctx, jobWith(`{}`), ws, f.sink)
	require.NoError(t, err)
	require.Equal(t, "merged", res.Port)
	require.FileExists(t, filepath.Join(ws.Path, "more.txt"))
	release()

	// a clone made before origin/HEAD was recorded gets it on the next sync
	clone := filepath.Join(f.root, core.WorkflowRunSandboxID("inst/1"), "repos", "org/web.git")
	gitRun(t, clone, "symbolic-ref", "--delete", "refs/remotes/origin/HEAD")
	_, release = f.acquire(t, core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/web", Branch: "bot/w2"}}})
	release()
	require.Equal(t, "origin/master", gitRun(t, clone, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"))
}

// TestChatSnapshot: a chat's read-only checkout of the workflow run's
// branches as the run left them (committed, pushed or not) or the base,
// outside the workflow run's locks, kept across turns and removed by the
// release; a branch not on the worker is an error (chats are only on
// running workflow runs).
func TestChatSnapshot(t *testing.T) {
	f := newFixture(t)
	ws, release := f.acquire(t, core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "bot/c"}}})
	writeFiles(t, ws.Path, map[string]string{"plan.md": "the plan\n"})
	gitRun(t, ws.Path, "add", "plan.md")
	gitRun(t, ws.Path, "commit", "-m", "plan")
	// the workflow run's worktree stays locked by a running job: the chat does not wait for it

	ref := core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "bot/c", ReadOnly: true}, {Repo: "org/web", ReadOnly: true}}}
	chat, err := f.ws.ChatSnapshot(f.ctx, "inst/1", "inst/1", "c1", ref)
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(chat.Path, "org__api", "plan.md"), "the local branch, not pushed")
	require.FileExists(t, filepath.Join(chat.Path, "org__web", "web.txt"))
	require.NotEqual(t, ws.Path, chat.Repos[0].Path)
	require.True(t, chat.Repos[0].ReadOnly)

	// kept across turns: a later commit does not change the snapshot
	writeFiles(t, ws.Path, map[string]string{"later.md": "later\n"})
	gitRun(t, ws.Path, "add", "later.md")
	gitRun(t, ws.Path, "commit", "-m", "later")
	release()
	again, err := f.ws.ChatSnapshot(f.ctx, "inst/1", "inst/1", "c1", ref)
	require.NoError(t, err)
	require.Equal(t, chat, again)
	require.NoFileExists(t, filepath.Join(again.Path, "org__api", "later.md"))

	one, err := f.ws.ChatSnapshot(f.ctx, "inst/1", "inst/1", "c2", core.WorkspaceRef{Repos: ref.Repos[:1]})
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(one.Path, "later.md"), "one repository is the working directory itself")

	f.release(t, "inst/1")
	require.NoDirExists(t, chat.Path)

	_, err = f.ws.ChatSnapshot(f.ctx, "inst/2", "inst/2", "c3", core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "bot/gone", ReadOnly: true}}})
	require.ErrorIs(t, err, core.ErrNotFound)
	_, err = f.ws.ChatSnapshot(f.ctx, "inst/2", "inst/2", "c4", core.WorkspaceRef{})
	require.Error(t, err)
	_, err = f.ws.ChatSnapshot(f.ctx, "inst/2", "inst/2", "c5", core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/missing"}}})
	require.Error(t, err)
}

// TestCommitIdentity: with no global git config, the commits of git.push,
// git.sync-base and git.rebase have the workspace identity as author and
// committer.
func TestCommitIdentity(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
	t.Setenv("HOME", t.TempDir())
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "")
		require.NoError(t, os.Unsetenv(k))
	}
	for name, id := range map[string]workspace.Identity{
		"default": {Name: "orc", Email: "orc@localhost"},
		"set":     {Name: "bot[bot]", Email: "1+bot[bot]@users.noreply.github.com"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixtureAs(t, id)
			bare := filepath.Join(f.remotes, "org/api.git")
			want := id.Name + " <" + id.Email + ">"
			who := func(rev string) string {
				return gitRun(t, bare, "log", "-1", "--format=%an <%ae>|%cn <%ce>", rev)
			}
			ref := core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "bot/id"}}}
			ws, release := f.acquire(t, ref)
			writeFiles(t, ws.Path, map[string]string{"a.txt": "branch\n"})
			_, err := handlers.NewPush(f.sbs, handlers.Base{GitProxy: "git"}).Handle(f.ctx, jobWith(`{"message":"own"}`), ws, f.sink)
			require.NoError(t, err)
			require.Equal(t, want+"|"+want, who("bot/id"))

			release()
			commitTo(t, bare, "main", map[string]string{"c.txt": "more\n"})
			ws, release = f.acquire(t, ref)
			defer release()
			res, err := handlers.NewSyncBase(f.sbs, handlers.Base{GitProxy: "git"}).Handle(f.ctx, jobWith(`{}`), ws, f.sink)
			require.NoError(t, err)
			require.Equal(t, "merged", res.Port)
			require.Equal(t, want+"|"+want, gitRun(t, ws.Path, "log", "-1", "--format=%an <%ae>|%cn <%ce>"))
		})
	}
}

// TestSharedSandboxRelease: two workflow runs on one sandbox owner; through
// the real ReleasingWorkflowRuns.Finish the child's release job cleans its
// directory and keeps the sandbox (and the sibling's worktree), the owner's
// destroys the sandbox.
func TestSharedSandboxRelease(t *testing.T) {
	f := newFixture(t)
	const owner, child, sibling = "inst/1", "inst/1/c1", "inst/1/c2"
	ref := core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "bot/x"}}}
	acq := func(run string, branch string) core.WorkspaceDir {
		r := ref
		r.Repos = []core.RepoRef{{Repo: "org/api", Branch: branch}}
		ws, release, err := f.ws.Acquire(f.ctx, owner, run, r, nil)
		require.NoError(t, err)
		release()
		return ws
	}
	wsChild, wsSibling := acq(child, "bot/c1"), acq(sibling, "bot/c2")
	sandboxDir := filepath.Join(f.root, core.WorkflowRunSandboxID(owner))
	require.DirExists(t, sandboxDir)

	ctrl := gomock.NewController(t)
	inner := mocks.NewMockWorkflowRunWriter(ctrl)
	inner.EXPECT().Finish(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
	reader := mocks.NewMockWorkflowRunReader(ctrl)
	reader.EXPECT().Get(gomock.Any(), child).Return(core.WorkflowRun{ID: child, SandboxRunID: owner}, nil)
	reader.EXPECT().Get(gomock.Any(), owner).Return(core.WorkflowRun{ID: owner}, nil)
	server := mocks.NewMockWorkerServer(ctrl)
	server.EXPECT().SendTo(gomock.Any(), "e1", gomock.Any()).DoAndReturn(func(ctx context.Context, _ string, m core.CPMessage) error {
		_, err := handlers.NewRelease(f.ws, f.sbs).Handle(ctx, *m.Job, core.WorkspaceDir{}, f.sink)
		return err
	}).Times(2)
	aff := storemem.NewAffinity()
	require.NoError(t, aff.Put(f.ctx, child, "org/api", "e1"))
	require.NoError(t, aff.Put(f.ctx, owner, "org/api", "e1"))
	w := cp.NewReleasingWorkflowRuns(inner, cp.ReleaseDeps{Affinity: aff, Reader: reader, Server: server, Clock: sysmem.NewClock(time.Now())})
	end := core.WorkflowRunEnd{Status: core.WorkflowRunSuccess}

	require.NoError(t, w.Finish(f.ctx, child, end))
	require.NoDirExists(t, wsChild.Path)
	require.DirExists(t, wsSibling.Path, "the sibling's worktree stays")
	require.DirExists(t, sandboxDir, "a child's release keeps the sandbox")
	require.Empty(t, gitRun(t, wsSibling.Path, "status", "--porcelain"))
	require.NotContains(t, gitRun(t, filepath.Join(f.root, core.WorkflowRunSandboxID(owner)), "-C", "repos/org/api.git", "worktree", "list"), "bot/c1")

	// the sibling can still run a job in the sandbox
	_, release, err := f.ws.Acquire(f.ctx, owner, sibling, core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "bot/c2"}}}, nil)
	require.NoError(t, err)
	release()

	require.NoError(t, w.Finish(f.ctx, owner, end))
	require.NoDirExists(t, sandboxDir, "the owner's release destroys the sandbox")

	// a late release of a child neither fails nor brings the sandbox back
	_, err = handlers.NewRelease(f.ws, f.sbs).Handle(f.ctx, core.Job{ID: "late", WorkflowRunID: sibling, SandboxRunID: owner}, core.WorkspaceDir{}, f.sink)
	require.NoError(t, err)
	require.NoDirExists(t, sandboxDir)
}
