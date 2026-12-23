// Package workspace implements core.Workspaces with the git CLI inside
// each workflow run's sandbox (core.WorkflowRunSandboxes): the sandbox holds a
// bare clone per repository and the workflow run's worktrees, locked for the
// duration of a job. Nothing of it is on the worker's host but through the
// sandbox's Exec.
package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"
	"sync"

	"orc/internal/core"
	"orc/internal/retry"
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
	sandboxes core.WorkflowRunSandboxes
	gitURL    string
	gitProxy  string
	identity  Identity
	parse     ManifestParser
	mu        sync.Mutex
	locks     map[string]chan struct{}
	repoMu    map[string]*sync.Mutex
	roots     map[string]string
}

var _ core.Workspaces = (*Git)(nil)

// Identity is the author and committer of every commit made in a workspace.
type Identity struct{ Name, Email string }

// New returns a workspace manager in the workflow runs' sandboxes; gitURL is
// a template with {repo} (e.g. https://github.com/{repo}.git, which the
// sandbox's git gateway carries to the control plane); gitProxy is the name of
// the git host proxy the commands are granted.
func New(sandboxes core.WorkflowRunSandboxes, gitURL, gitProxy string, identity Identity, parse ManifestParser) *Git {
	return &Git{sandboxes: sandboxes, gitURL: gitURL, gitProxy: gitProxy, identity: identity, parse: parse,
		locks: map[string]chan struct{}{}, repoMu: map[string]*sync.Mutex{}, roots: map[string]string{}}
}

// inst is the workspace of one workflow run during a call: commands in its
// sandbox, with git read only.
type inst struct {
	g     *Git
	owner string // the sandbox owner: keys the locks of the bare clones
	id    string
	exec  core.Exec
	// root is the sandbox's work directory: repos/ holds the bare
	// clones (shared by the runs of the sandbox), work/<run>/ the files of one
	// workflow run.
	root string
	// access is the job's access, which the manifest's setup runs with.
	access map[string]map[string]any
	// caches are the job's caches; Acquire mounts them (nil for others).
	caches map[string]string
	// multi: the workspace has several repositories, in a view.
	multi bool
	// homeDone: the `~` caches are mounted.
	homeDone bool
}

// open returns the workflow run's workspace; call done at the end of the
// call. repos are the workspace's repositories: the git proxy lets the
// commands fetch them (clones, fetches), as it does for a job of that
// workspace. No plugin setup runs for it; the manifest's setup takes its own
// grant (setupExec).
func (g *Git) open(ctx context.Context, sandboxRunID, workflowRunID string, repos []string) (*inst, func(), error) {
	exec, done, err := g.sandboxes.ExecWithoutPluginSetup(ctx, sandboxRunID, core.JobGrant{Access: map[string]map[string]any{g.gitProxy: {}}, Repos: repos})
	if err != nil {
		return nil, nil, fmt.Errorf("workspace: %w", err)
	}
	g.mu.Lock()
	root, ok := g.roots[sandboxRunID]
	g.mu.Unlock()
	if !ok {
		if root, err = core.WorkDir(ctx, exec); err != nil {
			done()
			return nil, nil, fmt.Errorf("workspace: %w", err)
		}
		g.mu.Lock()
		g.roots[sandboxRunID] = root
		g.mu.Unlock()
	}
	return &inst{g: g, owner: sandboxRunID, id: workflowRunID, exec: exec, root: root}, done, nil
}

