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

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"orc/internal/core"
	"orc/internal/core/mocks"
	"orc/internal/dsl"
	"orc/internal/edge/handlers"
	"orc/internal/edge/workspace"
	"orc/internal/sys"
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
	work := t.TempDir()
	gitRun(t, work, "init", "-q", "-b", "main")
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

const manifest = "base: main\nvalidate: [test -f ok.txt, echo validated]\nsetup: [touch .orc/setup-ran]\n"

type fixture struct {
	ctx     context.Context //nolint:containedctx // test lifetime
	remotes string
	ws      *workspace.Git
	exec    core.Exec
	sink    *mocks.MockProgressSink
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	remotes := t.TempDir()
	remote(t, remotes, "org/api", map[string]string{".orc/repo.yaml": manifest, "a.txt": "base\n"})
	remote(t, remotes, "org/web", map[string]string{".orc/repo.yaml": "base: main\n", "web.txt": "web\n"})
	ctrl := gomock.NewController(t)
	sink := mocks.NewMockProgressSink(ctrl)
	sink.EXPECT().Emit(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
	ex := sys.NewExec()
	return &fixture{ctx: context.Background(), remotes: remotes, exec: ex, sink: sink,
		ws: workspace.New(ex, filepath.Join(t.TempDir(), "root"), "file://"+remotes+"/{repo}.git", dsl.ParseManifest)}
}

func (f *fixture) acquire(t *testing.T, ref core.WorkspaceRef) (core.WorkspaceDir, func()) {
	t.Helper()
	ws, release, err := f.ws.Acquire(f.ctx, "inst/1", ref)
	require.NoError(t, err)
	return ws, release
}

func jobWith(params string) core.Job {
	return core.Job{ID: "inst/1/n/1", InstanceID: "inst/1", Params: json.RawMessage(params)}
}

func TestWorkspaceCheckPushRelease(t *testing.T) {
	f := newFixture(t)
	ref := core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "bot/x", From: "feature/none"}}}
	ws, release := f.acquire(t, ref)
	require.Equal(t, "main", ws.Repos[0].Manifest.Base)
	require.Equal(t, "org/api", ws.Repos[0].Manifest.Repo)
	require.FileExists(t, filepath.Join(ws.Path, ".orc", "setup-ran"))
	require.Equal(t, "bot/x", gitRun(t, ws.Path, "rev-parse", "--abbrev-ref", "HEAD"))

	check := handlers.NewCheck(f.exec)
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

	res, err = handlers.NewPush(f.exec).Handle(f.ctx, jobWith(`{"message":"n#1"}`), ws, f.sink)
	require.NoError(t, err)
	bare := filepath.Join(f.remotes, "org/api.git")
	require.Equal(t, res.Output["sha"], gitRun(t, bare, "rev-parse", "bot/x"))
	require.Equal(t, "n#1", gitRun(t, bare, "log", "-1", "--format=%s", "bot/x"))
	require.NotContains(t, gitRun(t, bare, "ls-tree", "-r", "--name-only", "bot/x"), "setup-ran", ".orc state is excluded")
	// clean tree: push only
	res2, err := handlers.NewPush(f.exec).Handle(f.ctx, jobWith(`{}`), ws, f.sink)
	require.NoError(t, err)
	require.Equal(t, res.Output["sha"], res2.Output["sha"])
	release()

	// a second acquire reuses the worktree without reset (the lock was released)
	ws2, release2 := f.acquire(t, ref)
	require.FileExists(t, filepath.Join(ws2.Path, "ok.txt"))
	release2()

	_, err = handlers.NewRelease(f.ws).Handle(f.ctx, jobWith(`{}`), core.WorkspaceDir{}, f.sink)
	require.NoError(t, err)
	require.NoDirExists(t, ws.Path)
}

func TestSyncBase(t *testing.T) {
	f := newFixture(t)
	bare := filepath.Join(f.remotes, "org/api.git")
	commitTo(t, bare, "main", map[string]string{"b.txt": "from main\n"})
	ref := core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "bot/y"}}}
	sync := handlers.NewSyncBase(f.exec)

	ws, release := f.acquire(t, ref)
	res, err := sync.Handle(f.ctx, jobWith(`{}`), ws, f.sink)
	require.NoError(t, err)
	require.Equal(t, "up-to-date", res.Port)
	writeFiles(t, ws.Path, map[string]string{"a.txt": "branch change\n"})
	_, err = handlers.NewPush(f.exec).Handle(f.ctx, jobWith(`{"message":"branch"}`), ws, f.sink)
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
	_, err = handlers.NewPush(f.exec).Handle(f.ctx, jobWith(`{"message":"resolve"}`), ws, f.sink)
	require.NoError(t, err)
	require.Equal(t, "resolved", gitRun(t, bare, "show", "bot/y:a.txt"))
}

