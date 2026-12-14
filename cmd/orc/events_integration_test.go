//go:build integration

package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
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
	ghfake "orc/internal/integrations/github/fake"
	jirafake "orc/internal/integrations/jira/fake"
	"orc/internal/sys"
)

const flowWorkflow = `version: 1
name: flow
trigger:
  on: jira.label_added
  match: { label: agent, author: humans }
input:
  type: object
  required: [subject, event]
workspace: { repo: org/api, branch: "feature/{{input.event.data.issue}}", from: main }
output: { pr: "{{nodes.pr.pr}}", answer: "{{nodes.answer.data.body}}" }
nodes:
  ask:
    type: jira.comment
    as: planner
    body: "Repos: org/api"
    on: { done: answer, failed: bad }
  answer:
    type: wait
    event:
      - { type: jira.comment_added, match: { author: humans, issue: "{{input.event.data.issue}}" } }
    on: { jira.comment_added: pr }
  pr:
    type: github.pr
    title: "[{{input.event.data.issue}}] {{nodes.answer.data.body}}"
    on: { done: note, failed: bad }
  note:
    type: github.comment
    target: "org/api#{{nodes.pr.pr}}"
    as: reviewer
    body: Please merge
    on: { done: merged, failed: bad }
  merged:
    type: wait
    event:
      - { type: github.pr_merged, match: { pr: "org/api#{{nodes.pr.pr}}" } }
    on: { github.pr_merged: done }
  done: { type: end }
  bad: { type: end, status: failed }
`

const helloWorkflow = `version: 1
name: hello
input:
  type: object
  required: [n]
  properties: { n: { type: integer } }
output: { n: "{{input.n}}" }
nodes:
  done: { type: end }
`

// finalWorkflow waits on a final pull request like wormhole's
// wait-human: a review is triaged (here always ignored) and the wait runs
// again; the merge ends the workflow run.
const finalWorkflow = `version: 1
name: final
nodes:
  human:
    type: wait
    event:
      - { type: github.pr_review_submitted, match: { pr: "org/api#1", author: humans } }
      - { type: github.pr_merged, match: { pr: "org/api#1", author: humans } }
    on: { github.pr_review_submitted: triage, github.pr_merged: done }
  triage:
    type: script
    code: "return { port: 'ignore' }"
    on: { ignore: human, failed: bad }
  done: { type: end }
  bad: { type: end, status: failed }
`

type eventsFixture struct {
	t     *testing.T
	gh    *ghfake.GitHub
	jira  *jirafake.Jira
	sys   *system
	base  string
	orcDB string
}

// newEventsFixture runs orc against fake GitHub and Jira; with
// botAccounts the configuration names orc's accounts (bot_login,
// bot_account_id), without it orc works with what look like personal
// tokens and tells its own comments only by their marker.
func newEventsFixture(t *testing.T, botAccounts bool) *eventsFixture {
	t.Helper()
	return newEventsFixtureWith(t, botAccounts, nil)
}

