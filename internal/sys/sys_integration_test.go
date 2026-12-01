//go:build integration

package sys_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/sys"
)

func TestExec(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name     string
		spec     core.ExecSpec
		wantCode int
		wantOut  string
		wantErr  bool
	}{
		{name: "ok", spec: core.ExecSpec{Command: "echo", Args: []string{"hi"}}, wantOut: "hi\n"},
		{name: "shell exit code", spec: core.ExecSpec{Command: "echo out; exit 3", Shell: true}, wantCode: 3, wantOut: "out\n"},
		{name: "dir", spec: core.ExecSpec{Command: "pwd", Dir: "/"}, wantOut: "/\n"},
		{name: "env", spec: core.ExecSpec{Command: "echo $X", Shell: true, Env: []string{"X=1"}}, wantOut: "1\n"},
		{name: "missing binary", spec: core.ExecSpec{Command: "/nonexistent/binary"}, wantErr: true},
		{name: "timeout", spec: core.ExecSpec{Command: "sleep 10", Shell: true, Timeout: time.Millisecond}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := sys.NewExec().Run(ctx, tt.spec)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.wantCode, res.ExitCode)
			require.Equal(t, tt.wantOut, res.Stdout)
		})
	}
}
