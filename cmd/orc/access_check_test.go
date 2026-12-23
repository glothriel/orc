package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidateAccess(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(p, []byte(body), 0o600))
		return p
	}
	cfg := write("orc.yaml", "workflows_dir: d\nplugins:\n  github: { token: env:X, repos: [o/r] }\nproxies:\n  hand: { url: 'https://x.example', prepare: 'req.path = req.path;' }\n")
	workerOK := write("worker-ok.yaml", "id: e\nsandbox: { driver: firecracker, proxies: [{ name: hand }] }\n")
	workerNone := write("worker-none.yaml", "id: e\n")
	wfDir := filepath.Join(dir, "wf")
	require.NoError(t, os.MkdirAll(wfDir, 0o755))
	workflow := func(sandbox, caps string) {
		body := "version: 1\nname: w\nnodes:\n  a:\n    type: agent\n    prompt: x\n" + sandbox + caps + "    on: { done: done, failed: done }\n  done: { type: end }\n"
		require.NoError(t, os.WriteFile(filepath.Join(wfDir, "w.yaml"), []byte(body), 0o600))
	}
	validate := func(args ...string) (int, string) {
		var out, errOut bytes.Buffer
		code := run(append([]string{"orc", "validate"}, append(args, wfDir)...), &out, &errOut)
		return code, errOut.String()
	}

	workflow("    sandbox: { access: { github: { read: [o/r] }, hand: {} } }\n", "    tools: { github.workflow-run-logs: {} }\n")
	code, out := validate("--config", cfg, "--worker", workerOK)
	require.Equal(t, 0, code, out)

	workflow("    sandbox:\n      access:\n        nope: {}\n", "")
	code, out = validate("--config", cfg)
	require.Equal(t, 1, code)
	require.Contains(t, out, "w.yaml:9: sandbox.access.nope: unknown proxy")

	workflow("    sandbox: { access: { github: { push: [{repo: x/y, branch: b}] } } }\n", "")
	code, out = validate("--config", cfg)
	require.Equal(t, 1, code)
	require.Contains(t, out, "sandbox.access.github:")

	workflow("    sandbox: { access: { hand: {} } }\n", "")
	code, _ = validate("--config", cfg)
	require.Equal(t, 0, code)
	code, out = validate("--config", cfg, "--worker", workerNone)
	require.Equal(t, 1, code)
	require.Contains(t, out, "not in sandbox.proxies of worker e")

	workflow("", "    tools: { jira.read: {} }\n")
	code, out = validate("--config", cfg)
	require.Equal(t, 1, code)
	require.Contains(t, out, `plugin "jira" is not configured`)
}
