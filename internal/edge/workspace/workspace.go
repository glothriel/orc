// Package workspace implements core.Workspaces with the git CLI (through
// core.Exec): a bare clone per repository and one worktree per instance
// and repository, locked for the duration of a job.
package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"orc/internal/core"
)

// ManifestFile is the path of the repository manifest. It is optional: a
// repository without it has the empty manifest.
const ManifestFile = ".orc/repo.yaml"

// originHead is the remote's default branch in a bare clone.
const originHead = "refs/remotes/origin/HEAD"

// ManifestParser parses .orc/repo.yaml.
type ManifestParser func(src []byte) (core.RepoManifest, error)

// Git is the git CLI workspace manager.
type Git struct {
	exec   core.Exec
	root   string
	gitURL string
	parse  ManifestParser
	mu     sync.Mutex
	locks  map[string]chan struct{}
	repoMu map[string]*sync.Mutex
}

var _ core.Workspaces = (*Git)(nil)

// New returns a workspace manager rooted at root; gitURL is a template
// with {repo} (e.g. git@github.com:{repo}.git or file:///repos/{repo}).
func New(exec core.Exec, root, gitURL string, parse ManifestParser) *Git {
	return &Git{exec: exec, root: root, gitURL: gitURL, parse: parse,
		locks: map[string]chan struct{}{}, repoMu: map[string]*sync.Mutex{}}
}

// Acquire prepares the workspace of an instance and locks it. Every
// repository with a branch is the instance's worktree on that branch at
// <instance>/<org__repo> (shared by every job of the instance in that
// repository); a read-only repository without a branch is a detached
// checkout of the manifest base (by default the remote's default branch)
// at <instance>/base/<org__repo>. A single
// repository is the job's working directory itself; several are linked
// into <instance>/views/<key>/<org__repo>.
func (g *Git) Acquire(ctx context.Context, instanceID string, ref core.WorkspaceRef) (core.WorkspaceDir, func(), error) {
	if len(ref.Repos) == 0 {
		return core.WorkspaceDir{}, nil, fmt.Errorf("workspace without repositories")
	}
	dir := g.instanceDir(instanceID)
	paths := make([]string, len(ref.Repos))
	for i, r := range ref.Repos {
		paths[i] = repoPath(dir, r)
	}
	release, err := g.lockAll(ctx, paths)
	if err != nil {
		return core.WorkspaceDir{}, nil, err
	}
	ws := core.WorkspaceDir{}
	for i, r := range ref.Repos {
		var rd core.RepoDir
		if r.Branch != "" {
			rd, err = g.onBranch(ctx, paths[i], r)
		} else {
			rd, err = g.atBase(ctx, paths[i], r)
		}
		if err != nil {
			release()
			return core.WorkspaceDir{}, nil, err
		}
		ws.Repos = append(ws.Repos, rd)
	}
	if len(ws.Repos) == 1 {
		ws.Path = ws.Repos[0].Path
		return ws, release, nil
	}
	view, err := linkView(dir, ws.Repos)
	if err != nil {
		release()
		return core.WorkspaceDir{}, nil, err
	}
	ws.Path = view
	return ws, release, nil
}

// repoPath is where the worktree of a workspace repository lives.
func repoPath(dir string, r core.RepoRef) string {
	if r.Branch == "" {
		return filepath.Join(dir, "base", safe(r.Repo))
	}
	return filepath.Join(dir, safe(r.Repo))
}

// linkView links the repositories of a multi-repository workspace into
// one directory, named after the set of repositories and their paths.
func linkView(dir string, repos []core.RepoDir) (string, error) {
	var key []string
	for _, r := range repos {
		key = append(key, safe(r.Repo)+"="+r.Path)
	}
	sort.Strings(key)
	sum := sha256.Sum256([]byte(strings.Join(key, "\n")))
	view := filepath.Join(dir, "views", hex.EncodeToString(sum[:])[:12])
	if err := os.MkdirAll(view, 0o755); err != nil {
		return "", fmt.Errorf("workspace view: %w", err)
	}
	for _, r := range repos {
		link := filepath.Join(view, safe(r.Repo))
		if _, err := os.Lstat(link); err == nil {
			continue
		}
		if err := os.Symlink(r.Path, link); err != nil {
			return "", fmt.Errorf("workspace view: %w", err)
		}
	}
	return view, nil
}

