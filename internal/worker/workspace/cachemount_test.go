package workspace_test

import (
	"context"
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

// cacheExec runs on the host like hostExec but fakes the guest's mounts: the
// mount script binds nothing and only records, and `mountinfo` is a list.
type cacheExec struct {
	host hostExec
	mu   sync.Mutex
	log  []string
	// mounted are the simulated mount points, in order.
	mounted []string
	noDisk  map[string]bool
	failUmt bool
}

func (c *cacheExec) Run(ctx context.Context, spec core.ExecSpec) (core.ExecResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case spec.Command == "sh" && len(spec.Args) >= 6 && strings.Contains(spec.Args[1], "mount --bind"):
		src, dst := spec.Args[3], spec.Args[4]
		name := strings.TrimPrefix(src, "/cache/")
		if c.noDisk[name] {
			c.log = append(c.log, "nodisk "+name)
			return core.ExecResult{ExitCode: 3}, nil
		}
		for _, m := range c.mounted {
			if m == dst {
				return core.ExecResult{}, nil // idempotent: already a mount point
			}
		}
		if err := os.MkdirAll(dst, 0o755); err != nil {
			return core.ExecResult{ExitCode: 1, Stderr: err.Error()}, nil
		}
		c.log = append(c.log, "mount "+name+" "+dst)
		c.mounted = append(c.mounted, dst)
		return core.ExecResult{}, nil
	case spec.Command == "sh" && len(spec.Args) >= 4 && strings.Contains(spec.Args[1], "/proc/self/mountinfo"):
		d := spec.Args[3]
		var out []string
		for _, m := range c.mounted {
			if m == d || strings.HasPrefix(m, d+"/") {
				out = append(out, m)
			}
		}
		return core.ExecResult{Stdout: strings.Join(out, "\n")}, nil
	case spec.Command == "sudo":
		if c.failUmt {
			return core.ExecResult{ExitCode: 32, Stderr: "target is busy"}, nil
		}
		m := spec.Args[2]
		c.log = append(c.log, "umount "+m)
		for i, x := range c.mounted {
			if x == m {
				c.mounted = append(c.mounted[:i], c.mounted[i+1:]...)
				break
			}
		}
		return core.ExecResult{}, nil
	case spec.Command == "rm":
		c.log = append(c.log, "rm")
		for _, m := range c.mounted {
			if strings.HasPrefix(m, spec.Args[1]+"/") {
				c.log = append(c.log, "rm over mount "+m)
			}
		}
	}
	c.mu.Unlock()
	res, err := c.host.Run(ctx, spec)
	c.mu.Lock()
	return res, err
}

func (c *cacheExec) mounts() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, l := range c.log {
		if strings.HasPrefix(l, "mount ") {
			out = append(out, l)
		}
	}
	return out
}

// commitFiles adds files to main of a remote made by remote().
func commitFiles(t *testing.T, repoDir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(repoDir, name)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(repoDir, name), []byte(content), 0o644))
	}
	for _, args := range [][]string{{"add", "-f", "."}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "files"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repoDir
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
	}
}

func cacheGitWith(t *testing.T, files map[string]string) (*workspace.Git, *cacheExec) {
	root := t.TempDir()
	remote(t, root)
	commitFiles(t, filepath.Join(root, "remotes", "org", "repo.git"), files)
	out, err := exec.Command("cp", "-r", filepath.Join(root, "remotes", "org", "repo.git"), filepath.Join(root, "remotes", "org", "other.git")).CombinedOutput()
	require.NoError(t, err, string(out))
	ce := &cacheExec{host: hostExec{dir: root}, noDisk: map[string]bool{}}
	g := workspace.New(sandboxes{exec: ce}, "file://"+root+"/remotes/{repo}", "git", workspace.Identity{Name: "orc", Email: "orc@localhost"}, parse)
	return g, ce
}

// cacheGit: org/repo and org/other have a tracked file tracked/f on main.
func cacheGit(t *testing.T) (*workspace.Git, *cacheExec, string) {
	g, ce := cacheGitWith(t, map[string]string{"tracked/f": "x"})
	return g, ce, ce.host.dir
}