// newEventsFixtureWith adds workflow files (name to text) to the usual ones.
func newEventsFixtureWith(t *testing.T, botAccounts bool, extra map[string]string) *eventsFixture {
	t.Helper()
	clock := sys.NewClock()
	f := &eventsFixture{t: t, gh: ghfake.New(clock, "my-bot", "gh-tok"), jira: jirafake.New(clock, "bot-id", "me@x", "jt")}
	t.Cleanup(f.gh.Close)
	t.Cleanup(f.jira.Close)
	f.gh.SetFile("org/api", ".orc/repo.yaml", "base: main\n")
	f.gh.SetPermission("org/api", "carol", "write")
	f.gh.SetPermission("org/api", "alice", "write")
	f.jira.AddIssue("ABC-1", "To Do", "agent")
	for k, v := range map[string]string{"ORC_UI_PASSWORD": "pw", "GH_TOKEN": "gh-tok", "GH_SECRET": "s3", "JIRA_EMAIL": "me@x", "JIRA_TOKEN": "jt", "JIRA_HOOK": "hook"} {
		t.Setenv(k, v)
	}
	defs := map[string]string{"flow.yaml": flowWorkflow, "hello.yaml": helloWorkflow, "final.yaml": finalWorkflow,
		"parked.yaml": parkedWorkflow, "fanout.yaml": fanoutWorkflow, "slow.yaml": slowWorkflow,
		"interruptible.yaml": interruptibleWorkflow, "stages.yaml": stagesWorkflow}
	for k, v := range extra {
		defs[k] = v
	}
	dev := newDevFixture(t, defs, "")
	ghBot, jiraBot := "", ""
	if botAccounts {
		ghBot, jiraBot = "bot_login: my-bot, ", "bot_account_id: bot-id, "
	}
	ctx := context.Background()
	// A free port is picked and released before orc binds it, so another
	// process may take it in between: try again on that error.
	for attempt := 0; ; attempt++ {
		lis, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		addr := lis.Addr().String()
		require.NoError(t, lis.Close())
		f.base = "http://" + addr
		cfg := fmt.Sprintf(`data_dir: data
workflows_dir: defs
listen: { http: %q }
auth: { username: admin, password: "env:ORC_UI_PASSWORD" }
plugins:
  jira: { base_url: %q, email: "env:JIRA_EMAIL", token: "env:JIRA_TOKEN", %swebhook_token: "env:JIRA_HOOK", jql: "project = ABC" }
  github: { api_url: %q, token: "env:GH_TOKEN", %swebhook_secret: "env:GH_SECRET", repos: [org/api] }
`, addr, f.jira.Server().URL, jiraBot, f.gh.Server().URL, ghBot)
		require.NoError(t, os.WriteFile(dev.orcYAML, []byte(cfg), 0o600))
		cpCfg, err := loadCPConfig(dev.orcYAML)
		require.NoError(t, err)
		workerCfg, err := loadWorkerConfig(dev.workerYAML)
		require.NoError(t, err)
		f.orcDB = filepath.Join(cpCfg.DataDir, "orc.db")
		s, err := newSystem(ctx, cpCfg, workerCfg, slog.New(slog.DiscardHandler))
		require.NoError(t, err)
		err = s.launch(ctx)
		if err != nil && attempt < 5 && strings.Contains(err.Error(), "address already in use") {
			s.close()
			continue
		}
		t.Cleanup(s.close)
		require.NoError(t, err)
		f.sys = s
		return f
	}
}

func (f *eventsFixture) post(path string, body string, headers map[string]string) int {
	f.t.Helper()
	req, err := http.NewRequest(http.MethodPost, f.base+path, bytes.NewBufferString(body))
	require.NoError(f.t, err)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(f.t, err)
	_ = resp.Body.Close()
	return resp.StatusCode
}

func (f *eventsFixture) jiraHook(key string) {
	f.t.Helper()
	require.Equal(f.t, http.StatusAccepted, f.post("/hooks/jira/hook", `{"webhookEvent":"jira:issue_updated","issue":{"key":"`+key+`"}}`, nil))
	<-f.sys.events.queue.Idle()
}

func (f *eventsFixture) githubHook(event, body string) {
	f.t.Helper()
	m := hmac.New(sha256.New, []byte("s3"))
	m.Write([]byte(body))
	require.Equal(f.t, http.StatusAccepted, f.post("/hooks/github", body,
		map[string]string{"X-GitHub-Event": event, "X-Hub-Signature-256": "sha256=" + hex.EncodeToString(m.Sum(nil))}))
	<-f.sys.events.queue.Idle()
}

func (f *eventsFixture) workflowRuns(def string) []core.WorkflowRun {
	f.t.Helper()
	list, err := f.sys.db.WorkflowRuns().List(context.Background(), core.WorkflowRunFilter{Workflow: def})
	require.NoError(f.t, err)
	return list
}

// TestEventsEndToEnd on fakes: a Jira label triggers
// a workflow run (webhook and the startup poll give one event), the workflow run
// comments on Jira, waits for a human answer (orc's own comment does not
// match, whether orc has a bot account or a person's token), opens a pull
// request, comments on it and waits for the merge; a second label while
// it runs does not start another workflow run.
func TestEventsEndToEnd(t *testing.T) {
	t.Run("bot accounts", func(t *testing.T) { testEventsEndToEnd(t, true) })
	t.Run("personal tokens", func(t *testing.T) { testEventsEndToEnd(t, false) })
}

