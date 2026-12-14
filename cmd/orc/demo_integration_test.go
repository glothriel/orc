//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	ghfake "orc/internal/integrations/github/fake"
	jirafake "orc/internal/integrations/jira/fake"
	slackfake "orc/internal/integrations/slack/fake"
	"orc/internal/sys"
	"orc/internal/transport/inproc"
)

// TestDemoWorkflow runs the shipped demo (examples/demo.yaml,
// examples/demo-task.yaml, examples/dev/scenario.json) in orc dev
// wiring (CP and worker in this process on the in-process transport)
// against the httptest fake GitHub and Jira, fakeagent and local
// repositories.
func TestDemoWorkflow(t *testing.T) {
	for k, v := range map[string]string{"ORC_UI_PASSWORD": "pw", "DEMO_GH_TOKEN": "gh-tok", "DEMO_GH_SECRET": "s3",
		"DEMO_JIRA_EMAIL": "me@x", "DEMO_JIRA_TOKEN": "jt", "DEMO_JIRA_HOOK": "hook",
		"DEMO_SLACK_TOKEN": "xoxb-1", "DEMO_SLACK_SECRET": "slack-secret"} {
		t.Setenv(k, v)
	}
	t.Run("clean", func(t *testing.T) {
		t.Parallel()
		f := newDemoFixture(t, demoOptions{webhooks: true})
		id := f.start()
		f.humanMerge()
		f.requireSuccess(id)
		require.Len(t, f.prompts("Plan the work on DEMO-1: Greeting\nServe a greeting from the API."), 1, "the planner gets the issue text")
	})
	t.Run("cp restart during an agent job", func(t *testing.T) {
		t.Parallel()
		f := newDemoFixture(t, demoOptions{webhooks: true, slowAPI: true})
		id := f.start()
		f.waitPrompt("Implement task api-T1", 1)
		f.stopCP()
		time.Sleep(4 * time.Second) // the agent finishes while the CP is down
		f.startCP()
		f.humanMerge()
		f.requireSuccess(id)
		require.Len(t, f.prompts("Implement task api-T1"), 1, "the worker kept the job and reported its cached result")
	})
	t.Run("worker restart during a job", func(t *testing.T) {
		t.Parallel()
		f := newDemoFixture(t, demoOptions{webhooks: true, slowAPI: true})
		id := f.start()
		f.waitPrompt("Implement task api-T1", 1)
		f.stopWorker()
		f.startWorker()
		f.humanMerge()
		f.requireSuccess(id)
		require.Len(t, f.prompts("Implement task api-T1"), 2, "the CP resent the interrupted job")
	})
	t.Run("webhooks disabled", func(t *testing.T) {
		t.Parallel()
		f := newDemoFixture(t, demoOptions{webhooks: false})
		id := f.start()
		f.humanMerge()
		f.requireSuccess(id)
	})
	t.Run("budget exhausted in web-T1", func(t *testing.T) {
		t.Parallel()
		f := newDemoFixture(t, demoOptions{webhooks: true, failWeb: true})
		id := f.start()
		inst := f.wait(id)
		require.Equal(t, core.WorkflowRunFailed, inst.Status)
		web := f.workflowRun(id + "/tasks/web-T1")
		require.Equal(t, core.WorkflowRunFailed, web.Status)
		require.Equal(t, "exhausted", f.lastRun(web.ID, "fix").Port)
		require.Equal(t, core.WorkflowRunSuccess, f.workflowRun(id+"/tasks/worker-T1").Status)
		require.Equal(t, core.WorkflowRunSuccess, f.workflowRun(id+"/tasks/api-T1").Status)
		require.Len(t, f.prompts("The check of task web-T1 failed"), 2, "two fixes in the budget")
		comments := f.jiraComments()
		require.Len(t, comments, 1)
		require.Contains(t, comments[0], "Failed tasks: web-T1; blocked: none.")
		pr, ok := f.gh.PR("demo/worker", 1)
		require.True(t, ok)
		require.True(t, pr.Merged)
		_, ok = f.gh.PR("demo/web", 1)
		require.False(t, ok, "web-T1 never opened a pull request")
	})
}

type demoOptions struct {
	webhooks bool // the fakes deliver webhooks; else the pollers find every change
	slowAPI  bool // the first api-T1 developer turn sleeps 3 s
	failWeb  bool // the validate check of demo/web never passes
}