func cached(caches map[string]string) context.Context {
	return core.WithCaches(context.Background(), caches)
}

func TestCachesMountOnEveryCall(t *testing.T) {
	g, ce, _ := cacheGit(t)
	ref := core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/repo", Branch: "feat"}}}
	ctx := cached(map[string]string{"target": "target", "cargo": "~/.cargo", "dock": "/var/lib/docker"})
	ws, rel, err := g.Acquire(ctx, "o", "o", ref, nil)
	require.NoError(t, err)
	rel()
	real, _ := filepath.EvalSymlinks(ws.Path)
	home := os.Getenv("HOME")
	assert.Equal(t, []string{"mount cargo " + home + "/.cargo", "mount target " + real + "/target"}, ce.mounts(),
		"the absolute path is mounted by the guest at boot, not here")

	// the mount is a mount point: the next job does nothing; one that lost
	// the mounts (a cache-switch restart) mounts again
	_, rel, err = g.Acquire(ctx, "o", "o", ref, nil)
	require.NoError(t, err)
	rel()
	assert.Len(t, ce.mounts(), 2, "idempotent")
	ce.mounted = nil
	_, rel, err = g.Acquire(ctx, "o", "o", ref, nil)
	require.NoError(t, err)
	rel()
	assert.Len(t, ce.mounts(), 4, "the worktree exists, the mounts are repaired")
}