// Acquire prepares the workspace of a workflow run and locks it. Every
// repository with a branch is the workflow run's worktree on that branch at
// <workflow run>/<org__repo> (shared by every job of the workflow run in that
// repository); a read-only repository without a branch is a detached
// checkout of the manifest base (by default the remote's default branch)
// at <workflow run>/base/<org__repo>. A snapshot repository (Snapshot, which
// implies ReadOnly) is a detached worktree of the local branch of the bare
// clone, or of the base without a branch, at <workflow run>/snapshot/<org__repo>.
// A single
// repository is the job's working directory itself; several are linked
// into <workflow run>/views/<key>/<org__repo>. Root is that view for
// every size (a single repository's view holds one link).
func (g *Git) Acquire(ctx context.Context, sandboxRunID, workflowRunID string, ref core.WorkspaceRef, access map[string]map[string]any) (core.WorkspaceDir, func(), error) {
	if len(ref.Repos) == 0 {
		return core.WorkspaceDir{}, nil, fmt.Errorf("workspace without repositories")
	}
	for _, r := range ref.Repos {
		if r.Snapshot && !r.ReadOnly {
			return core.WorkspaceDir{}, nil, fmt.Errorf("workspace: %s: a snapshot must be read-only", r.Repo)
		}
	}
	w, done, err := g.open(ctx, sandboxRunID, workflowRunID, repoNames(ref))
	if err != nil {
		return core.WorkspaceDir{}, nil, err
	}
	defer done()
	w.access = access
	w.caches = core.CachesOf(ctx)
	w.multi = len(ref.Repos) > 1
	if len(w.caches) > 0 {
		links := make([]string, len(ref.Repos))
		for i, r := range ref.Repos {
			links[i] = safe(r.Repo)
		}
		if err := checkCaches(w.caches, links, w.multi); err != nil {
			return core.WorkspaceDir{}, nil, fmt.Errorf("workspace: %w", err)
		}
	}
	dir := w.dir()
	paths := make([]string, len(ref.Repos))
	for i, r := range ref.Repos {
		paths[i] = repoPath(dir, r)
	}
	release, err := g.lockAll(ctx, workflowRunID, paths)
	if err != nil {
		return core.WorkspaceDir{}, nil, err
	}
	ws := core.WorkspaceDir{}
	for i, r := range ref.Repos {
		var rd core.RepoDir
		switch {
		case r.Snapshot:
			rd, err = w.snapshot(ctx, paths[i], r)
		case r.Branch != "":
			rd, err = w.onBranch(ctx, paths[i], r)
		default:
			rd, err = w.atBase(ctx, paths[i], r)
		}
		if err != nil {
			release()
			return core.WorkspaceDir{}, nil, err
		}
		ws.Repos = append(ws.Repos, rd)
	}
	view, err := w.linkView(ctx, dir, ws.Repos)
	if err != nil {
		release()
		return core.WorkspaceDir{}, nil, err
	}
	ws.Root = view
	ws.Path = view
	if len(ws.Repos) == 1 {
		ws.Path = ws.Repos[0].Path
	}
	return ws, release, nil
}

// repoPath is where the worktree of a workspace repository lives.
func repoPath(dir string, r core.RepoRef) string {
	if r.Snapshot {
		return path.Join(dir, "snapshot", safe(r.Repo))
	}
	if r.Branch == "" {
		return path.Join(dir, "base", safe(r.Repo))
	}
	return path.Join(dir, safe(r.Repo))
}

// linkView links the repositories of a multi-repository workspace into
// one directory, named after the set of repositories and their paths.
func (w *inst) linkView(ctx context.Context, dir string, repos []core.RepoDir) (string, error) {
	var key []string
	for _, r := range repos {
		key = append(key, safe(r.Repo)+"="+r.Path)
	}
	sort.Strings(key)
	sum := sha256.Sum256([]byte(strings.Join(key, "\n")))
	view := path.Join(dir, "views", hex.EncodeToString(sum[:])[:12])
	if err := core.MkdirAll(ctx, w.exec, view); err != nil {
		return "", fmt.Errorf("workspace view: %w", err)
	}
	for _, r := range repos {
		if err := core.Symlink(ctx, w.exec, r.Path, path.Join(view, safe(r.Repo))); err != nil {
			return "", fmt.Errorf("workspace view: %w", err)
		}
	}
	return view, nil
}

// ChatSnapshot prepares the read-only working directory of a side chat at
// <workflow run>/chats/<key>/<org__repo>, where the key is "<chat id>-<node
// run number>" (a moved chat gets a new snapshot): a detached checkout per repository
// of the workflow run's branch as the run left it (the base for a repository
// without a branch). Chats are only on running workflow runs, whose branches
// are on this worker. It takes no lock of the workflow run's worktrees, and is
// made once and kept for every turn of the chat (a snapshot, not
// refreshed). One repository is the working directory itself.
func (g *Git) ChatSnapshot(ctx context.Context, sandboxRunID, workflowRunID, chatID string, ref core.WorkspaceRef) (core.WorkspaceDir, error) {
	if len(ref.Repos) == 0 {
		return core.WorkspaceDir{}, fmt.Errorf("chat without repositories")
	}
	w, done, err := g.open(ctx, sandboxRunID, workflowRunID, repoNames(ref))
	if err != nil {
		return core.WorkspaceDir{}, err
	}
	defer done()
	dir := path.Join(w.dir(), "chats", safe(chatID))
	release, err := g.lock(ctx, workflowRunID, dir)
	if err != nil {
		return core.WorkspaceDir{}, err
	}
	defer release()
	var ws core.WorkspaceDir
	for _, r := range ref.Repos {
		wt := path.Join(dir, safe(r.Repo))
		rd, err := w.snapshot(ctx, wt, r)
		if err != nil {
			return core.WorkspaceDir{}, err
		}
		ws.Repos = append(ws.Repos, rd)
	}
	ws.Root = dir
	ws.Path = dir
	if len(ws.Repos) == 1 {
		ws.Path = ws.Repos[0].Path
	}
	return ws, nil
}

