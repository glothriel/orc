package core_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

// dirExec runs commands on the host in dir.
type dirExec struct{ dir string }

func (d dirExec) Run(ctx context.Context, spec core.ExecSpec) (core.ExecResult, error) {
	cmd := exec.CommandContext(ctx, spec.Command, spec.Args...)
	cmd.Dir = d.dir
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

// failExec cannot run anything.
type failExec struct{}

func (failExec) Run(context.Context, core.ExecSpec) (core.ExecResult, error) {
	return core.ExecResult{}, errors.New("no sandbox")
}

func TestExecFiles(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	ex := dirExec{dir: dir}
	f := filepath.Join(dir, "a", "b", "f.txt")

	_, ok, err := core.ReadFile(ctx, ex, f)
	require.NoError(t, err)
	require.False(t, ok)
	ok, err = core.FileExists(ctx, ex, f)
	require.NoError(t, err)
	require.False(t, ok)

	require.NoError(t, core.WriteFile(ctx, ex, f, "it's $HOME\n", false))
	require.NoError(t, core.WriteFile(ctx, ex, f, "-more", true))
	text, ok, err := core.ReadFile(ctx, ex, f)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "it's $HOME\n-more", text, "content is data, never shell")
	ok, err = core.FileExists(ctx, ex, f)
	require.NoError(t, err)
	require.True(t, ok)

	require.NoError(t, core.MkdirAll(ctx, ex, filepath.Join(dir, "v")))
	link := filepath.Join(dir, "v", "l")
	require.NoError(t, core.Symlink(ctx, ex, filepath.Dir(f), link))
	require.NoError(t, core.Symlink(ctx, ex, "/elsewhere", link), "an existing link stays")
	target, err := os.Readlink(link)
	require.NoError(t, err)
	require.Equal(t, filepath.Dir(f), target)

	wd, err := core.WorkDir(ctx, ex)
	require.NoError(t, err)
	real, err := filepath.EvalSymlinks(dir)
	require.NoError(t, err)
	require.Equal(t, real, wd)

	// failures
	_, _, err = core.ReadFile(ctx, ex, dir)
	require.ErrorContains(t, err, "exit 1")
	require.ErrorContains(t, core.WriteFile(ctx, ex, filepath.Join(f, "under-a-file"), "x", false), "write")
	require.ErrorContains(t, core.MkdirAll(ctx, ex, filepath.Join(f, "d")), "exit 1")
	for _, err := range []error{
		func() error { _, _, err := core.ReadFile(ctx, failExec{}, f); return err }(),
		func() error { _, err := core.FileExists(ctx, failExec{}, f); return err }(),
		core.WriteFile(ctx, failExec{}, f, "x", false),
		func() error { _, err := core.WorkDir(ctx, failExec{}); return err }(),
	} {
		require.ErrorContains(t, err, "no sandbox")
	}
	_, err = core.WorkDir(ctx, dirExec{dir: filepath.Join(dir, "gone")})
	require.Error(t, err)
}