func TestCachesMountBeforeSetup(t *testing.T) {
	// the setup of a new worktree runs after the mounts: this one needs the target
	g, _ := cacheGitWith(t, map[string]string{".orc/repo.yaml": "setup: test -d target && touch setup-saw-target"})
	ws, rel, err := g.Acquire(cached(map[string]string{"t": "target"}), "o", "o", core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/repo", Branch: "feat"}}}, nil)
	require.NoError(t, err)
	defer rel()
	require.FileExists(t, filepath.Join(ws.Path, "setup-saw-target"))
}

func TestCacheWithoutDiskStaysADirectory(t *testing.T) {
	g, ce, _ := cacheGit(t)
	ce.noDisk["target"] = true
	ws, rel, err := g.Acquire(cached(map[string]string{"target": "target"}), "o", "o", core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/repo", Branch: "feat"}}}, nil)
	require.NoError(t, err)
	rel()
	assert.Empty(t, ce.mounts())
	assert.Contains(t, ce.log, "nodisk target")
	_ = ws
}

func TestCachePathRejected(t *testing.T) {
	ref := core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/repo", Branch: "feat"}}}
	t.Run("tracked files", func(t *testing.T) {
		g, ce, _ := cacheGit(t)
		_, _, err := g.Acquire(cached(map[string]string{"a": "tracked"}), "o", "o", ref, nil)
		require.ErrorContains(t, err, "tracked files")
		assert.Empty(t, ce.mounts())
	})
	t.Run("a tracked file in a deeper path", func(t *testing.T) {
		g, _, _ := cacheGit(t)
		_, _, err := g.Acquire(cached(map[string]string{"a": "tracked/f"}), "o", "o", ref, nil)
		require.ErrorContains(t, err, "tracked files")
	})
	t.Run("symlink out of the worktree", func(t *testing.T) {
		g, ce, root := cacheGit(t)
		// the worktree of an earlier job holds the link
		ws, rel, err := g.Acquire(context.Background(), "o", "o", ref, nil)
		require.NoError(t, err)
		rel()
		outside := filepath.Join(root, "outside")
		require.NoError(t, os.MkdirAll(outside, 0o755))
		require.NoError(t, os.Symlink(outside, filepath.Join(ws.Path, "esc")))
		_, _, err = g.Acquire(cached(map[string]string{"a": "esc/x", "b": "ok"}), "o", "o", ref, nil)
		require.ErrorContains(t, err, "leaves the worktree")
		assert.Empty(t, ce.mounts(), "nothing mounted before the check passes")
	})
	t.Run("dot dot", func(t *testing.T) {
		g, ce, _ := cacheGit(t)
		_, _, err := g.Acquire(cached(map[string]string{"a": "../x"}), "o", "o", ref, nil)
		require.Error(t, err)
		assert.Empty(t, ce.mounts())
	})
}

func TestCacheMultiRepoView(t *testing.T) {
	g, ce, _ := cacheGit(t)
	ref := core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/repo", Branch: "feat"}, {Repo: "org/other", Branch: "feat"}}}
	ws, rel, err := g.Acquire(cached(map[string]string{"t": "org__other/target"}), "o", "o", ref, nil)
	require.NoError(t, err)
	rel()
	var other string
	for _, r := range ws.Repos {
		if r.Repo == "org/other" {
			other, _ = filepath.EvalSymlinks(r.Path)
		}
	}
	assert.Equal(t, []string{"mount t " + other + "/target"}, ce.mounts())

	for _, p := range []string{"target", "org__nope/target", "org__repo"} {
		_, _, err := g.Acquire(cached(map[string]string{"t": p}), "o", "o", ref, nil)
		require.Error(t, err, p)
	}
	_, _, err = g.Acquire(cached(map[string]string{"t": "target"}), "o", "o", ref, nil)
	require.ErrorContains(t, err, "link name")
}

func TestCacheNewPathForTheSameName(t *testing.T) {
	g, ce, _ := cacheGit(t)
	ref := core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/repo", Branch: "feat"}}}
	for _, p := range []string{"one", "two"} {
		_, rel, err := g.Acquire(cached(map[string]string{"c": p}), "o", "o", ref, nil)
		require.NoError(t, err)
		rel()
	}
	m := ce.mounts()
	require.Len(t, m, 2)
	assert.True(t, strings.HasSuffix(m[0], "/one"))
	assert.True(t, strings.HasSuffix(m[1], "/two"))
}

func TestHomeCachesWithoutWorkspace(t *testing.T) {
	ce := &cacheExec{host: hostExec{dir: t.TempDir()}, noDisk: map[string]bool{}}
	require.NoError(t, workspace.MountHomeCaches(context.Background(), ce, map[string]string{"c": "~/.c", "d": "/var/lib/docker"}))
	assert.Equal(t, []string{"mount c " + os.Getenv("HOME") + "/.c"}, ce.mounts())
	err := workspace.MountHomeCaches(context.Background(), ce, map[string]string{"c": "~/.x", "r": "rel"})
	require.ErrorContains(t, err, "needs a workspace")
	assert.Len(t, ce.mounts(), 1, "nothing mounted when a path fails")
}

func TestReleaseUnmountsBeforeRemoving(t *testing.T) {
	g, ce, _ := cacheGit(t)
	ref := core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/repo", Branch: "feat"}}}
	ws, rel, err := g.Acquire(cached(map[string]string{"t": "target", "u": "target/deep"}), "o", "run-b", ref, nil)
	require.NoError(t, err)
	rel()
	require.NoError(t, g.Release(context.Background(), "o", "run-b"))
	var seq []string
	for _, l := range ce.log {
		if strings.HasPrefix(l, "umount") || l == "rm" || strings.HasPrefix(l, "rm over") {
			seq = append(seq, l)
		}
	}
	real := ws.Path
	assert.Equal(t, []string{"umount " + real + "/target/deep", "umount " + real + "/target", "rm"}, seq, "the deepest first, rm over no mount")
	assert.Empty(t, ce.mounted)
}

func TestReleaseFailedUnmountKeepsTheFiles(t *testing.T) {
	g, ce, _ := cacheGit(t)
	ref := core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/repo", Branch: "feat"}}}
	ws, rel, err := g.Acquire(cached(map[string]string{"t": "target"}), "o", "run-b", ref, nil)
	require.NoError(t, err)
	rel()
	ce.failUmt = true
	err = g.Release(context.Background(), "o", "run-b")
	require.ErrorContains(t, err, "unmount")
	assert.NotContains(t, ce.log, "rm")
	require.DirExists(t, ws.Path)
}