// ChatSnapshot prepares the read-only working directory of a side chat at
// <instance>/chats/<chat>/<org__repo>: a detached checkout per repository
// of the branch it had in the chatted run (the base when the branch is
// gone, reported in notes). It takes no lock of the instance's worktrees,
// is made once and kept for every turn of the chat (a snapshot, not
// refreshed), and is recreated from the remote when missing (after the
// instance's release). One repository is the working directory itself.
func (g *Git) ChatSnapshot(ctx context.Context, instanceID, chatID string, ref core.WorkspaceRef) (core.WorkspaceDir, []string, error) {
	if len(ref.Repos) == 0 {
		return core.WorkspaceDir{}, nil, fmt.Errorf("chat without repositories")
	}
	dir := filepath.Join(g.instanceDir(instanceID), "chats", safe(chatID))
	release, err := g.lock(ctx, dir)
	if err != nil {
		return core.WorkspaceDir{}, nil, err
	}
	defer release()
	var ws core.WorkspaceDir
	var notes []string
	for _, r := range ref.Repos {
		wt := filepath.Join(dir, safe(r.Repo))
		var note string
		if _, err := g.syncAndAdd(ctx, r.Repo, wt, func(bare string) ([]string, error) {
			start := ""
			if r.Branch != "" && g.hasRef(ctx, bare, "refs/remotes/origin/"+r.Branch) {
				start = "origin/" + r.Branch
			} else {
				base, err := g.base(ctx, bare, r.Repo)
				if err != nil {
					return nil, err
				}
				start = "origin/" + base
				if r.Branch != "" {
					note = fmt.Sprintf("%s: branch %s no longer exists, the snapshot shows %s", r.Repo, r.Branch, base)
				}
			}
			return []string{"worktree", "add", "--detach", wt, start}, nil
		}); err != nil {
			return core.WorkspaceDir{}, nil, err
		}
		if note != "" {
			notes = append(notes, note)
		}
		m, err := g.manifest(ctx, wt, r.Repo)
		if err != nil {
			return core.WorkspaceDir{}, nil, err
		}
		ws.Repos = append(ws.Repos, core.RepoDir{Repo: r.Repo, Branch: r.Branch, Path: wt, Manifest: m, ReadOnly: true})
	}
	ws.Path = dir
	if len(ws.Repos) == 1 {
		ws.Path = ws.Repos[0].Path
	}
	return ws, notes, nil
}

// Release removes every worktree of an instance (chat snapshots too).
func (g *Git) Release(ctx context.Context, instanceID string) error {
	dir := g.instanceDir(instanceID)
	var wts []string
	parents := []string{dir, filepath.Join(dir, "base")}
	if chats, err := os.ReadDir(filepath.Join(dir, "chats")); err == nil {
		for _, c := range chats {
			if c.IsDir() {
				parents = append(parents, filepath.Join(dir, "chats", c.Name()))
			}
		}
	}
	for _, d := range parents {
		entries, err := os.ReadDir(d)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("release: %w", err)
		}
		for _, e := range entries {
			if e.IsDir() && strings.Contains(e.Name(), "__") {
				wts = append(wts, filepath.Join(d, e.Name()))
			}
		}
	}
	for _, wt := range wts {
		if err := g.remove(ctx, strings.Replace(filepath.Base(wt), "__", "/", 1), wt); err != nil {
			return err
		}
	}
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("release: %w", err)
	}
	return nil
}

// onBranch prepares the instance's worktree of a repository on its
// branch; a new worktree runs the manifest's setup commands.
func (g *Git) onBranch(ctx context.Context, wt string, ref core.RepoRef) (core.RepoDir, error) {
	created, err := g.syncAndAdd(ctx, ref.Repo, wt, func(bare string) ([]string, error) {
		start, err := g.startPoint(ctx, bare, ref)
		if err != nil {
			return nil, err
		}
		return []string{"worktree", "add", "-B", ref.Branch, wt, start}, nil
	})
	if err != nil {
		return core.RepoDir{}, err
	}
	m, err := g.manifest(ctx, wt, ref.Repo)
	if err != nil {
		return core.RepoDir{}, err
	}
	if created {
		for _, cmd := range m.Setup {
			res, err := g.exec.Run(ctx, core.ExecSpec{Command: cmd, Shell: true, Dir: wt})
			if err != nil {
				return core.RepoDir{}, fmt.Errorf("setup %q: %w", cmd, err)
			}
			if res.ExitCode != 0 {
				return core.RepoDir{}, fmt.Errorf("setup %q exited with %d: %s", cmd, res.ExitCode, res.Stdout+res.Stderr)
			}
		}
	}
	return core.RepoDir{Repo: ref.Repo, Branch: ref.Branch, Path: wt, Manifest: m, ReadOnly: ref.ReadOnly}, nil
}