type demoFixture struct {
	t         *testing.T
	ctx       context.Context //nolint:containedctx // test lifetime
	dir       string
	gh        *ghfake.GitHub
	jira      *jirafake.Jira
	slack     *slackfake.Slack
	hub       *inproc.Hub
	cpCfg     cpConfig
	workerCfg workerConfig
	logger    *slog.Logger
	scenario  string
	remotes   string
	humanPR   int

	mu         sync.Mutex
	cp, worker *system
}

const demoRepos = "demo/api, demo/web, demo/worker"

func newDemoFixture(t *testing.T, opts demoOptions) *demoFixture {
	t.Helper()
	f := newFlowFixture(t)
	for _, repo := range strings.Split(demoRepos, ", ") {
		validate := "grep -qx ready CHANGES.md"
		if opts.failWeb && repo == "demo/web" {
			validate = "test -f NEVER"
		}
		manifest := fmt.Sprintf("description: %s\nbase: main\nvalidate: [%s]\n", repo, validate)
		makeRemote(t, f.remotes, repo, map[string]string{".orc/repo.yaml": manifest, "README.md": repo + "\n"})
		f.gh.SetFile(repo, ".orc/repo.yaml", manifest)
		f.gh.SetPermission(repo, "alice", "write")
	}
	f.scenario = demoScenario(t, f.dir, opts.slowAPI)

	examples := demoExamples(t)
	f.configure(examples, demoRepos, "project = DEMO", opts.webhooks)
	return f
}

// newFlowFixture returns a fixture with the fake GitHub and Jira, a log
// file (its tail is printed when the test fails) and a directory for
// remotes; the caller creates the repositories, the scenario and calls
// configure.
func newFlowFixture(t *testing.T) *demoFixture {
	t.Helper()
	clock := sys.NewClock()
	dir := t.TempDir()
	f := &demoFixture{t: t, ctx: context.Background(), dir: dir, hub: inproc.NewHub(),
		gh: ghfake.New(clock, "orc-bot", "gh-tok"), jira: jirafake.New(clock, "orc-bot", "me@x", "jt"),
		slack:   slackfake.New(clock, "UBOT", "xoxb-1", "slack-secret"),
		remotes: filepath.Join(dir, "remotes")}

	logFile, err := os.Create(filepath.Join(dir, "orc.log"))
	require.NoError(t, err)
	f.logger = slog.New(slog.NewTextHandler(logFile, &slog.HandlerOptions{Level: slog.LevelDebug}))
	t.Cleanup(func() {
		f.stopWorker()
		f.stopCP()
		f.gh.Close()
		f.jira.Close()
		f.slack.Close()
		_ = logFile.Close()
		if t.Failed() {
			b, _ := os.ReadFile(logFile.Name())
			lines := strings.Split(string(b), "\n")
			t.Logf("orc log (last 150 lines):\n%s", strings.Join(lines[max(0, len(lines)-150):], "\n"))
		}
	})

	return f
}

// configure writes orc.yaml (workflows dir defs, a free HTTP port, the
// fakes) and worker.yaml (repos from f.remotes, fakeagent with f.scenario),
// loads both and connects the fakes' webhooks when webhooks is set.
func (f *demoFixture) configure(defs, repos, jql string, webhooks bool) {
	t := f.t
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := lis.Addr().String()
	require.NoError(t, lis.Close())
	poll := "1h" // webhooks drive the run; pollers only poll at start
	if !webhooks {
		poll = "300ms"
	}
	orcYAML := filepath.Join(f.dir, "orc.yaml")
	require.NoError(t, os.WriteFile(orcYAML, []byte(fmt.Sprintf(`data_dir: data
workflows_dir: %s
listen: { http: %q }
auth: { username: admin, password: "env:ORC_UI_PASSWORD" }
plugins:
  jira: { base_url: %q, email: "env:DEMO_JIRA_EMAIL", token: "env:DEMO_JIRA_TOKEN", bot_account_id: orc-bot, webhook_token: "env:DEMO_JIRA_HOOK", jql: %q, poll_interval: %s }
  github: { api_url: %q, token: "env:DEMO_GH_TOKEN", bot_login: orc-bot, webhook_secret: "env:DEMO_GH_SECRET", repos: [%s], poll_interval: %s }
  slack: { api_url: %q, bot_token: "env:DEMO_SLACK_TOKEN", signing_secret: "env:DEMO_SLACK_SECRET" }
`, defs, addr, f.jira.Server().URL, jql, poll, f.gh.Server().URL, repos, poll, f.slack.Server().URL)), 0o600))
	workerYAML := filepath.Join(f.dir, "worker.yaml")
	require.NoError(t, os.WriteFile(workerYAML, []byte(fmt.Sprintf(`id: laptop
root: worker-root
max_jobs: 4
git_url: "file://%s/{repo}.git"
repos: [%s]
agents:
  claude: { command: %s, args: [--scenario, %s] }
`, f.remotes, repos, bin("fakeagent"), f.scenario)), 0o600))
	f.cpCfg, err = loadCPConfig(orcYAML)
	require.NoError(t, err)
	f.workerCfg, err = loadWorkerConfig(workerYAML)
	require.NoError(t, err)

	if webhooks {
		f.gh.SetWebhook("http://"+addr+"/hooks/github", "s3")
		f.jira.SetWebhook("http://" + addr + "/hooks/jira/hook")
	}
}

