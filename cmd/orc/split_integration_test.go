//go:build integration

package main

import (
	"bytes"
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const edgeHelperEnv = "ORC_EDGE_HELPER_CONFIG"

// TestEdgeProcessHelper is not a test: it runs "orc edge" when the test
// binary is re-executed by TestSeparateProcesses.
func TestEdgeProcessHelper(t *testing.T) {
	cfg := os.Getenv(edgeHelperEnv)
	if cfg == "" {
		t.Skip("helper process only")
	}
	os.Exit(run([]string{"orc", "edge", "--config", cfg, "--debug"}, os.Stdout, os.Stderr))
}

// TestSeparateProcesses runs "orc cp" (in this process) and "orc edge"
// (a separate process) connected over gRPC with a bearer token: the
// git-only definition succeeds, and the finished workflow run's worktree is
// released on the edge.
func TestSeparateProcesses(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := lis.Addr().String()
	require.NoError(t, lis.Close())

	f := newDevFixture(t, map[string]string{"build.yaml": gitOnlyDefinition},
		"cp: { addr: \""+addr+"\", token_env: ORC_TEST_EDGE_TOKEN }\n")
	require.NoError(t, os.WriteFile(f.orcYAML, []byte("data_dir: data\ndefinitions_dir: defs\n"+
		"listen: { grpc: \""+addr+"\" }\nedges: [{ id: laptop, token_env: ORC_TEST_EDGE_TOKEN }]\n"), 0o600))
	t.Setenv("ORC_TEST_EDGE_TOKEN", "s3cret")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var edgeOut bytes.Buffer
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestEdgeProcessHelper$")
	cmd.Env = append(os.Environ(), edgeHelperEnv+"="+f.edgeYAML)
	cmd.Stdout, cmd.Stderr = &edgeOut, &edgeOut
	require.NoError(t, cmd.Start())
	defer func() {
		cancel()
		_ = cmd.Wait()
		if t.Failed() {
			t.Logf("edge output:\n%s", edgeOut.String())
		}
	}()

	var out, errOut bytes.Buffer
	code := run([]string{"orc", "cp", "--config", f.orcYAML, "--start", "build", "--input", "issue=ABC-2", "--exit", "--debug"}, &out, &errOut)
	require.Equal(t, 0, code, "stdout:\n%s\nstderr:\n%s", out.String(), errOut.String())
	require.Contains(t, out.String(), " success ")
	require.Equal(t, "hello", gitRun(t, f.bare, "show", "bot/ABC-2:hello.txt"))

	// workspace.release was sent when the workflow run ended; the edge
	// destroys the workflow run's sandbox with its worktrees.
	sandboxes := filepath.Join(f.dir, "edge-root", "sandboxes")
	require.Eventually(t, func() bool {
		entries, err := os.ReadDir(sandboxes)
		return err == nil && len(entries) == 0
	}, 30*time.Second, 50*time.Millisecond, "sandboxes left: %s", sandboxes)
}