// Release cleans up after a workflow run. For the owner of the sandbox
// (sandboxRunID == workflowRunID) it forgets the state of the sandbox; its
// files go with the sandbox. For any other run it removes work/<run> in the
// owner's sandbox and prunes the worktree metadata of the bare clones (under
// the owner's repo lock), then drops the run's own locks. It never creates a
// sandbox: a sandbox that is gone or released is nothing to clean.
func (g *Git) Release(ctx context.Context, sandboxRunID, workflowRunID string) error {
	var err error
	if sandboxRunID != workflowRunID {
		err = g.clean(ctx, sandboxRunID, workflowRunID)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	prefix := workflowRunID + "\x00"
	for k := range g.locks {
		if strings.HasPrefix(k, prefix) {
			delete(g.locks, k)
		}
	}
	if sandboxRunID == workflowRunID {
		delete(g.roots, sandboxRunID)
		for k := range g.repoMu {
			if strings.HasPrefix(k, prefix) {
				delete(g.repoMu, k)
			}
		}
	}
	return err
}

// clean removes the files of a non-owner run from the owner's sandbox.
func (g *Git) clean(ctx context.Context, sandboxRunID, workflowRunID string) error {
	w, done, err := g.open(core.WithoutCreate(ctx), sandboxRunID, workflowRunID, nil)
	if errors.Is(err, core.ErrSandboxGone) || errors.Is(err, core.ErrReleased) {
		return nil
	}
	if err != nil {
		return err
	}
	defer done()
	if err := unmountCaches(ctx, w.exec, w.dir()); err != nil {
		return fmt.Errorf("workspace release: %w", err)
	}
	if res, err := w.exec.Run(ctx, core.ExecSpec{Command: "rm", Args: []string{"-rf", w.dir()}}); err != nil {
		return fmt.Errorf("workspace release: %w", err)
	} else if res.ExitCode != 0 {
		return fmt.Errorf("workspace release: rm exit %d: %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	res, err := w.exec.Run(ctx, core.ExecSpec{Command: "find", Args: []string{path.Join(w.root, "repos"), "-mindepth", "2", "-maxdepth", "2", "-name", "*.git", "-type", "d"}})
	if err != nil {
		return fmt.Errorf("workspace release: %w", err)
	}
	if res.ExitCode != 0 {
		return nil // no repos directory: nothing to prune
	}
	reposDir := path.Join(w.root, "repos") + "/"
	var errs []error
	for _, bare := range strings.Fields(res.Stdout) {
		repo := strings.TrimSuffix(strings.TrimPrefix(bare, reposDir), ".git")
		errs = append(errs, w.prune(ctx, repo, bare))
	}
	return errors.Join(errs...)
}

// prune drops the worktree metadata of removed worktrees from a bare clone,
// under the repository's lock of the sandbox.
func (w *inst) prune(ctx context.Context, repo, bare string) error {
	defer w.g.lockRepo(w.owner, repo)()
	_, err := w.git(ctx, bare, "worktree", "prune")
	return err
}

// onBranch prepares the workflow run's worktree of a repository on its
// branch; a new worktree runs the manifest's setup commands.
func (w *inst) onBranch(ctx context.Context, wt string, ref core.RepoRef) (core.RepoDir, error) {
	created, err := w.syncAndAdd(ctx, ref.Repo, wt, func(bare string) ([]string, error) {
		start, err := w.startPoint(ctx, bare, ref)
		if err != nil {
			return nil, err
		}
		return []string{"worktree", "add", "-B", ref.Branch, wt, start}, nil
	})
	if err != nil {
		return core.RepoDir{}, err
	}
	if err := w.mountCaches(ctx, wt, ref); err != nil {
		return core.RepoDir{}, err
	}
	m, err := w.manifest(ctx, wt, ref)
	if err != nil {
		return core.RepoDir{}, err
	}
	if created && len(m.Setup) > 0 {
		if err := w.runSetup(ctx, wt, ref, m.Setup); err != nil {
			return core.RepoDir{}, err
		}
	}
	return core.RepoDir{Repo: ref.Repo, Branch: ref.Branch, Path: wt, Manifest: m, ReadOnly: ref.ReadOnly}, nil
}

// mountCaches mounts the job's `~` and relative caches for the worktree wt of
// ref, on every call: a restart that lost the mounts is repaired by the next
// job. The `~` caches are mounted once, with the first worktree.
func (w *inst) mountCaches(ctx context.Context, wt string, ref core.RepoRef) error {
	if len(w.caches) == 0 {
		return nil
	}
	home := !w.homeDone
	if err := mountCaches(ctx, w.exec, w.caches, wt, safe(ref.Repo), w.multi, home); err != nil {
		return fmt.Errorf("workspace: %w", err)
	}
	w.homeDone = true
	return nil
}

// runSetup runs the manifest's setup commands in the new worktree wt with
// its own grant: the git proxy, the job's access and the plugin setups.
func (w *inst) runSetup(ctx context.Context, wt string, ref core.RepoRef, setup []string) error {
	access := map[string]map[string]any{}
	for name, settings := range w.access {
		if settings == nil {
			settings = map[string]any{}
		}
		access[name] = settings
	}
	if _, ok := access[w.g.gitProxy]; !ok {
		access[w.g.gitProxy] = map[string]any{}
	}
	exec, done, err := w.g.sandboxes.Exec(ctx, w.owner, core.JobGrant{Access: access, Repos: []string{ref.Repo}})
	if err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	defer done()
	for _, cmd := range setup {
		res, err := exec.Run(ctx, core.ExecSpec{Command: cmd, Shell: true, Dir: wt})
		if err != nil {
			return fmt.Errorf("setup %q: %w", cmd, err)
		}
		if res.ExitCode != 0 {
			return fmt.Errorf("setup %q exited with %d: %s", cmd, res.ExitCode, res.Stdout+res.Stderr)
		}
	}
	return nil
}

// snapshot prepares a detached, read-only worktree at wt: of the local branch
// of the bare clone, or of the manifest base without a branch. A branch the
// bare clone lacks is core.ErrNotFound.
func (w *inst) snapshot(ctx context.Context, wt string, ref core.RepoRef) (core.RepoDir, error) {
	if _, err := w.syncAndAdd(ctx, ref.Repo, wt, func(bare string) ([]string, error) {
		if ref.Branch == "" {
			base, err := w.base(ctx, bare, ref)
			if err != nil {
				return nil, err
			}
			return []string{"worktree", "add", "--detach", wt, "origin/" + base}, nil
		}
		if !w.hasRef(ctx, bare, "refs/heads/"+ref.Branch) {
			return nil, fmt.Errorf("%s: branch %s is not on this worker: %w", ref.Repo, ref.Branch, core.ErrNotFound)
		}
		return []string{"worktree", "add", "--detach", wt, ref.Branch}, nil
	}); err != nil {
		return core.RepoDir{}, err
	}
	if err := w.mountCaches(ctx, wt, ref); err != nil {
		return core.RepoDir{}, err
	}
	m, err := w.manifest(ctx, wt, ref)
	if err != nil {
		return core.RepoDir{}, err
	}
	return core.RepoDir{Repo: ref.Repo, Branch: ref.Branch, Path: wt, Manifest: m, ReadOnly: true}, nil
}

// atBase prepares a detached, read-only checkout of the manifest base.
func (w *inst) atBase(ctx context.Context, wt string, ref core.RepoRef) (core.RepoDir, error) {
	if _, err := w.syncAndAdd(ctx, ref.Repo, wt, func(bare string) ([]string, error) {
		base, err := w.base(ctx, bare, ref)
		if err != nil {
			return nil, err
		}
		return []string{"worktree", "add", "--detach", wt, "origin/" + base}, nil
	}); err != nil {
		return core.RepoDir{}, err
	}
	if err := w.mountCaches(ctx, wt, ref); err != nil {
		return core.RepoDir{}, err
	}
	m, err := w.manifest(ctx, wt, ref)
	if err != nil {
		return core.RepoDir{}, err
	}
	return core.RepoDir{Repo: ref.Repo, Path: wt, Manifest: m, ReadOnly: true}, nil
}

// syncAndAdd fetches the bare clone of repo and, when the worktree wt
// does not exist, adds it with the git arguments addArgs returns. Both
// run under the repository's lock: worktrees of parallel workflow runs in
// one repository are added one at a time (git picks the administrative
// name of a worktree without a lock). It reports whether wt was created.
func (w *inst) syncAndAdd(ctx context.Context, repo, wt string, addArgs func(bare string) ([]string, error)) (bool, error) {
	defer w.g.lockRepo(w.owner, repo)()
	bare, err := w.sync(ctx, repo)
	if err != nil {
		return false, err
	}
	if exists, err := core.FileExists(ctx, w.exec, wt); err != nil || exists {
		return false, err
	}
	args, err := addArgs(bare)
	if err != nil {
		return false, err
	}
	if err := core.MkdirAll(ctx, w.exec, path.Dir(wt)); err != nil {
		return false, fmt.Errorf("worktree dir: %w", err)
	}
	if _, err := w.git(ctx, bare, args...); err != nil {
		return false, err
	}
	return true, nil
}

// lockRepo takes the lock of a repository's bare clone in a sandbox and returns its
// unlock.
func (g *Git) lockRepo(sandboxRunID, repo string) func() {
	key := sandboxRunID + "\x00" + repo
	g.mu.Lock()
	m, ok := g.repoMu[key]
	if !ok {
		m = &sync.Mutex{}
		g.repoMu[key] = m
	}
	g.mu.Unlock()
	m.Lock()
	return m.Unlock
}

// sync makes sure the bare clone exists and fetches it (under the
// repository's lock, see syncAndAdd). The clone records the remote's
// default branch as origin/HEAD (also in a clone made without it).
func (w *inst) sync(ctx context.Context, repo string) (string, error) {
	bare := w.barePath(repo)
	exists, err := core.FileExists(ctx, w.exec, bare)
	if err != nil {
		return "", err
	}
	if !exists {
		if err := core.MkdirAll(ctx, w.exec, path.Dir(bare)); err != nil {
			return "", fmt.Errorf("repos dir: %w", err)
		}
		url := strings.ReplaceAll(w.g.gitURL, "{repo}", repo)
		if _, err := w.git(ctx, "", "clone", "--bare", url, bare); err != nil {
			return "", err
		}
		if _, err := w.git(ctx, bare, "config", "remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*"); err != nil {
			return "", err
		}
		if err := core.WriteFile(ctx, w.exec, path.Join(bare, "info", "exclude"), "\n/.orc/\n", true); err != nil {
			return "", fmt.Errorf("exclude: %w", err)
		}
	}
	if _, err := w.git(ctx, bare, "fetch", "--prune", "origin"); err != nil {
		return "", err
	}
	for k, v := range map[string]string{"user.name": w.g.identity.Name, "user.email": w.g.identity.Email} {
		if _, err := w.git(ctx, bare, "config", k, v); err != nil {
			return "", err
		}
	}
	if !w.hasRef(ctx, bare, originHead) {
		if _, err := w.git(ctx, bare, "remote", "set-head", "origin", "--auto"); err != nil {
			return "", err
		}
	}
	return bare, nil
}

// startPoint is the first existing of origin/<branch>, origin/<from> and
// origin/<manifest base>.
func (w *inst) startPoint(ctx context.Context, bare string, ref core.RepoRef) (string, error) {
	for _, b := range []string{ref.Branch, ref.From} {
		if b != "" && w.hasRef(ctx, bare, "refs/remotes/origin/"+b) {
			return "origin/" + b, nil
		}
	}
	base, err := w.base(ctx, bare, ref)
	if err != nil {
		return "", err
	}
	return "origin/" + base, nil
}

// base is the manifest base of a repository: of the shipped manifest,
// else read on the remote's default branch.
func (w *inst) base(ctx context.Context, bare string, ref core.RepoRef) (string, error) {
	repo := ref.Repo
	if ref.Manifest != "" {
		m, err := w.complete(ctx, repo, []byte(ref.Manifest))
		return m.Base, err
	}
	var src []byte
	if obj := originHead + ":" + ManifestFile; w.hasRef(ctx, bare, obj) {
		out, err := w.git(ctx, bare, "show", obj)
		if err != nil {
			return "", err
		}
		src = []byte(out)
	}
	m, err := w.complete(ctx, repo, src)
	return m.Base, err
}

// defaultBranch is the remote's default branch (origin/HEAD of the bare
// clone, recorded by sync).
func (w *inst) defaultBranch(ctx context.Context, repo string) (string, error) {
	out, err := w.git(ctx, w.barePath(repo), "symbolic-ref", "--short", originHead)
	if err != nil {
		return "", fmt.Errorf("default branch of %s: %w", repo, err)
	}
	return strings.TrimPrefix(strings.TrimSpace(out), "origin/"), nil
}

func (w *inst) hasRef(ctx context.Context, bare, ref string) bool {
	res, err := w.exec.Run(ctx, core.ExecSpec{Command: "git", Args: []string{"-C", bare, "rev-parse", "--verify", "--quiet", ref}})
	return err == nil && res.ExitCode == 0
}

// manifest is the manifest shipped in the ref, else the one read in the
// worktree of the repository.
func (w *inst) manifest(ctx context.Context, wt string, ref core.RepoRef) (core.RepoManifest, error) {
	repo := ref.Repo
	if ref.Manifest != "" {
		return w.complete(ctx, repo, []byte(ref.Manifest))
	}
	text, ok, err := core.ReadFile(ctx, w.exec, path.Join(wt, ManifestFile))
	if err != nil {
		return core.RepoManifest{}, fmt.Errorf("manifest of %s: %w", repo, err)
	}
	var src []byte
	if ok {
		src = []byte(text)
	}
	return w.complete(ctx, repo, src)
}

// complete parses a manifest (nil: no manifest file, the empty manifest)
// and fills its defaults: base is the remote's default branch.
func (w *inst) complete(ctx context.Context, repo string, src []byte) (core.RepoManifest, error) {
	var m core.RepoManifest
	if src != nil {
		var err error
		if m, err = w.g.parse(src); err != nil {
			return core.RepoManifest{}, fmt.Errorf("manifest of %s: %w", repo, err)
		}
	}
	m.Repo = repo
	if m.Base == "" {
		base, err := w.defaultBranch(ctx, repo)
		if err != nil {
			return core.RepoManifest{}, err
		}
		m.Base = base
	}
	return m, nil
}

// git runs git (in dir with -C when set) and fails on a non-zero exit.
func (w *inst) git(ctx context.Context, dir string, args ...string) (string, error) {
	if dir != "" {
		args = append([]string{"-C", dir}, args...)
	}
	res, err := retry.RunGit(ctx, w.exec, core.ExecSpec{Command: "git", Args: args})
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
func (g *Git) lockAll(ctx context.Context, workflowRunID string, keys []string) (func(), error) {
	sorted := slices.Clone(keys)
	sort.Strings(sorted)
	var releases []func()
	unlock := func() {
		for i := len(releases) - 1; i >= 0; i-- {
			releases[i]()
		}
	}
	for _, k := range sorted {
		r, err := g.lock(ctx, workflowRunID, k)
		if err != nil {
			unlock()
			return nil, err
		}
		releases = append(releases, r)
	}
	return unlock, nil
}

// lock takes the per-worktree lock, waiting while another job holds it.
func (g *Git) lock(ctx context.Context, workflowRunID, dir string) (func(), error) {
	key := workflowRunID + "\x00" + dir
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

// RunDir is the name of a workflow run's directory under work/: the first
// 12 hex digits of the SHA-256 of the workflow run ID (the ID has `/` and
// `@`). Runs sharing a sandbox never share it.
func RunDir(workflowRunID string) string {
	sum := sha256.Sum256([]byte(workflowRunID))
	return hex.EncodeToString(sum[:])[:12]
}

// dir holds the workflow run's worktrees, base checkouts, views and chat
// snapshots: work/<RunDir>.
func (w *inst) dir() string { return path.Join(w.root, "work", RunDir(w.id)) }

func (w *inst) barePath(repo string) string {
	return path.Join(w.root, "repos", repo+".git")
}

// safe turns org/repo into org__repo.
func safe(repo string) string { return strings.ReplaceAll(repo, "/", "__") }

// repoNames are the repositories of a workspace.
func repoNames(ref core.WorkspaceRef) []string {
	names := make([]string, len(ref.Repos))
	for i, r := range ref.Repos {
		names[i] = r.Repo
	}
	return names
}