// TestSyncBaseFrom merges another branch of the remote (from) instead of
// the manifest base.
func TestSyncBaseFrom(t *testing.T) {
	f := newFixture(t)
	bare := filepath.Join(f.remotes, "org/api.git")
	gitRun(t, bare, "branch", "feature/x", "main")
	commitTo(t, bare, "feature/x", map[string]string{"f.txt": "feature\n"})
	commitTo(t, bare, "main", map[string]string{"m.txt": "main\n"})
	ws, release := f.acquire(t, core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "bot/z", From: "main"}}})
	defer release()
	sync := handlers.NewSyncBase(f.exec)
	res, err := sync.Handle(f.ctx, jobWith(`{"from":"feature/x"}`), ws, f.sink)
	require.NoError(t, err)
	require.Equal(t, "merged", res.Port)
	require.FileExists(t, filepath.Join(ws.Path, "f.txt"))
	res, err = sync.Handle(f.ctx, jobWith(`{"from":"feature/x"}`), ws, f.sink)
	require.NoError(t, err)
	require.Equal(t, "up-to-date", res.Port)
	_, err = sync.Handle(f.ctx, jobWith(`{"from":1}`), ws, f.sink)
	require.Error(t, err, "bad params")
}

func TestCheckTimeout(t *testing.T) {
	f := newFixture(t)
	ws, release := f.acquire(t, core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "bot/t"}}})
	defer release()
	res, err := handlers.NewCheck(f.exec).Handle(f.ctx, jobWith(`{"cmd":"sleep 10","timeout_s":0.2}`), ws, f.sink)
	require.NoError(t, err)
	require.Equal(t, core.JobFailed, res.Status)
	require.Equal(t, "fail", res.Port)
	require.Equal(t, -1, res.Output["exit_code"])
	require.Contains(t, res.Output["output"], "timeout after 0.2s")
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
	require.NoError(t, f.ws.Release(f.ctx, "inst/1"))
	require.NoDirExists(t, ws.Path)
}

// TestMixedWorkspace: a writable repository on a branch next to a
// read-only one; the writable worktree is the instance's worktree of that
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
	res, err := handlers.NewCheck(f.exec).Handle(f.ctx, jobWith(`{"cmd":"test -f spec.md"}`), ws, f.sink)
	require.NoError(t, err)
	require.Equal(t, "pass", res.Port)
	_, err = handlers.NewPush(f.exec).Handle(f.ctx, jobWith(`{"message":"spec"}`), ws, f.sink)
	require.NoError(t, err)
	require.Equal(t, "# Spec", gitRun(t, filepath.Join(f.remotes, "org/web.git"), "show", "spec/1:spec.md"))

	// the same worktree is locked while the multi-repository job runs
	ctx, cancel := context.WithCancel(f.ctx)
	cancel()
	_, _, err = f.ws.Acquire(ctx, "inst/1", core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/web", Branch: "spec/1"}}})
	require.ErrorContains(t, err, "workspace lock")
	release()

	single, release := f.acquire(t, core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/web", Branch: "spec/1"}}})
	require.Equal(t, target.Path, single.Path)
	require.Equal(t, target.Path, single.Repos[0].Path)
	release()

	_, release = f.acquire(t, ref)
	release()
	require.NoError(t, f.ws.Release(f.ctx, "inst/1"))
	require.NoDirExists(t, ws.Path)
	require.NoDirExists(t, target.Path)
}

func TestWorkspaceErrors(t *testing.T) {
	f := newFixture(t)
	_, _, err := f.ws.Acquire(f.ctx, "i", core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/missing", Branch: "b"}}})
	require.ErrorContains(t, err, "clone")
	remote(t, f.remotes, "org/nomanifest", map[string]string{"x": "y"})
	_, _, err = f.ws.Acquire(f.ctx, "i", core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/nomanifest", Branch: "b"}}})
	require.ErrorContains(t, err, "no manifest")
	remote(t, f.remotes, "org/badsetup", map[string]string{".orc/repo.yaml": "setup: [exit 3]\n"})
	_, _, err = f.ws.Acquire(f.ctx, "i", core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/badsetup", Branch: "b"}}})
	require.ErrorContains(t, err, "exited with 3")

	_, release := f.acquire(t, core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "b"}}})
	ctx, cancel := context.WithCancel(f.ctx)
	cancel()
	_, _, err = f.ws.Acquire(ctx, "inst/1", core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api", Branch: "b"}}})
	require.ErrorContains(t, err, "workspace lock", "the worktree is locked by the first job")
	release()

	_, err = handlers.NewCheck(f.exec).Handle(f.ctx, jobWith(`{"run":"validate"}`), core.WorkspaceDir{}, f.sink)
	require.ErrorContains(t, err, "exactly one writable repository")
	one := core.WorkspaceDir{Repos: []core.RepoDir{{Repo: "org/api"}}}
	_, err = handlers.NewCheck(f.exec).Handle(f.ctx, jobWith(`{"run":"lint"}`), one, f.sink)
	require.ErrorContains(t, err, "unknown run")
	_, err = handlers.NewCheck(f.exec).Handle(f.ctx, jobWith(`[`), core.WorkspaceDir{}, f.sink)
	require.Error(t, err)
}