// demoScenario copies the shipped scenario; slowAPI adds a first rule for
// the api-T1 developer turn that sleeps before the usual actions.
func demoScenario(t *testing.T, dir string, slowAPI bool) string {
	t.Helper()
	b, err := os.ReadFile("../../examples/dev/scenario.json")
	require.NoError(t, err)
	var sc map[string]any
	require.NoError(t, json.Unmarshal(b, &sc))
	if slowAPI {
		rules, _ := sc["rules"].([]any)
		var develop map[string]any
		for _, r := range rules {
			if m, _ := r.(map[string]any); m["match"] == "Implement task" {
				develop = m
			}
		}
		require.NotNil(t, develop)
		actions, _ := develop["actions"].([]any)
		slow := map[string]any{"match": "Implement task api-T1", "times": 1,
			"actions": append([]any{map[string]any{"run": "sleep 3"}}, actions...)}
		sc["rules"] = append([]any{slow}, rules...)
	}
	b, err = json.Marshal(sc)
	require.NoError(t, err)
	path := filepath.Join(dir, "scenario.json")
	require.NoError(t, os.WriteFile(path, b, 0o600))
	return path
}

func (f *demoFixture) startCP() {
	f.t.Helper()
	s, err := newControlPlane(f.ctx, f.cpCfg, f.hub, f.logger)
	require.NoError(f.t, err)
	require.NoError(f.t, s.launch(f.ctx))
	f.mu.Lock()
	f.cp = s
	f.mu.Unlock()
}

func (f *demoFixture) stopCP() {
	f.mu.Lock()
	s := f.cp
	f.cp = nil
	f.mu.Unlock()
	if s != nil {
		s.close()
	}
}

func (f *demoFixture) startWorker() {
	f.t.Helper()
	s, err := newWorkerProcess(f.ctx, f.workerCfg, f.hub.Client(), f.hub.Egress(f.workerCfg.ID), f.logger)
	require.NoError(f.t, err)
	f.mu.Lock()
	f.worker = s
	f.mu.Unlock()
}

func (f *demoFixture) stopWorker() {
	f.mu.Lock()
	s := f.worker
	f.worker = nil
	f.mu.Unlock()
	if s != nil {
		s.close()
	}
}

func (f *demoFixture) db() *system {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cp
}

// start launches orc, seeds a human pull request and issue DEMO-1, adds
// the label agent and returns the triggered workflow run.
func (f *demoFixture) start() string {
	f.t.Helper()
	f.humanPR = f.gh.AddPR("demo/api", "docs/readme", "main", "Docs: README")
	f.jira.AddIssue("DEMO-1", "To Do")
	f.jira.SetText("DEMO-1", "Greeting", "Serve a greeting from the API.")
	f.startCP()
	f.startWorker()
	f.jira.AddLabel("DEMO-1", "agent")
	var id string
	require.Eventually(f.t, func() bool {
		list, err := f.db().db.WorkflowRuns().List(f.ctx, core.WorkflowRunFilter{Workflow: "demo"})
		require.NoError(f.t, err)
		if len(list) == 1 {
			id = list[0].ID
		}
		return id != ""
	}, 30*time.Second, 50*time.Millisecond)
	require.Regexp(f.t, `^demo/jira:DEMO-1/[0-9a-f]{8}$`, id)
	return id
}

