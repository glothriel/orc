package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestValidateWebhookGate: webhook.received is a known event type only with
// plugins.webhook configured, and a bad webhook config is a config error.
func TestValidateWebhookGate(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(p, []byte(body), 0o600))
		return p
	}
	with := write("with.yaml", "workflows_dir: d\nplugins:\n  webhook: { endpoints: [form] }\n")
	without := write("without.yaml", "workflows_dir: d\n")
	wfDir := filepath.Join(dir, "wf")
	require.NoError(t, os.MkdirAll(wfDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(wfDir, "w.yaml"), []byte(`version: 1
name: w
nodes:
  w:
    type: wait
    event:
      - type: webhook.received
        match: { endpoint: form, token: "{{vars.token}}" }
    on: { webhook.received: done }
  done: { type: end }
`), 0o600))
	validate := func(cfg string) (int, string) {
		var out, errOut bytes.Buffer
		code := run([]string{"orc", "validate", "--config", cfg, wfDir}, &out, &errOut)
		return code, errOut.String()
	}
	code, out := validate(with)
	require.Equal(t, 0, code, out)
	code, out = validate(without)
	require.Equal(t, 1, code)
	require.Contains(t, out, `unknown event type "webhook.received"`)

	_, err := loadCPConfig(write("bad.yaml", "workflows_dir: d\nplugins:\n  webhook: { endpoints: [\"a/b\"] }\n"))
	require.ErrorContains(t, err, "plugins.webhook.endpoints")
	_, err = loadCPConfig(with)
	require.NoError(t, err)
}