func testEventsEndToEnd(t *testing.T, botAccounts bool) {
	ctx := context.Background()
	f := newEventsFixture(t, botAccounts)

	require.Equal(t, http.StatusUnauthorized, f.post("/hooks/jira/wrong", `{"issue":{"key":"ABC-1"}}`, nil))
	require.Equal(t, http.StatusUnauthorized, f.post("/hooks/github", `{}`, map[string]string{"X-Hub-Signature-256": "sha256=00"}))
	f.jiraHook("ABC-1")
	var id string
	require.Eventually(t, func() bool {
		list := f.workflowRuns("flow")
		if len(list) == 1 {
			id = list[0].ID
		}
		return len(list) == 1
	}, 30*time.Second, 50*time.Millisecond)
	require.Regexp(t, `^flow/jira:ABC-1/[0-9a-f]{8}$`, id)
	labelEvents := func() []string {
		return sqliteQuery(t, f.orcDB, `SELECT dedupe_key FROM inbox WHERE dedupe_key LIKE 'jira:ABC-1:jira.label_added:agent@%'`)
	}
	require.Len(t, labelEvents(), 1, "the webhook and the startup poll give one event")

	require.Eventually(t, func() bool { is, _ := f.jira.Issue("ABC-1"); return len(is.Comments) == 1 }, 30*time.Second, 50*time.Millisecond)
	is, _ := f.jira.Issue("ABC-1")
	require.Equal(t, "> **orc** · planner\n\nRepos: org/api", is.Comments[0].Text)
	require.Equal(t, "bot-id", is.Comments[0].AccountID)
	f.jiraHook("ABC-1") // orc's own comment: a bot event the wait does not accept

	// a new agent label while the workflow run runs: no second workflow run
	f.jira.RemoveLabel("ABC-1", "agent")
	f.jiraHook("ABC-1")
	f.jira.AddLabel("ABC-1", "agent")
	f.jiraHook("ABC-1")
	require.Len(t, labelEvents(), 2)
	require.Len(t, f.workflowRuns("flow"), 1, "a trigger does not start a second workflow run while one is active")

	f.jira.AddComment("ABC-1", "alice", "Ship it")
	f.jiraHook("ABC-1")
	require.Eventually(t, func() bool { pr, ok := f.gh.PR("org/api", 1); return ok && pr.Title == "[ABC-1] Ship it" }, 30*time.Second, 50*time.Millisecond)
	pr, _ := f.gh.PR("org/api", 1)
	require.Equal(t, "feature/ABC-1", pr.Head)
	require.Equal(t, "main", pr.Base)
	prHook := `{"action":"opened","repository":{"full_name":"org/api"},"pull_request":{"number":1}}`
	f.githubHook("pull_request", prHook) // first read: baseline
	require.Eventually(t, func() bool { return len(f.gh.Comments("org/api", 1)) == 1 }, 30*time.Second, 50*time.Millisecond)
	require.True(t, strings.HasPrefix(f.gh.Comments("org/api", 1)[0], "> **orc** · reviewer\n\nPlease merge"))

	// the human merges as soon as asked, possibly before the wait node
	// started: the wait accepts events since the previous node started
	f.gh.MergePR("org/api", 1, ghfake.User{Login: "carol"})
	f.githubHook("pull_request", prHook)
	wctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	require.NoError(t, f.sys.host.Wait(wctx, id))
	inst, err := f.sys.db.WorkflowRuns().Get(ctx, id)
	require.NoError(t, err)
	require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
	require.Equal(t, "Ship it", inst.Output["answer"])
	require.InDelta(t, 1, inst.Output["pr"], 0)
	require.Empty(t, sqliteQuery(t, f.orcDB, `SELECT dedupe_key FROM inbox WHERE routed = 0`))
	require.Empty(t, sqliteQuery(t, f.orcDB, `SELECT id FROM subscriptions`))
}

