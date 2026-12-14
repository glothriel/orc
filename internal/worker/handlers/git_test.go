package handlers_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/worker/handlers"
)

// flakyPush fails the first push with stderr and records every git call.
type flakyPush struct {
	stderr string
	pushes int
}

func (f *flakyPush) Run(_ context.Context, spec core.ExecSpec) (core.ExecResult, error) {
	if spec.Command == "test" {
		return core.ExecResult{ExitCode: 1}, nil
	}
	switch spec.Args[0] {
	case "status":
		return core.ExecResult{}, nil
	case "rev-parse":
		if spec.Args[1] == "--git-path" {
			return core.ExecResult{Stdout: "/nonexistent/x"}, nil
		}
		return core.ExecResult{Stdout: "main\n"}, nil
	case "push":
		f.pushes++
		if f.pushes == 1 {
			return core.ExecResult{ExitCode: 128, Stderr: f.stderr}, nil
		}
	}
	return core.ExecResult{}, nil
}

func TestCommitAndPushRetriesTransientPush(t *testing.T) {
	f := &flakyPush{stderr: "fatal: unable to access 'x': The requested URL returned error: 503"}
	_, err := handlers.CommitAndPush(context.Background(), f, "/w", "m", false)
	require.NoError(t, err)
	require.Equal(t, 2, f.pushes)
}

func TestCommitAndPushDoesNotRetryAuthFailure(t *testing.T) {
	f := &flakyPush{stderr: "fatal: Authentication failed for 'x'"}
	_, err := handlers.CommitAndPush(context.Background(), f, "/w", "m", false)
	require.Error(t, err)
	require.Equal(t, 1, f.pushes)
}