// atBase prepares a detached, read-only checkout of the manifest base.
func (g *Git) atBase(ctx context.Context, wt string, ref core.RepoRef) (core.RepoDir, error) {
	if _, err := g.syncAndAdd(ctx, ref.Repo, wt, func(bare string) ([]string, error) {
		base, err := g.base(ctx, bare, ref.Repo)
		if err != nil {
			return nil, err
		}
		return []string{"worktree", "add", "--detach", wt, "origin/" + base}, nil
	}); err != nil {
		return core.RepoDir{}, err
	}
	m, err := g.manifest(ctx, wt, ref.Repo)
	if err != nil {
		return core.RepoDir{}, err
	}
	return core.RepoDir{Repo: ref.Repo, Path: wt, Manifest: m, ReadOnly: true}, nil
}

// syncAndAdd fetches the bare clone of repo and, when the worktree wt
// does not exist, adds it with the git arguments addArgs returns. Both
// run under the repository's lock: worktrees of parallel instances in
// one repository are added one at a time (git picks the administrative
// name of a worktree without a lock). It reports whether wt was created.
func (g *Git) syncAndAdd(ctx context.Context, repo, wt string, addArgs func(bare string) ([]string, error)) (bool, error) {
	defer g.lockRepo(repo)()
	bare, err := g.sync(ctx, repo)
	if err != nil {
		return false, err
	}
	if _, err := os.Stat(wt); !errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	args, err := addArgs(bare)
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(wt), 0o755); err != nil {
		return false, fmt.Errorf("worktree dir: %w", err)
	}
	if _, err := g.git(ctx, bare, args...); err != nil {
		return false, err
	}
	return true, nil
}

// remove removes a worktree of repo and prunes (under the repository's
// lock: a prune must not see a worktree another instance is adding).
func (g *Git) remove(ctx context.Context, repo, wt string) error {
	defer g.lockRepo(repo)()
	bare := g.barePath(repo)
	if _, err := g.git(ctx, bare, "worktree", "remove", "--force", wt); err != nil {
		return err
	}
	_, err := g.git(ctx, bare, "worktree", "prune")
	return err
}

// lockRepo takes the lock of a repository's bare clone and returns its
// unlock.
func (g *Git) lockRepo(repo string) func() {
	g.mu.Lock()
	m, ok := g.repoMu[repo]
	if !ok {
		m = &sync.Mutex{}
		g.repoMu[repo] = m
	}
	g.mu.Unlock()
	m.Lock()
	return m.Unlock
}

// sync makes sure the bare clone exists and fetches it (under the
// repository's lock, see syncAndAdd). The clone records the remote's
// default branch as origin/HEAD (also in a clone made without it).
func (g *Git) sync(ctx context.Context, repo string) (string, error) {
	bare := g.barePath(repo)
	if _, err := os.Stat(bare); errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(bare), 0o755); err != nil {
			return "", fmt.Errorf("repos dir: %w", err)
		}
		url := strings.ReplaceAll(g.gitURL, "{repo}", repo)
		if _, err := g.git(ctx, "", "clone", "--bare", url, bare); err != nil {
			return "", err
		}
		if _, err := g.git(ctx, bare, "config", "remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*"); err != nil {
			return "", err
		}
		if err := appendExclude(bare); err != nil {
			return "", err
		}
	}
	if _, err := g.git(ctx, bare, "fetch", "--prune", "origin"); err != nil {
		return "", err
	}
	if !g.hasRef(ctx, bare, originHead) {
		if _, err := g.git(ctx, bare, "remote", "set-head", "origin", "--auto"); err != nil {
			return "", err
		}
	}
	return bare, nil
}

// startPoint is the first existing of origin/<branch>, origin/<from> and
// origin/<manifest base>.
func (g *Git) startPoint(ctx context.Context, bare string, ref core.RepoRef) (string, error) {
	for _, b := range []string{ref.Branch, ref.From} {
		if b != "" && g.hasRef(ctx, bare, "refs/remotes/origin/"+b) {
			return "origin/" + b, nil
		}
	}
	base, err := g.base(ctx, bare, ref.Repo)
	if err != nil {
		return "", err
	}
	return "origin/" + base, nil
}

