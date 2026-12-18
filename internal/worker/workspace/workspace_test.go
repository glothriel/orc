package workspace_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/worker/workspace"
)

// hostExec runs commands on the host in dir (the "sandbox").
type hostExec struct{ dir string }

func (h hostExec) Run(ctx context.Context, spec core.ExecSpec) (core.ExecResult, error) {
	name, args := spec.Command, spec.Args
	if spec.Shell {
		name, args = "sh", []string{"-c", spec.Command}
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = h.dir
	if spec.Dir != "" {
		cmd.Dir = spec.Dir
	}
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	res := core.ExecResult{Stdout: stdout.String(), Stderr: stderr.String()}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		res.ExitCode = ee.ExitCode()
		return res, nil
	}
	return res, err
}

type sandboxes struct {
	core.WorkflowRunSandboxes
	exec core.Exec
	// accesses, when set, records the access of every ExecWithoutPluginSetup.
	accesses *[]core.SandboxAccess
	// setups, when set, records the access of every Exec (plugin setups run).
	setups *[]core.SandboxAccess
}

func (s sandboxes) ExecWithoutPluginSetup(_ context.Context, _ string, access core.SandboxAccess) (core.Exec, func(), error) {
	if s.accesses != nil {
		*s.accesses = append(*s.accesses, access)
	}
	return s.exec, func() {}, nil
}

func (s sandboxes) Exec(_ context.Context, _ string, access core.SandboxAccess) (core.Exec, func(), error) {
	if s.setups != nil {
		*s.setups = append(*s.setups, access)
	}
	return s.exec, func() {}, nil
}

// parse reads "base: x" and "setup: x" lines; "bad" does not parse.
func parse(src []byte) (core.RepoManifest, error) {
	var m core.RepoManifest
	for _, l := range strings.Split(string(src), "\n") {
		k, v, _ := strings.Cut(l, ": ")
		switch k {
		case "base":
			m.Base = v
		case "setup":
			m.Setup = append(m.Setup, v)
		case "bad":
			return m, fmt.Errorf("bad manifest")
		}
	}
	return m, nil
}

// remote makes org/repo with branches main (the default) and develop,
// without .orc/repo.yaml.
func remote(t *testing.T, root string) {
	t.Helper()
	dir := filepath.Join(root, "remotes", "org", "repo.git")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "init"},
		{"branch", "develop"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
	}
}

func newGit(t *testing.T) *workspace.Git {
	root := t.TempDir()
	remote(t, root)
	return workspace.New(sandboxes{exec: hostExec{dir: root}}, "file://"+root+"/remotes/{repo}", "git", workspace.Identity{Name: "orc", Email: "orc@localhost"}, parse)
}

func TestShippedManifest(t *testing.T) {
	ctx := context.Background()
	g := newGit(t)
	ref := core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/repo", Manifest: "base: develop\nsetup: touch ran"}}}
	ws, release, err := g.Acquire(ctx, "i1", "i1", ref, nil)
	require.NoError(t, err)
	defer release()
	m := ws.Repos[0].Manifest
	require.Equal(t, "org/repo", m.Repo)
	require.Equal(t, "develop", m.Base)

	// A branch without a remote branch starts at the shipped base and
	// runs the shipped setup.
	ref = core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/repo", Branch: "feat", Manifest: "base: develop\nsetup: touch ran"}}}
	ws, release2, err := g.Acquire(ctx, "i2", "i2", ref, nil)
	require.NoError(t, err)
	defer release2()
	require.Equal(t, []string{"touch ran"}, ws.Repos[0].Manifest.Setup)
	_, err = os.Stat(filepath.Join(ws.Path, "ran"))
	require.NoError(t, err)
}