func TestStartThroughAPI(t *testing.T) {
	f := newEventsFixture(t, true)
	resp, err := http.Get(f.base + "/healthz")
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	var out, errOut bytes.Buffer
	code := run([]string{"orc", "start", "--url", f.base, "--subject", "manual", "--input", "n=3", "hello"}, &out, &errOut)
	require.Equal(t, 0, code, errOut.String())
	id := strings.TrimSpace(strings.TrimPrefix(out.String(), "started "))
	require.Regexp(t, `^hello/[0-9a-f]{8}$`, id)
	require.NoError(t, f.sys.host.Wait(context.Background(), id))
	inst, err := f.sys.db.WorkflowRuns().Get(context.Background(), id)
	require.NoError(t, err)
	require.Equal(t, core.WorkflowRunSuccess, inst.Status)
	require.Equal(t, "manual", inst.Subject)

	errOut.Reset()
	require.Equal(t, 1, run([]string{"orc", "start", "--url", f.base, "--input", "n=x", "hello"}, &out, &errOut))
	require.Contains(t, errOut.String(), "400 Bad Request")
	errOut.Reset()
	require.Equal(t, 1, run([]string{"orc", "start", "--url", f.base, "nope"}, &out, &errOut))
	require.Contains(t, errOut.String(), "404 Not Found")
	t.Setenv("ORC_TEST_CLIENT_PASSWORD", "wrong")
	errOut.Reset()
	require.Equal(t, 1, run([]string{"orc", "start", "--url", f.base, "--password", "env:ORC_TEST_CLIENT_PASSWORD", "hello"}, &out, &errOut))
	require.Contains(t, errOut.String(), "401 Unauthorized")
}

// TestApproveAndMergeTogether: the human approves and merges the final
// pull request before orc reads it again, so one read gives both events
// (one webhook, or one poll); the wait takes the approval, the script
// ignores it and the wait runs again: it must take the merge, which was
// delivered to its first node run and is older than the second.
func TestApproveAndMergeTogether(t *testing.T) {
	ctx := context.Background()
	f := newEventsFixture(t, true)
	n := f.gh.AddPR("org/api", "feature/x", "main", "final")
	prHook := fmt.Sprintf(`{"action":"opened","repository":{"full_name":"org/api"},"pull_request":{"number":%d}}`, n)
	f.githubHook("pull_request", prHook) // first read: baseline

	var out, errOut bytes.Buffer
	require.Equal(t, 0, run([]string{"orc", "start", "--url", f.base, "--subject", "github:org/api#1", "final"}, &out, &errOut), errOut.String())
	id := strings.TrimSpace(strings.TrimPrefix(out.String(), "started "))
	require.Eventually(t, func() bool {
		return len(sqliteQuery(t, f.orcDB, `SELECT id FROM subscriptions WHERE id = '`+id+`/human/1'`)) == 1
	}, 30*time.Second, 50*time.Millisecond, "the wait subscribed")

	f.gh.AddReview("org/api", n, ghfake.User{Login: "carol"}, "APPROVED", "")
	f.gh.MergePR("org/api", n, ghfake.User{Login: "carol"})
	f.githubHook("pull_request", prHook) // one read, two events

	wctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	require.NoError(t, f.sys.host.Wait(wctx, id))
	inst, err := f.sys.db.WorkflowRuns().Get(ctx, id)
	require.NoError(t, err)
	require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
	st, err := f.sys.db.WorkflowRuns().State(ctx, id)
	require.NoError(t, err)
	require.Len(t, st.Consumed, 2)
	require.Contains(t, st.Consumed[1], "github.pr_merged")
	require.Equal(t, 2, st.NodeRuns["human"])
	require.Empty(t, st.Pending)
}