// humanMerge merges the human pull request as soon as the summary is on
// the issue, like a human would: the wait node may not have started yet.
func (f *demoFixture) humanMerge() {
	f.t.Helper()
	require.Eventually(f.t, func() bool {
		for _, c := range f.jiraComments() {
			if strings.Contains(c, "Summary:") {
				return true
			}
		}
		return false
	}, 3*time.Minute, 100*time.Millisecond, "the demo never posted its summary")
	f.gh.MergePR("demo/api", f.humanPR, ghfake.User{Login: "alice"})
}

// wait waits for a workflow run to finish.
func (f *demoFixture) wait(id string) core.WorkflowRun {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(f.ctx, 3*time.Minute)
	defer cancel()
	require.NoError(f.t, f.db().host.Wait(ctx, id))
	return f.workflowRun(id)
}

func (f *demoFixture) workflowRun(id string) core.WorkflowRun {
	f.t.Helper()
	inst, err := f.db().db.WorkflowRuns().Get(f.ctx, id)
	require.NoError(f.t, err)
	return inst
}

// run returns the last run of a node, nil before it started.
func (f *demoFixture) run(id, node string) *core.NodeRun {
	f.t.Helper()
	s := f.db()
	if s == nil {
		return nil
	}
	runs, err := s.db.NodeRuns().List(f.ctx, id)
	require.NoError(f.t, err)
	var last *core.NodeRun
	for i := range runs {
		if runs[i].NodeID == node && (last == nil || runs[i].Number > last.Number) {
			last = &runs[i]
		}
	}
	return last
}

func (f *demoFixture) lastRun(id, node string) core.NodeRun {
	f.t.Helper()
	r := f.run(id, node)
	require.NotNil(f.t, r, "node %s of %s never ran", node, id)
	return *r
}

// runs returns the runs of a node in node run order.
func (f *demoFixture) runs(id, node string) []core.NodeRun {
	f.t.Helper()
	all, err := f.db().db.NodeRuns().List(f.ctx, id)
	require.NoError(f.t, err)
	out := make([]core.NodeRun, 0)
	for v := 1; ; v++ {
		n := len(out)
		for _, r := range all {
			if r.NodeID == node && r.Number == v {
				out = append(out, r)
			}
		}
		if len(out) == n {
			return out
		}
	}
}

// prompts returns the agent prompts starting with a prefix.
func (f *demoFixture) prompts(prefix string) []agentPrompt {
	f.t.Helper()
	b, err := os.ReadFile(f.scenario + ".state.json")
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(f.t, err)
	var st struct {
		Prompts []agentPrompt `json:"prompts"`
	}
	require.NoError(f.t, json.Unmarshal(b, &st))
	var out []agentPrompt
	for _, p := range st.Prompts {
		if strings.Contains(p.Text, prefix) {
			out = append(out, p)
		}
	}
	return out
}

type agentPrompt struct {
	Session string `json:"session"`
	Text    string `json:"text"`
}

func (f *demoFixture) waitPrompt(prefix string, n int) {
	f.t.Helper()
	require.Eventually(f.t, func() bool { return len(f.prompts(prefix)) >= n }, 2*time.Minute, 50*time.Millisecond,
		"no agent prompt %q", prefix)
}

func (f *demoFixture) jiraComments() []string { return f.jiraCommentsOf("DEMO-1") }

// jiraCommentsOf returns the texts of the comments on a Jira issue.
func (f *demoFixture) jiraCommentsOf(key string) []string {
	is, ok := f.jira.Issue(key)
	require.True(f.t, ok)
	out := make([]string, 0, len(is.Comments))
	for _, c := range is.Comments {
		out = append(out, c.Text)
	}
	return out
}