func TestNoShippedManifest(t *testing.T) {
	ctx := context.Background()
	g := newGit(t)
	ws, release, err := g.Acquire(ctx, "i1", "i1", core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/repo"}}}, nil)
	require.NoError(t, err)
	defer release()
	require.Equal(t, "main", ws.Repos[0].Manifest.Base)
}

func TestShippedManifestInvalid(t *testing.T) {
	ctx := context.Background()
	g := newGit(t)
	ref := core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/repo", Manifest: "bad: x"}}}
	_, _, err := g.Acquire(ctx, "i1", "i1", ref, nil)
	require.ErrorContains(t, err, "manifest of org/repo")
	_, err = g.ChatSnapshot(ctx, "i1", "i1", "c1", ref)
	require.ErrorContains(t, err, "manifest of org/repo")
}

func TestChatSnapshotShippedManifest(t *testing.T) {
	ctx := context.Background()
	g := newGit(t)
	ref := core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/repo", Manifest: "base: develop"}}}
	ws, err := g.ChatSnapshot(ctx, "i1", "i1", "c1", ref)
	require.NoError(t, err)
	require.Equal(t, "develop", ws.Repos[0].Manifest.Base)
}

// newGit2 is newGit with a second remote, org/other.
func newGit2(t *testing.T) *workspace.Git {
	root := t.TempDir()
	remote(t, root)
	out, err := exec.Command("cp", "-r", filepath.Join(root, "remotes", "org", "repo.git"), filepath.Join(root, "remotes", "org", "other.git")).CombinedOutput()
	require.NoError(t, err, string(out))
	return workspace.New(sandboxes{exec: hostExec{dir: root}}, "file://"+root+"/remotes/{repo}", "git", workspace.Identity{Name: "orc", Email: "orc@localhost"}, parse)
}

func TestRootSingleRepository(t *testing.T) {
	ctx := context.Background()
	for name, r := range map[string]core.RepoRef{
		"branch":    {Repo: "org/repo", Branch: "feat"},
		"no branch": {Repo: "org/repo"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGit(t)
			ws, release, err := g.Acquire(ctx, "i1", "i1", core.WorkspaceRef{Repos: []core.RepoRef{r}}, nil)
			require.NoError(t, err)
			defer release()
			require.NotEmpty(t, ws.Root)
			require.NotEqual(t, ws.Path, ws.Root)
			got, err := filepath.EvalSymlinks(filepath.Join(ws.Root, "org__repo"))
			require.NoError(t, err)
			want, err := filepath.EvalSymlinks(ws.Path)
			require.NoError(t, err)
			require.Equal(t, want, got)
		})
	}
}