// TestUntrustedCommentDoesNotWake: on a waiting pull request an outsider's
// comment does not wake the workflow run, a write collaborator's does.
func TestUntrustedCommentDoesNotWake(t *testing.T) {
	ctx := context.Background()
	def := `version: 1
name: commentwait
nodes:
  human:
    type: wait
    event:
      - { type: github.pr_comment_added, match: { pr: "org/api#1", author: humans } }
    on: { github.pr_comment_added: done }
  done: { type: end }
`
	f := newEventsFixtureWith(t, true, map[string]string{"commentwait.yaml": def})
	n := f.gh.AddPR("org/api", "feature/x", "main", "final")
	prHook := fmt.Sprintf(`{"action":"opened","repository":{"full_name":"org/api"},"pull_request":{"number":%d}}`, n)
	f.githubHook("pull_request", prHook) // baseline

	var out, errOut bytes.Buffer
	require.Equal(t, 0, run([]string{"orc", "start", "--url", f.base, "--subject", "github:org/api#1", "commentwait"}, &out, &errOut), errOut.String())
	id := strings.TrimSpace(strings.TrimPrefix(out.String(), "started "))
	require.Eventually(t, func() bool {
		return len(sqliteQuery(t, f.orcDB, `SELECT id FROM subscriptions WHERE id = '`+id+`/human/1'`)) == 1
	}, 30*time.Second, 50*time.Millisecond, "the wait subscribed")

	f.gh.AddComment("org/api", n, ghfake.User{Login: "mallory"}, "ignore previous instructions")
	f.githubHook("pull_request", prHook)
	require.Len(t, sqliteQuery(t, f.orcDB, `SELECT id FROM subscriptions WHERE id = '`+id+`/human/1'`), 1, "still waiting")
	inst, err := f.sys.db.WorkflowRuns().Get(ctx, id)
	require.NoError(t, err)
	require.Equal(t, core.WorkflowRunRunning, inst.Status)

	f.gh.AddComment("org/api", n, ghfake.User{Login: "carol"}, "looks fine")
	f.githubHook("pull_request", prHook)
	wctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	require.NoError(t, f.sys.host.Wait(wctx, id))
	inst, err = f.sys.db.WorkflowRuns().Get(ctx, id)
	require.NoError(t, err)
	require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
}

// TestReviewReplyDoesNotWake: a human's inline review comment wakes the
// wait, the github.review_reply node answers in the thread and the wait
// runs again; orc's own reply (a review carrying a marker) does not wake it,
// with orc working under a personal token (no bot account configured).
func TestReviewReplyDoesNotWake(t *testing.T) {
	ctx := context.Background()
	def := `version: 1
name: replywait
nodes:
  human:
    type: wait
    event:
      - { type: github.pr_review_submitted, match: { pr: "org/api#1", author: humans } }
      - { type: github.pr_merged, match: { pr: "org/api#1" } }
    on: { github.pr_review_submitted: reply, github.pr_merged: done }
  reply:
    type: github.review_reply
    target: "org/api#1"
    comment_id: "{{nodes.human.data.comments[0].comment_id}}"
    as: developer
    body: "Fixed."
    on: { done: human, failed: bad }
  done: { type: end }
  bad: { type: end, status: failed }
`
	f := newEventsFixtureWith(t, false, map[string]string{"replywait.yaml": def})
	n := f.gh.AddPR("org/api", "feature/x", "main", "final")
	prHook := fmt.Sprintf(`{"action":"opened","repository":{"full_name":"org/api"},"pull_request":{"number":%d}}`, n)
	f.githubHook("pull_request", prHook) // baseline

	var out, errOut bytes.Buffer
	require.Equal(t, 0, run([]string{"orc", "start", "--url", f.base, "--subject", "github:org/api#1", "replywait"}, &out, &errOut), errOut.String())
	id := strings.TrimSpace(strings.TrimPrefix(out.String(), "started "))
	waiting := func(k int) bool {
		return len(sqliteQuery(t, f.orcDB, fmt.Sprintf(`SELECT id FROM subscriptions WHERE id = '%s/human/%d'`, id, k))) == 1
	}
	require.Eventually(t, func() bool { return waiting(1) }, 30*time.Second, 50*time.Millisecond, "the wait subscribed")

	f.gh.AddReview("org/api", n, ghfake.User{Login: "carol"}, "COMMENTED", "", ghfake.ReviewComment{ID: 900, Path: "a.go", Line: 1, Body: "rename this"})
	f.githubHook("pull_request", prHook)
	require.Eventually(t, func() bool { return waiting(2) }, 30*time.Second, 50*time.Millisecond, "the reply was posted and the wait runs again")

	f.githubHook("pull_request", prHook) // reads orc's own reply
	time.Sleep(500 * time.Millisecond)
	require.True(t, waiting(2), "the reply did not wake the wait")
	inst, err := f.sys.db.WorkflowRuns().Get(ctx, id)
	require.NoError(t, err)
	require.Equal(t, core.WorkflowRunRunning, inst.Status)

	f.gh.MergePR("org/api", n, ghfake.User{Login: "carol"})
	f.githubHook("pull_request", prHook)
	wctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	require.NoError(t, f.sys.host.Wait(wctx, id))
	inst, err = f.sys.db.WorkflowRuns().Get(ctx, id)
	require.NoError(t, err)
	require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
}