// requireSuccess waits for the demo and checks every node type's effect.
func (f *demoFixture) requireSuccess(id string) {
	t := f.t
	t.Helper()
	inst := f.wait(id)
	require.Equal(t, core.WorkflowRunSuccess, inst.Status, inst.Error)
	require.Equal(t, fmt.Sprintf("demo/api#%d", f.humanPR), inst.Output["merged"], "the human merge ended the wait")

	// map: needs and group, every item done; dependents start after api-T1
	maps, err := f.db().db.Maps().List(f.ctx, id)
	require.NoError(t, err)
	require.Len(t, maps, 1)
	items := map[string]core.MapItem{}
	for _, it := range maps[0].Items {
		items[it.Key] = it
		require.Equal(t, core.MapItemStatus("done"), it.Status, it.Key)
	}
	require.Equal(t, []string{"api-T1"}, items["web-T1"].Needs)
	require.Equal(t, []string{"api-T1"}, items["worker-T1"].Needs)
	require.Equal(t, "demo/web", items["web-T1"].Group)
	apiMerged := f.lastRun(id+"/tasks/api-T1", "merge").FinishedAt
	for _, key := range []string{"web-T1", "worker-T1"} {
		require.False(t, f.lastRun(id+"/tasks/"+key, "sync").StartedAt.Before(apiMerged), "%s started before api-T1 ended", key)
	}

	prs, _ := inst.Output["prs"].(map[string]any)
	require.Len(t, prs, 3)
	for key, repo := range map[string]string{"api-T1": "demo/api", "web-T1": "demo/web", "worker-T1": "demo/worker"} {
		child := id + "/tasks/" + key
		require.Equal(t, core.WorkflowRunSuccess, f.workflowRun(child).Status)
		// check: red first, green after the budgeted fix in the developer's session
		checks := f.runs(child, "check")
		require.GreaterOrEqual(t, len(checks), 2)
		require.Equal(t, "fail", checks[0].Port)
		require.Equal(t, "pass", checks[len(checks)-1].Port)
		develop := f.lastRun(child, "develop").Output["session_id"]
		require.Equal(t, develop, f.lastRun(child, "fix").Output["session_id"], "fix continues the developer session")
		require.Equal(t, develop, f.lastRun(child, "address").Output["session_id"], "address continues the developer session")
		// review: changes, then approve
		reviews := f.runs(child, "review")
		require.Len(t, reviews, 2)
		require.Equal(t, "changes", reviews[0].Port)
		require.Equal(t, "approve", reviews[1].Port)
		// git: the pushed branch holds the fixed file and the review note
		branch := "demo/DEMO-1-" + key
		bare := filepath.Join(f.remotes, repo+".git")
		require.Equal(t, "ready", gitRun(t, bare, "show", branch+":CHANGES.md"))
		require.Equal(t, "Reviewed in the demo.", gitRun(t, bare, "show", branch+":REVIEW.md"))
		// GitHub: pull request with the reviewer's comment, merged by the bot
		n := 1
		if repo == "demo/api" {
			n = 2 // #1 is the human pull request
		}
		pr, ok := f.gh.PR(repo, n)
		require.True(t, ok, "%s#%d", repo, n)
		require.Equal(t, branch, pr.Head)
		require.Equal(t, "main", pr.Base)
		require.Contains(t, pr.Title, "[DEMO-1] ")
		require.Equal(t, []string{"demo"}, pr.Labels)
		require.True(t, pr.Merged)
		require.Equal(t, "orc-bot", pr.MergedBy.Login)
		comments := f.gh.Comments(repo, n)
		require.Len(t, comments, 1)
		require.True(t, strings.HasPrefix(comments[0], "> **orc** · reviewer\n\nLooks good to me."), comments[0])
		out, _ := prs[key].(map[string]any)
		require.Equal(t, repo, out["repo"])
		require.InDelta(t, n, out["pr"], 0)
	}
	comments := f.jiraComments()
	require.Len(t, comments, 1)
	require.Regexp(t, regexp.MustCompile(`(?s)^> \*\*orc\*\* · orchestrator\n\nSummary: every task is merged\.\n\n- api-T1: demo/api#2\n- web-T1: demo/web#1\n- worker-T1: demo/worker#1$`), comments[0])
}

// demoExamples copies the examples to a temporary directory and declares the
// fixture's repositories in the demo's vars, as a deployment does.
func demoExamples(t *testing.T) string {
	t.Helper()
	src, err := filepath.Abs("../../examples")
	require.NoError(t, err)
	dst := t.TempDir()
	require.NoError(t, os.CopyFS(dst, os.DirFS(src)))
	path := filepath.Join(dst, "demo.yaml")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	text := string(data)
	old := "    - { repo: org/api, description: The backend API }\n    - { repo: org/web, description: The web frontend }\n"
	require.Contains(t, text, old)
	text = strings.Replace(text, old, "    - { repo: demo/api, description: The backend API }\n    - { repo: demo/web, description: The web frontend }\n    - { repo: demo/worker, description: The background worker }\n", 1)
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	return dst
}
