//go:build integration

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// gitRun runs git in dir with a fixed identity.
func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)
	return strings.TrimSpace(string(out))
}

// makeRemote creates a bare repository <dir>/<repo>.git whose main branch
// holds files (path -> content).
func makeRemote(t *testing.T, dir, repo string, files map[string]string) string {
	t.Helper()
	return makeRemoteOn(t, dir, repo, "main", files)
}

// makeRemoteOn is makeRemote with files on the default branch branch.
func makeRemoteOn(t *testing.T, dir, repo, branch string, files map[string]string) string {
	t.Helper()
	work := filepath.Join(t.TempDir(), "work")
	require.NoError(t, os.MkdirAll(work, 0o755))
	gitRun(t, work, "init", "-q", "-b", branch)
	writeFiles(t, work, files)
	gitRun(t, work, "add", "-A")
	gitRun(t, work, "commit", "-q", "-m", "init")
	bare := filepath.Join(dir, repo+".git")
	require.NoError(t, os.MkdirAll(filepath.Dir(bare), 0o755))
	gitRun(t, dir, "clone", "-q", "--bare", work, bare)
	return bare
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for p, c := range files {
		full := filepath.Join(dir, p)
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(c), 0o644))
	}
}