// base is the manifest base of a repository, read on the remote's
// default branch.
func (g *Git) base(ctx context.Context, bare, repo string) (string, error) {
	var src []byte
	if path := originHead + ":" + ManifestFile; g.hasRef(ctx, bare, path) {
		out, err := g.git(ctx, bare, "show", path)
		if err != nil {
			return "", err
		}
		src = []byte(out)
	}
	m, err := g.complete(ctx, repo, src)
	return m.Base, err
}

// defaultBranch is the remote's default branch (origin/HEAD of the bare
// clone, recorded by sync).
func (g *Git) defaultBranch(ctx context.Context, repo string) (string, error) {
	out, err := g.git(ctx, g.barePath(repo), "symbolic-ref", "--short", originHead)
	if err != nil {
		return "", fmt.Errorf("default branch of %s: %w", repo, err)
	}
	return strings.TrimPrefix(strings.TrimSpace(out), "origin/"), nil
}

func (g *Git) hasRef(ctx context.Context, bare, ref string) bool {
	res, err := g.exec.Run(ctx, core.ExecSpec{Command: "git", Args: []string{"-C", bare, "rev-parse", "--verify", "--quiet", ref}})
	return err == nil && res.ExitCode == 0
}

// manifest reads the manifest of a worktree of repo.
func (g *Git) manifest(ctx context.Context, wt, repo string) (core.RepoManifest, error) {
	src, err := os.ReadFile(filepath.Join(wt, ManifestFile))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return core.RepoManifest{}, fmt.Errorf("manifest of %s: %w", repo, err)
	}
	return g.complete(ctx, repo, src)
}

// complete parses a manifest (nil: no manifest file, the empty manifest)
// and fills its defaults: base is the remote's default branch.
func (g *Git) complete(ctx context.Context, repo string, src []byte) (core.RepoManifest, error) {
	var m core.RepoManifest
	if src != nil {
		var err error
		if m, err = g.parse(src); err != nil {
			return core.RepoManifest{}, fmt.Errorf("manifest of %s: %w", repo, err)
		}
	}
	m.Repo = repo
	if m.Base == "" {
		base, err := g.defaultBranch(ctx, repo)
		if err != nil {
			return core.RepoManifest{}, err
		}
		m.Base = base
	}
	return m, nil
}

// git runs git (in dir with -C when set) and fails on a non-zero exit.
func (g *Git) git(ctx context.Context, dir string, args ...string) (string, error) {
	if dir != "" {
		args = append([]string{"-C", dir}, args...)
	}
	res, err := g.exec.Run(ctx, core.ExecSpec{Command: "git", Args: args})
	if err != nil {
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	if res.ExitCode != 0 {
		return "", fmt.Errorf("git %s: exit %d: %s", strings.Join(args, " "), res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	return res.Stdout, nil
}

// lockAll takes the locks of several worktrees in a fixed order (no
// deadlock between jobs with overlapping workspaces).
func (g *Git) lockAll(ctx context.Context, keys []string) (func(), error) {
	sorted := slices.Clone(keys)
	sort.Strings(sorted)
	var releases []func()
	unlock := func() {
		for i := len(releases) - 1; i >= 0; i-- {
			releases[i]()
		}
	}
	for _, k := range sorted {
		r, err := g.lock(ctx, k)
		if err != nil {
			unlock()
			return nil, err
		}
		releases = append(releases, r)
	}
	return unlock, nil
}

// lock takes the per-worktree lock, waiting while another job holds it.
func (g *Git) lock(ctx context.Context, key string) (func(), error) {
	g.mu.Lock()
	ch, ok := g.locks[key]
	if !ok {
		ch = make(chan struct{}, 1)
		g.locks[key] = ch
	}
	g.mu.Unlock()
	select {
	case ch <- struct{}{}:
	case <-ctx.Done():
		return nil, fmt.Errorf("workspace lock: %w", ctx.Err())
	}
	var once sync.Once
	return func() { once.Do(func() { <-ch }) }, nil
}

func (g *Git) instanceDir(instanceID string) string {
	return filepath.Join(g.root, "worktrees", strings.ReplaceAll(instanceID, "/", "__"))
}

func (g *Git) barePath(repo string) string {
	return filepath.Join(g.root, "repos", repo+".git")
}

// safe turns org/repo into org__repo.
func safe(repo string) string { return strings.ReplaceAll(repo, "/", "__") }

func appendExclude(bare string) error {
	path := filepath.Join(bare, "info", "exclude")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("exclude: %w", err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("exclude: %w", err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.WriteString("\n/.orc/\n"); err != nil {
		return fmt.Errorf("exclude: %w", err)
	}
	return nil
}
