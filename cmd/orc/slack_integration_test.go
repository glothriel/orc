//go:build integration

package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	slackfake "orc/internal/integrations/slack/fake"
	"orc/internal/sys"
)

const slackWorkflow = `version: 1
name: slack-hello
trigger:
  on: slack.thread_started
nodes:
  hello:
    type: slack.reply
    as: orchestrator
    body: "On it: {{input.event.data.text}}"
    on: { done: done, failed: done }
  done: { type: end }
`

// TestSlackPingStartsWorkflowRun: a ping of the bot starts a workflow run
// from slack.thread_started, a second ping in the same thread starts none,
// and slack.reply posts into the thread.
func TestSlackPingStartsWorkflowRun(t *testing.T) {
	sl := slackfake.New(sys.NewClock(), "UBOT", "xoxb-1", "sign")
	t.Cleanup(sl.Close)
	sl.AddUser("UBOT", "orc", "")
	sl.AddUser("U1", "alice", "alice@x.com")
	sl.AddChannel("C1", "general")
	t.Setenv("ORC_UI_PASSWORD", "pw")
	t.Setenv("SLACK_TOK", "xoxb-1")
	t.Setenv("SLACK_SIGN", "sign")
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := lis.Addr().String()
	require.NoError(t, lis.Close())

	dev := newDevFixture(t, map[string]string{"slack-hello.yaml": slackWorkflow}, "")
	cfg := fmt.Sprintf(`data_dir: data
workflows_dir: defs
listen: { http: %q }
auth: { username: admin, password: "env:ORC_UI_PASSWORD" }
plugins: { slack: { api_url: %q, bot_token: "env:SLACK_TOK", signing_secret: "env:SLACK_SIGN", channels: [C1] } }
`, addr, sl.Server().URL)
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
	sl.SetWebhook("http://" + addr + "/hooks/slack")

	runs := func() []core.WorkflowRun {
		list, err := s.db.WorkflowRuns().List(ctx, core.WorkflowRunFilter{Workflow: "slack-hello"})
		require.NoError(t, err)
		return list
	}
	root := sl.Post("C1", "U1", "<@UBOT> hello", "")
	require.NotEmpty(t, root)
	require.Eventually(t, func() bool { return len(runs()) == 1 }, 30*time.Second, 50*time.Millisecond)
	require.Eventually(t, func() bool {
		th, _ := sl.Thread("C1", root)
		return len(th) == 2
	}, 30*time.Second, 50*time.Millisecond)
	th, _ := sl.Thread("C1", root)
	require.Equal(t, "UBOT", th[1].User)
	require.Contains(t, th[1].Text, "On it: <@UBOT> hello")

	sl.Post("C1", "U1", "<@UBOT> again", root)
	<-s.events.queue.Idle()
	time.Sleep(500 * time.Millisecond)
	<-s.events.queue.Idle()
	require.Len(t, runs(), 1, "a second ping in the thread starts no workflow run")
}
