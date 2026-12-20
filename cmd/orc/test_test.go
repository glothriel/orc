package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOrcTest(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantOut    []string
		wantErrOut []string
	}{
		{"pass with a plugin node", []string{"test", "testdata/tests/pass"}, 0,
			[]string{"notify > comments after the build", "1 passed, 0 failed"}, nil},
		{"pass by file", []string{"test", "testdata/tests/pass/notify.test.js"}, 0, []string{"1 passed, 0 failed"}, nil},
		{"fail", []string{"test", "testdata/tests/fail"}, 1,
			[]string{"FAIL ", "ok   ", "1 passed, 2 failed"}, []string{"tests failed: 2 failed"}},
		{"no path", []string{"test"}, 1, nil, []string{"expected at least one <file|dir> argument"}},
		{"missing path", []string{"test", "testdata/tests/nope"}, 1, nil, []string{"testdata/tests/nope"}},
		{"no test file", []string{"test", "testdata/tests/empty"}, 1, nil, []string{"no .test.js file"}},
		{"validate ignores js", []string{"validate", "testdata/tests/pass"}, 0, []string{"ok notify "}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			code := run(append([]string{"orc"}, tt.args...), &out, &errOut)
			require.Equal(t, tt.wantCode, code, out.String()+errOut.String())
			for _, w := range tt.wantOut {
				require.Contains(t, out.String(), w)
			}
			for _, w := range tt.wantErrOut {
				require.Contains(t, errOut.String(), w)
			}
		})
	}
}

func TestOrcTestConfig(t *testing.T) {
	plugin := "export const nodes = {ping: {params: {type: \"object\", additionalProperties: false, properties: {}}, ports: [\"pong\"], async run() { return {port: \"pong\"}; }}};"
	cfg := writeScriptConfig(t, map[string]string{"demo.js": plugin}, extConfig(t, map[string]string{"one": nodeExt})+"  demo: {}\n")
	dir := filepath.Join(filepath.Dir(cfg), "tests")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "w.yaml"), []byte(`version: 1
name: w
nodes:
  look: { type: github.issue, on: { found: ping } }
  ping: { type: demo.ping, on: { pong: done } }
  done: { type: end }
`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "w.test.js"), []byte(`describe("w", () => {
  test("runs", () => {
    const r = runWorkflow("w", { fakes: [fake.node("look", { port: "found" }), fake.node("ping", { port: "pong" })] });
    expect(r.status).toBe("success");
  });
});
`), 0o600))
	exec := func(args ...string) (int, string, string) {
		var out, errOut bytes.Buffer
		code := run(append([]string{"orc", "test"}, args...), &out, &errOut)
		return code, out.String(), errOut.String()
	}
	code, out, errOut := exec("--config", cfg, dir)
	require.Equal(t, 0, code, out+errOut)
	require.Contains(t, out, "1 passed, 0 failed")

	code, out, _ = exec(dir)
	require.NotEqual(t, 0, code, out)

	code, out, errOut = exec("--config", filepath.Join(dir, "nope.yaml"), dir)
	require.Equal(t, 1, code)
	require.Contains(t, errOut, "test: ")
	require.NotContains(t, out, "passed")

	bad := writeScriptConfig(t, nil, extConfig(t, map[string]string{"one": "export const nodes = 1;"}))
	code, out, errOut = exec("--config", bad, dir)
	require.Equal(t, 1, code)
	require.Contains(t, errOut, "plugins.github.scripts.one")
	require.NotContains(t, out, "passed")
}
