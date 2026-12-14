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

	"orc/internal/core"
	"orc/internal/worker/handlers"
)

func tagGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)
	return strings.TrimSpace(string(out))
}

type tagFixture struct {
	bare, clone string
	ws          core.WorkspaceDir
	sbs         *fakeSandboxes
}

// newTagFixture has a bare remote with main and a clone on branch work.
func newTagFixture(t *testing.T) *tagFixture {
	t.Helper()
	for _, k := range []string{"GIT_AUTHOR", "GIT_COMMITTER"} {
		t.Setenv(k+"_NAME", "t")
		t.Setenv(k+"_EMAIL", "t@t")
	}
	root := t.TempDir()
	bare := filepath.Join(root, "remote.git")
	tagGit(t, root, "init", "-q", "--bare", "-b", "main", bare)
	clone := filepath.Join(root, "clone")
	tagGit(t, root, "clone", "-q", bare, clone)
	tagGit(t, clone, "checkout", "-q", "-b", "main")
	require.NoError(t, os.WriteFile(filepath.Join(clone, "a.txt"), []byte("a\n"), 0o644))
	tagGit(t, clone, "add", "-A")
	tagGit(t, clone, "commit", "-q", "-m", "init")
	tagGit(t, clone, "push", "-q", "origin", "main")
	tagGit(t, clone, "checkout", "-q", "-b", "work")
	return &tagFixture{bare: bare, clone: clone, sbs: newFakeSandboxes(), ws: core.WorkspaceDir{
		Path:  clone,
		Repos: []core.RepoDir{{Repo: "org/api", Branch: "work", Path: clone, Manifest: core.RepoManifest{Base: "main"}}},
	}}
}

func (f *tagFixture) tag(t *testing.T, params string) core.JobResult {
	t.Helper()
	res, err := handlers.NewTag(f.sbs, handlers.Base{GitProxy: "git"}).Handle(context.Background(), core.Job{ID: "inst/1/n/1", WorkflowRunID: "inst/1", Params: json.RawMessage(params)}, f.ws, nil)
	require.NoError(t, err)
	return res
}

// mergeOnRemote commits on main of the remote after the workspace was set up.
func (f *tagFixture) mergeOnRemote(t *testing.T) string {
	t.Helper()
	other := filepath.Join(t.TempDir(), "o")
	tagGit(t, filepath.Dir(other), "clone", "-q", f.bare, other)
	require.NoError(t, os.WriteFile(filepath.Join(other, "b.txt"), []byte("b\n"), 0o644))
	tagGit(t, other, "add", "-A")
	tagGit(t, other, "commit", "-q", "-m", "merged")
	tagGit(t, other, "push", "-q", "origin", "HEAD:main")
	return tagGit(t, other, "rev-parse", "HEAD")
}

func TestTagDefaultTargetIsFetchedBaseHead(t *testing.T) {
	f := newTagFixture(t)
	head := tagGit(t, f.clone, "rev-parse", "HEAD")
	merged := f.mergeOnRemote(t) // exists only after the fetch
	res := f.tag(t, `{"name":"v1.0.0"}`)
	require.Equal(t, core.JobOK, res.Status, res.Error)
	require.Equal(t, "done", res.Port)
	require.Equal(t, map[string]any{"name": "v1.0.0", "sha": merged, "repo": "org/api"}, res.Output)
	require.Equal(t, merged, tagGit(t, f.bare, "rev-parse", "v1.0.0^{commit}"))
	require.Equal(t, "commit", tagGit(t, f.bare, "cat-file", "-t", "v1.0.0"), "lightweight")
	require.Equal(t, head, tagGit(t, f.clone, "rev-parse", "HEAD"), "the workspace's branch is untouched")
	require.Equal(t, "work", tagGit(t, f.clone, "rev-parse", "--abbrev-ref", "HEAD"))
	require.Empty(t, tagGit(t, f.clone, "status", "--porcelain"))
	require.Len(t, f.sbs.execs, 1)
	require.Contains(t, f.sbs.execs[0], "{org/api  v1.0.0}")
	require.NotContains(t, f.sbs.execs[0], "work")
}

func TestTagTargets(t *testing.T) {
	f := newTagFixture(t)
	tagGit(t, f.clone, "push", "-q", "origin", "work")
	work := tagGit(t, f.clone, "rev-parse", "HEAD")
	main := tagGit(t, f.clone, "rev-parse", "main")
	// a stale local main is not used: origin/main is
	tagGit(t, f.clone, "branch", "-q", "-f", "main", "HEAD")

	res := f.tag(t, `{"name":"t-branch","target":"work"}`)
	require.Equal(t, core.JobOK, res.Status, res.Error)
	require.Equal(t, work, res.Output["sha"])
	res = f.tag(t, `{"name":"t-main","target":"main"}`)
	require.Equal(t, main, res.Output["sha"], "a branch name is the remote head")
	res = f.tag(t, `{"name":"t-tag","target":"t-main"}`)
	require.Equal(t, main, res.Output["sha"], "a tag")
	res = f.tag(t, `{"name":"t-sha","target":"`+work+`"}`)
	require.Equal(t, work, res.Output["sha"], "a sha")
}

func TestTagAnnotated(t *testing.T) {
	f := newTagFixture(t)
	res := f.tag(t, `{"name":"v2","message":"Release 2"}`)
	require.Equal(t, core.JobOK, res.Status, res.Error)
	require.Equal(t, "tag", tagGit(t, f.bare, "cat-file", "-t", "v2"))
	require.Contains(t, tagGit(t, f.bare, "cat-file", "-p", "v2"), "Release 2")
}

func TestTagFailures(t *testing.T) {
	f := newTagFixture(t)
	require.Equal(t, core.JobOK, f.tag(t, `{"name":"v1"}`).Status)
	tagGit(t, f.clone, "tag", "-d", "v1") // fetch brings it back; either check refuses it
	tagGit(t, f.clone, "tag", "local-only")
	for name, tt := range map[string]struct{ params, want string }{
		"invalid name":  {`{"name":"bad name"}`, "not a valid tag name"},
		"dash name":     {`{"name":"-x"}`, "not a valid tag name"},
		"empty name":    {`{"name":""}`, "empty"},
		"no target":     {`{"name":"v3","target":"nope"}`, "does not resolve"},
		"remote exists": {`{"name":"v1"}`, `"v1" already exists`},
		"local exists":  {`{"name":"local-only"}`, "already exists"},
	} {
		t.Run(name, func(t *testing.T) {
			res := f.tag(t, tt.params)
			require.Equal(t, core.JobFailed, res.Status)
			require.Equal(t, "failed", res.Port)
			require.Contains(t, res.Error, tt.want)
		})
	}
}

func TestTagRefusedPushDeletesLocalTag(t *testing.T) {
	f := newTagFixture(t)
	hook := filepath.Join(f.bare, "hooks", "pre-receive")
	require.NoError(t, os.WriteFile(hook, []byte("#!/bin/sh\necho 'tag protected' >&2\nexit 1\n"), 0o755))
	res := f.tag(t, `{"name":"v9"}`)
	require.Equal(t, core.JobFailed, res.Status)
	require.Equal(t, "failed", res.Port)
	require.Contains(t, res.Error, "push tag")
	require.Empty(t, tagGit(t, f.clone, "tag", "--list"), "no tag is left in the workspace")
}
