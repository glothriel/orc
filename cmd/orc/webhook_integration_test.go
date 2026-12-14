//go:build integration

package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

const webhookWorkflow = `version: 1
name: webhook-wait
input:
  type: object
  required: [token]
output: { answer: "{{nodes.form.data.answer}}", endpoint: "{{nodes.form.data.endpoint}}" }
nodes:
  form:
    type: wait
    event:
      - { type: webhook.received, match: { endpoint: form, token: "{{input.token}}" } }
    on: { webhook.received: done }
  done: { type: end }
`

// TestWebhookWakesWait: a body with the right token ends the wait and the
// body is event.data; a wrong token is answered 202, leaves the wait
// waiting and stores nothing.
func TestWebhookWakesWait(t *testing.T) {
	t.Setenv("ORC_UI_PASSWORD", "pw")
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := lis.Addr().String()
	require.NoError(t, lis.Close())

	dev := newDevFixture(t, map[string]string{"webhook-wait.yaml": webhookWorkflow}, "")
	cfg := fmt.Sprintf(`data_dir: data
workflows_dir: defs
listen: { http: %q }
auth: { username: admin, password: "env:ORC_UI_PASSWORD" }
plugins: { webhook: { endpoints: [form] } }
`, addr)
	require.NoError(t, os.WriteFile(dev.orcYAML, []byte(cfg), 0o600))
	cpCfg, err := loadCPConfig(dev.orcYAML)
	require.NoError(t, err)
	workerCfg, err := loadWorkerConfig(dev.workerYAML)
	require.NoError(t, err)
	ctx := context.Background()
	s, err := newSystem(ctx, cpCfg, workerCfg, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	t.Cleanup(s.close)
	require.NoError(t, s.launch(ctx))

	post := func(path, body string) int {
		t.Helper()
		resp, err := http.Post("http://"+addr+path, "text/plain", strings.NewReader(body))
		require.NoError(t, err)
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	id, err := s.start(ctx, "webhook-wait", "round-1", map[string]any{"token": "right"})
	require.NoError(t, err)
	status := func() core.WorkflowRunStatus {
		run, err := s.db.WorkflowRuns().Get(ctx, id)
		require.NoError(t, err)
		return run.Status
	}
	orcDB := filepath.Join(cpCfg.DataDir, "orc.db")
	require.Eventually(t, func() bool {
		return len(sqliteQuery(t, orcDB, `SELECT id FROM subscriptions`)) > 0
	}, 30*time.Second, 50*time.Millisecond)

	require.Equal(t, http.StatusAccepted, post("/hooks/webhook/form", `{"token":"wrong","answer":"no"}`))
	require.Equal(t, http.StatusNotFound, post("/hooks/webhook/nope", `{}`))
	<-s.events.queue.Idle()
	time.Sleep(300 * time.Millisecond)
	require.Equal(t, core.WorkflowRunRunning, status(), "a wrong token leaves the wait waiting")
	require.Empty(t, sqliteQuery(t, orcDB, `SELECT dedupe_key FROM inbox WHERE dedupe_key LIKE 'webhook:%'`), "nothing took it, so nothing is stored")

	require.Equal(t, http.StatusAccepted, post("/hooks/webhook/form", `{"token":"right","answer":"yes"}`))
	wctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	require.NoError(t, s.host.Wait(wctx, id))
	run, err := s.db.WorkflowRuns().Get(ctx, id)
	require.NoError(t, err)
	require.Equal(t, core.WorkflowRunSuccess, run.Status, run.Error)
	require.Equal(t, "yes", run.Output["answer"])
	require.Equal(t, "form", run.Output["endpoint"])
}