func TestRootSeveralRepositories(t *testing.T) {
	ctx := context.Background()
	g := newGit2(t)
	ws, release, err := g.Acquire(ctx, "i1", "i1", core.WorkspaceRef{Repos: []core.RepoRef{
		{Repo: "org/repo", Branch: "feat"}, {Repo: "org/other"},
	}}, nil)
	require.NoError(t, err)
	defer release()
	require.NotEmpty(t, ws.Root)
	require.Equal(t, ws.Root, ws.Path)
	for _, r := range ws.Repos {
		got, err := filepath.EvalSymlinks(filepath.Join(ws.Root, strings.ReplaceAll(r.Repo, "/", "__")))
		require.NoError(t, err)
		want, err := filepath.EvalSymlinks(r.Path)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
}

func TestChatSnapshotRoot(t *testing.T) {
	ctx := context.Background()
	g := newGit2(t)
	ws, err := g.ChatSnapshot(ctx, "i1", "i1", "c1", core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/repo"}}})
	require.NoError(t, err)
	require.Equal(t, filepath.Dir(ws.Path), ws.Root)
	require.DirExists(t, filepath.Join(ws.Root, "org__repo"))

	ws, err = g.ChatSnapshot(ctx, "i1", "i1", "c2", core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/repo"}, {Repo: "org/other"}}})
	require.NoError(t, err)
	require.Equal(t, ws.Path, ws.Root)
	require.DirExists(t, filepath.Join(ws.Root, "org__other"))
}

// TestGitIdentity: the identity is in the config of the worktree after
// Acquire, and a changed identity reaches an existing worktree.
func TestGitIdentity(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	remote(t, root)
	ref := core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/repo", Branch: "feat"}}}
	for _, id := range []workspace.Identity{{Name: "a", Email: "a@x"}, {Name: "b", Email: "b@x"}} {
		g := workspace.New(sandboxes{exec: hostExec{dir: root}}, "file://"+root+"/remotes/{repo}", "git", id, parse)
		ws, release, err := g.Acquire(ctx, "i1", "i1", ref, nil)
		require.NoError(t, err)
		for k, want := range map[string]string{"user.name": id.Name, "user.email": id.Email} {
			out, err := exec.Command("git", "-C", ws.Path, "config", k).Output()
			require.NoError(t, err)
			require.Equal(t, want, strings.TrimSpace(string(out)))
		}
		release()
	}
}

func TestPerRunDirectory(t *testing.T) {
	ctx := context.Background()
	g := newGit(t)
	ref := core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/repo"}}}
	a, relA, err := g.Acquire(ctx, "org/repo#1@a", "org/repo#1@a", ref, nil)
	require.NoError(t, err)
	defer relA()
	b, relB, err := g.Acquire(ctx, "org/repo#1@a", "org/repo#1@b", ref, nil)
	require.NoError(t, err)
	defer relB()
	require.NotEqual(t, a.Path, b.Path)
	require.Contains(t, a.Path, string(filepath.Separator)+filepath.Join("work", workspace.RunDir("org/repo#1@a"))+string(filepath.Separator))
	require.Contains(t, b.Path, filepath.Join("work", workspace.RunDir("org/repo#1@b")))
	require.Len(t, workspace.RunDir("x"), 12)
	// One bare clone, shared.
	root := strings.TrimSuffix(a.Path, a.Path[strings.Index(a.Path, "/work/"):])
	require.DirExists(t, filepath.Join(root, "repos", "org", "repo.git"))
}

// TestSharedOwnerConcurrent: runs with one sandbox owner acquiring one
// repository at once clone it once and add their worktrees one at a time.
func TestSharedOwnerConcurrent(t *testing.T) {
	ctx := context.Background()
	g := newGit(t)
	ref := core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/repo"}}}
	var wg sync.WaitGroup
	paths := make([]string, 6)
	for i := range paths {
		wg.Go(func() {
			ws, release, err := g.Acquire(ctx, "owner", fmt.Sprintf("run-%d", i), ref, nil)
			if !assert.NoError(t, err) {
				return
			}
			defer release()
			paths[i] = ws.Path
		})
	}
	wg.Wait()
	seen := map[string]bool{}
	for _, p := range paths {
		require.NotEmpty(t, p)
		require.False(t, seen[p])
		seen[p] = true
	}
}

// goneSandboxes has no sandbox: Exec fails like WithoutCreate does.
type goneSandboxes struct{ core.WorkflowRunSandboxes }

func (goneSandboxes) ExecWithoutPluginSetup(ctx context.Context, _ string, _ core.SandboxAccess) (core.Exec, func(), error) {
	if !core.CreateForbidden(ctx) {
		return nil, nil, errors.New("created a sandbox")
	}
	return nil, nil, core.ErrSandboxGone
}

func TestReleaseNonOwner(t *testing.T) {
	ctx := context.Background()
	g := newGit(t)
	ref := core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/repo", Branch: "a"}}}
	a, relA, err := g.Acquire(ctx, "owner", "run-a", ref, nil)
	require.NoError(t, err)
	relA()
	ref.Repos[0].Branch = "b"
	b, relB, err := g.Acquire(ctx, "owner", "run-b", ref, nil)
	require.NoError(t, err)
	relB()

	require.NoError(t, g.Release(ctx, "owner", "run-a"))
	require.NoDirExists(t, a.Path)
	require.DirExists(t, b.Path)
	root := strings.TrimSuffix(b.Path, b.Path[strings.Index(b.Path, "/work/"):])
	out, err := exec.Command("git", "-C", filepath.Join(root, "repos", "org", "repo.git"), "worktree", "list").CombinedOutput()
	require.NoError(t, err, string(out))
	require.NotContains(t, string(out), a.Path, "the worktree metadata is pruned")
	require.Contains(t, string(out), b.Path)

	// the owner's release leaves files to the sandbox
	require.NoError(t, g.Release(ctx, "owner", "owner"))
	require.DirExists(t, b.Path)
}

func TestReleaseSandboxGone(t *testing.T) {
	g := workspace.New(goneSandboxes{}, "file:///nowhere/{repo}", "git", workspace.Identity{}, parse)
	require.NoError(t, g.Release(context.Background(), "owner", "child"))
	require.NoError(t, g.Release(context.Background(), "owner", "owner"))
}

// TestCancelledAcquireKeepsSibling: a child's job cancelled in Acquire (a
// cancel or terminate) leaves the sibling's worktree and the shared clone.
func TestCancelledAcquireKeepsSibling(t *testing.T) {
	ctx := context.Background()
	g := newGit(t)
	b, relB, err := g.Acquire(ctx, "owner", "run-b", core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/repo", Branch: "b"}}}, nil)
	require.NoError(t, err)
	relB()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, _, err = g.Acquire(cancelled, "owner", "run-a", core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/repo", Branch: "a"}}}, nil)
	require.Error(t, err)
	require.DirExists(t, b.Path)
	_, relB, err = g.Acquire(ctx, "owner", "run-b", core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/repo", Branch: "b"}}}, nil)
	require.NoError(t, err)
	relB()
}

// The workspace's commands get the git proxy for its own repositories, as
// its jobs do: the CP refuses a fetch of any other repository without a
// sandbox.egress read.
func TestAcquireGrantsTheGitProxyForItsRepositories(t *testing.T) {
	root := t.TempDir()
	remote(t, root)
	var accesses []core.SandboxAccess
	g := workspace.New(sandboxes{exec: hostExec{dir: root}, accesses: &accesses}, "file://"+root+"/remotes/{repo}", "mirror", workspace.Identity{Name: "orc", Email: "orc@localhost"}, parse)
	_, release, err := g.Acquire(context.Background(), "i1", "i1", core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/repo"}}}, nil)
	require.NoError(t, err)
	defer release()
	require.NotEmpty(t, accesses)
	for _, a := range accesses {
		require.Equal(t, core.SandboxAccess{Egress: map[string]map[string]any{"mirror": {}}, Repos: []string{"org/repo"}}, a)
	}
}

// The manifest's setup of a new worktree runs once, with its own grant (git
// proxy, the job's egress with nil settings as {}); preparation and an
// existing worktree take no plugin setups.
func TestManifestSetupTakesItsOwnGrantWithTheJobsEgress(t *testing.T) {
	root := t.TempDir()
	remote(t, root)
	var accesses, setups []core.SandboxAccess
	g := workspace.New(sandboxes{exec: hostExec{dir: root}, accesses: &accesses, setups: &setups}, "file://"+root+"/remotes/{repo}", "mirror", workspace.Identity{Name: "orc", Email: "orc@localhost"}, parse)
	ref := core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/repo", Branch: "feat", Manifest: "setup: touch ran"}}}
	egress := map[string]map[string]any{"anthropic": nil, "jira": {"x": 1}}
	_, release, err := g.Acquire(context.Background(), "i1", "i1", ref, egress)
	require.NoError(t, err)
	release()
	require.Equal(t, []core.SandboxAccess{{Egress: map[string]map[string]any{"anthropic": {}, "jira": {"x": 1}, "mirror": {}}, Repos: []string{"org/repo"}}}, setups)
	_, release, err = g.Acquire(context.Background(), "i1", "i1", ref, egress)
	require.NoError(t, err)
	release()
	require.Len(t, setups, 1)
	require.NotEmpty(t, accesses)
}

// flakyExec fails the first network git call with stderr, then delegates.
type flakyExec struct {
	core.Exec
	stderr  string
	mu      sync.Mutex
	network int
}

func (f *flakyExec) Run(ctx context.Context, spec core.ExecSpec) (core.ExecResult, error) {
	for _, a := range spec.Args {
		if a == "clone" || a == "fetch" {
			f.mu.Lock()
			f.network++
			n := f.network
			f.mu.Unlock()
			if n == 1 {
				return core.ExecResult{ExitCode: 128, Stderr: f.stderr}, nil
			}
			break
		}
	}
	return f.Exec.Run(ctx, spec)
}

func TestAcquireRepeatsTransientNetworkFailure(t *testing.T) {
	root := t.TempDir()
	remote(t, root)
	fx := &flakyExec{Exec: hostExec{dir: root}, stderr: "fatal: unable to access 'x': The requested URL returned error: 503"}
	g := workspace.New(sandboxes{exec: fx}, "file://"+root+"/remotes/{repo}", "git", workspace.Identity{Name: "orc", Email: "orc@localhost"}, parse)
	_, release, err := g.Acquire(context.Background(), "i1", "i1", core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/repo"}}}, nil)
	require.NoError(t, err)
	defer release()
	require.GreaterOrEqual(t, fx.network, 2)
}

func TestAcquireFailsAtOnceOnPermanentFailure(t *testing.T) {
	root := t.TempDir()
	remote(t, root)
	fx := &flakyExec{Exec: hostExec{dir: root}, stderr: "fatal: Authentication failed for 'x'"}
	g := workspace.New(sandboxes{exec: fx}, "file://"+root+"/remotes/{repo}", "git", workspace.Identity{Name: "orc", Email: "orc@localhost"}, parse)
	_, _, err := g.Acquire(context.Background(), "i1", "i1", core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/repo"}}}, nil)
	require.Error(t, err)
	require.Equal(t, 1, fx.network)
}

func TestSnapshotOfLocalBranch(t *testing.T) {
	ctx := context.Background()
	g := newGit(t)
	// the owner's writable worktree creates the local branch
	w, relW, err := g.Acquire(ctx, "owner", "owner", core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/repo", Branch: "feat"}}}, nil)
	require.NoError(t, err)
	relW()
	cmds := [][]string{{"add", "-A"}, {"-c", "user.name=a", "-c", "user.email=a@b", "commit", "-m", "x", "--allow-empty"}}
	require.NoError(t, os.WriteFile(filepath.Join(w.Path, "committed.txt"), []byte("c"), 0o644))
	for _, c := range cmds {
		out, err := exec.Command("git", append([]string{"-C", w.Path}, c...)...).CombinedOutput()
		require.NoError(t, err, string(out))
	}
	require.NoError(t, os.WriteFile(filepath.Join(w.Path, "dirty.txt"), []byte("d"), 0o644))

	s, relS, err := g.Acquire(ctx, "owner", "run-s", core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/repo", Branch: "feat", ReadOnly: true, Snapshot: true}}}, nil)
	require.NoError(t, err)
	defer relS()
	require.True(t, s.Repos[0].ReadOnly)
	require.Contains(t, s.Repos[0].Path, filepath.Join("work", workspace.RunDir("run-s"), "snapshot", "org__repo"))
	require.FileExists(t, filepath.Join(s.Path, "committed.txt"))
	require.NoFileExists(t, filepath.Join(s.Path, "dirty.txt"))
	head, err := exec.Command("git", "-C", s.Path, "symbolic-ref", "-q", "HEAD").CombinedOutput()
	require.Error(t, err, "detached: %s", head)

	// a second workflow run has its own snapshot; release removes only its own
	s2, relS2, err := g.Acquire(ctx, "owner", "run-t", core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/repo", Branch: "feat", ReadOnly: true, Snapshot: true}}}, nil)
	require.NoError(t, err)
	defer relS2()
	require.NotEqual(t, s.Path, s2.Path)
	require.NoError(t, g.Release(ctx, "owner", "run-s"))
	require.NoDirExists(t, s.Path)
	require.DirExists(t, s2.Path)
	require.DirExists(t, w.Path)
}

func TestSnapshotMissingBranch(t *testing.T) {
	g := newGit(t)
	_, _, err := g.Acquire(context.Background(), "o", "o", core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/repo", Branch: "nope", ReadOnly: true, Snapshot: true}}}, nil)
	require.ErrorIs(t, err, core.ErrNotFound)
}

func TestSnapshotWithoutBranchIsNotBase(t *testing.T) {
	g := newGit(t)
	ws, rel, err := g.Acquire(context.Background(), "o", "o", core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/repo", ReadOnly: true, Snapshot: true}}}, nil)
	require.NoError(t, err)
	defer rel()
	require.Contains(t, ws.Path, filepath.Join("snapshot", "org__repo"))
	require.NotContains(t, ws.Path, filepath.Join("base", "org__repo"))
}

func TestSnapshotNotReadOnlyRejected(t *testing.T) {
	g := newGit(t)
	_, _, err := g.Acquire(context.Background(), "o", "o", core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/repo", Branch: "feat", Snapshot: true}}}, nil)
	require.ErrorContains(t, err, "snapshot must be read-only")
}
