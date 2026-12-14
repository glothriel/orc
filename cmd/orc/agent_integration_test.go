//go:build integration

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestMain builds the fakeagent binary used by agent tests.
func TestMain(m *testing.M) {
	if os.Getenv(helperEnv) != "" {
		os.Exit(m.Run())
	}
	dir, err := os.MkdirTemp("", "orc-bin-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	for _, b := range []string{"fakeagent"} {
		out, err := exec.Command("go", "build", "-o", filepath.Join(dir, b), "orc/cmd/"+b).CombinedOutput()
		if err != nil {
			fmt.Fprintf(os.Stderr, "build %s: %v\n%s", b, err, out)
			os.Exit(2)
		}
	}
	_ = os.Setenv("ORC_TEST_BIN", dir)
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func bin(name string) string { return filepath.Join(os.Getenv("ORC_TEST_BIN"), name) }

type fakeFork struct {
	From    string `json:"from"`
	Prompts int    `json:"prompts"`
}

type agentState struct {
	Sessions []string            `json:"sessions"`
	Forks    map[string]fakeFork `json:"forks"`
	Prompts  []struct {
		Session string `json:"session"`
		Text    string `json:"text"`
		Rule    int    `json:"rule"`
	} `json:"prompts"`
}

// agentFixture runs orc dev with fakeagent as the claude agent.
func agentFixture(t *testing.T, workflow string, scenario map[string]any) (devFixture, string) {
	t.Helper()
	scenarioPath := filepath.Join(t.TempDir(), "scenario.json")
	b, err := json.Marshal(scenario)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(scenarioPath, b, 0o600))
	extra := fmt.Sprintf("agents:\n  claude: { command: %s, args: [--scenario, %s] }\n", bin("fakeagent"), scenarioPath)
	return newDevFixture(t, map[string]string{"work.yaml": workflow, "schemas/count.json": `{"type":"object","required":["count"],"properties":{"count":{"type":"integer"}}}`}, extra), scenarioPath
}

func readState(t *testing.T, scenarioPath string) agentState {
	t.Helper()
	b, err := os.ReadFile(scenarioPath + ".state.json")
	require.NoError(t, err)
	var st agentState
	require.NoError(t, json.Unmarshal(b, &st))
	return st
}

const agentWorkflow = `version: 1
name: work
workspace: { repo: org/api, branch: bot/agent }
defaults: { on: { failed: bad } }
output: { summary: "{{nodes.implement.summary}}", count: "{{nodes.implement.count}}", verdict: "{{nodes.implement.verdict}}" }
nodes:
  implement:
    type: agent
    prompt: "Implement the task for {{input.issue}}"
    verdicts: [approve, changes]
    result: { $ref: schemas/count.json }
    on: { approve: done, changes: bad }
  done: { type: end }
  bad: { type: end, status: failed }
`

func submit(summary string, count any) map[string]any {
	return map[string]any{"submit": map[string]any{"summary": summary, "verdict": "approve", "count": count}}
}

// TestAgentReminderThenSuccess: no submit_result, the reminder in the same
// session, then a valid result. The agent's file is committed and pushed.
func TestAgentReminderThenSuccess(t *testing.T) {
	f, sc := agentFixture(t, agentWorkflow, map[string]any{"rules": []any{
		map[string]any{"match": "Implement the task for ABC-1", "actions": []any{
			map[string]any{"write_file": map[string]any{"path": "feature.txt", "content": "done\n"}},
			map[string]any{"permission": "Edit feature.txt"},
			map[string]any{"message": "I changed feature.txt"},
		}},
		map[string]any{"match": "ended your turn without calling submit_result", "actions": []any{submit("all good", 3)}},
	}})
	// a sandbox an earlier worker process left: the worker destroys it at start
	stale := filepath.Join(f.dir, "worker-root", "sandboxes", "inst-stale")
	require.NoError(t, os.MkdirAll(stale, 0o700))
	code, out, errOut := f.run(t, "--start", "work", "--input", "issue=ABC-1", "--exit")
	require.Equal(t, 0, code, "stdout:\n%s\nstderr:\n%s", out, errOut)
	require.NoDirExists(t, stale)
	require.Contains(t, out, `"count":3`)
	require.Contains(t, out, `"summary":"all good"`)
	st := readState(t, sc)
	require.Len(t, st.Prompts, 2)
	require.Contains(t, st.Prompts[0].Text, "call the tool `submit_result` exactly once", "the contract is appended")
	require.Contains(t, st.Prompts[0].Text, "Allowed values of `verdict`: approve, changes.")
	require.Equal(t, st.Prompts[0].Session, st.Prompts[1].Session, "the reminder goes to the same session")
	require.Equal(t, "done", gitRun(t, f.bare, "show", "bot/agent:feature.txt"))
	require.Equal(t, "implement#1", gitRun(t, f.bare, "log", "-1", "--format=%s", "bot/agent"))
}

// TestAgentNoResultAfterReminder: still no result after the reminder
// gives the failed port.
func TestAgentNoResultAfterReminder(t *testing.T) {
	f, sc := agentFixture(t, agentWorkflow, map[string]any{"rules": []any{
		map[string]any{"match": ".", "actions": []any{map[string]any{"message": "thinking"}}},
	}})
	code, out, errOut := f.run(t, "--start", "work", "--input", "issue=ABC-1", "--exit")
	require.Equal(t, 1, code, out)
	require.Contains(t, errOut, "workflow run failed")
	require.Len(t, readState(t, sc).Prompts, 2)
	runs := nodeRuns(t, f)
	require.Contains(t, runs["implement"], "no submit_result")
	require.Contains(t, runs["implement"], "disableSideloadFlags")
}

// TestAgentInvalidResultCorrected: a result rejected by the schema is
// corrected in the same turn.
func TestAgentInvalidResultCorrected(t *testing.T) {
	f, sc := agentFixture(t, agentWorkflow, map[string]any{"rules": []any{
		map[string]any{"match": "Implement", "actions": []any{submit("first", "three"), submit("second", 3)}},
	}})
	code, out, errOut := f.run(t, "--start", "work", "--input", "issue=ABC-1", "--exit")
	require.Equal(t, 0, code, "stdout:\n%s\nstderr:\n%s", out, errOut)
	require.Contains(t, out, `"summary":"second"`)
	require.Len(t, readState(t, sc).Prompts, 1, "no reminder needed")
	events := jobEvents(t, f, "implement")
	require.Contains(t, events, "invalid result", "the agent saw the validation error")
}

const continueWorkflow = `version: 1
name: work
workspace: { repo: org/api, branch: bot/agent }
defaults: { on: { failed: bad } }
nodes:
  implement:
    type: agent
    prompt: "Implement it"
    on: { done: fix }
  fix:
    type: agent
    session: continue(implement)
    prompt: "Fix it"
    on: { done: done }
  done: { type: end }
  bad: { type: end, status: failed }
`

// TestAgentSessionLoad: continue(X) resumes the session with session/load.
func TestAgentSessionLoad(t *testing.T) {
	f, sc := agentFixture(t, continueWorkflow, map[string]any{"load_session": true, "rules": []any{
		map[string]any{"match": "it", "actions": []any{map[string]any{"submit": map[string]any{"summary": "ok"}}}},
	}})
	code, out, errOut := f.run(t, "--start", "work", "--exit")
	require.Equal(t, 0, code, "stdout:\n%s\nstderr:\n%s", out, errOut)
	st := readState(t, sc)
	require.Len(t, st.Prompts, 2)
	require.Equal(t, st.Prompts[0].Session, st.Prompts[1].Session, "the second job loads the first session")
	// every run leaves a snapshot fork of the session as of that run
	require.Equal(t, []string{"fake-1", "fake-2", "fake-3"}, st.Sessions)
	require.Equal(t, map[string]fakeFork{"fake-2": {From: "fake-1", Prompts: 1}, "fake-3": {From: "fake-1", Prompts: 2}}, st.Forks)
}

// TestAgentWithoutLoadSession: an agent without loadSession fails the
// continuing node with ErrAffinityLost.
func TestAgentWithoutLoadSession(t *testing.T) {
	f, _ := agentFixture(t, continueWorkflow, map[string]any{"load_session": false, "rules": []any{
		map[string]any{"match": "it", "actions": []any{map[string]any{"submit": map[string]any{"summary": "ok"}}}},
	}})
	code, _, _ := f.run(t, "--start", "work", "--exit")
	require.Equal(t, 1, code)
	require.Contains(t, nodeRuns(t, f)["fix"], "affinity lost")
}

// nodeRuns returns node id -> error of its last run, read from orc.db.
func nodeRuns(t *testing.T, f devFixture) map[string]string {
	t.Helper()
	out := map[string]string{}
	rows := sqliteQuery(t, filepath.Join(f.dir, "data", "orc.db"), "SELECT data FROM node_runs")
	for _, r := range rows {
		var nr struct {
			NodeID string
			Error  string
		}
		require.NoError(t, json.Unmarshal([]byte(r), &nr))
		out[nr.NodeID] = nr.Error
	}
	return out
}

// jobEvents returns the concatenated events of the first job of a node.
func jobEvents(t *testing.T, f devFixture, node string) string {
	t.Helper()
	rows := sqliteQuery(t, filepath.Join(f.dir, "data", "orc.db"), "SELECT data FROM job_events WHERE job_id LIKE '%/"+node+"/1' ORDER BY seq")
	return strings.Join(rows, "\n")
}

const specWorkflow = `version: 1
name: work
workspace:
  repos:
    - { repo: org/specs, branch: "spec/{{input.issue}}" }
    - org/api
    - org/docs
defaults: { on: { failed: bad } }
nodes:
  plan:
    type: agent
    prompt: "Write the spec for {{input.issue}}"
    on: { done: docs }
  docs:
    type: shell
    workspace: { repos: [org/docs] }
    cmd: "test -f guide.md"
    on: { pass: check, fail: bad }
  check:
    type: shell
    workspace: { repo: org/specs, branch: "spec/{{input.issue}}" }
    cmd: "test -f spec.md"
    on: { pass: done, fail: bad }
  done: { type: end }
  bad: { type: end, status: failed }
`

// TestAgentMixedWorkspace: one agent reads org/api at its base and writes
// the spec into org/specs on a branch; only org/specs is committed and
// pushed, its rules reach the prompt, and a later single-repository node
// sees the same worktree. org/docs has no manifest and the default branch
// master: the agent and a check read it at master.
func TestAgentMixedWorkspace(t *testing.T) {
	f, sc := agentFixture(t, specWorkflow, map[string]any{"rules": []any{
		map[string]any{"match": "Write the spec for ABC-1", "actions": []any{
			map[string]any{"write_file": map[string]any{"path": "org__specs/spec.md", "content": "# Spec of ABC-1\n"}},
			map[string]any{"write_file": map[string]any{"path": "org__api/stray.txt", "content": "not pushed\n"}},
			map[string]any{"submit": map[string]any{"summary": "spec written"}},
		}},
	}})
	specs := makeRemote(t, f.remotes, "org/specs", map[string]string{
		".orc/repo.yaml": "description: specs\nrules: RULES.md\n",
		"RULES.md":       "Specs follow the template.\n",
	})
	makeRemoteOn(t, f.remotes, "org/docs", "master", map[string]string{"guide.md": "# Guide\n"})
	worker, err := os.ReadFile(f.workerYAML)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(f.workerYAML, []byte(strings.Replace(string(worker), "repos: [org/api]", "repos: [org/api, org/specs, org/docs]", 1)), 0o600))

	code, out, errOut := f.run(t, "--start", "work", "--input", "issue=ABC-1", "--exit")
	require.Equal(t, 0, code, "stdout:\n%s\nstderr:\n%s", out, errOut)
	require.Equal(t, "# Spec of ABC-1", gitRun(t, specs, "show", "spec/ABC-1:spec.md"))
	require.Equal(t, "plan#1", gitRun(t, specs, "log", "-1", "--format=%s", "spec/ABC-1"))
	require.NotContains(t, gitRun(t, f.bare, "branch", "--list"), "spec/", "the read-only repository is not pushed")
	st := readState(t, sc)
	require.Len(t, st.Prompts, 1)
	require.Contains(t, st.Prompts[0].Text, "Specs follow the template.")
	require.Contains(t, nodeRuns(t, f), "docs", "the check ran on the repository without a manifest")
}

// TestAgentCommitIdentity: a commit the agent makes itself in its worktree
// (host driver) has author and committer equal to git_identity, with no
// global git config and no GIT_AUTHOR_* / GIT_COMMITTER_* variables.
func TestAgentCommitIdentity(t *testing.T) {
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "")
		require.NoError(t, os.Unsetenv(k))
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
	f, _ := agentFixture(t, agentWorkflow, map[string]any{"rules": []any{
		map[string]any{"match": "Implement the task for ABC-1", "actions": []any{
			map[string]any{"run": "echo agent > agent.txt && git add agent.txt && git commit -q -m 'agent commit'"},
			submit("committed", 1),
		}},
	}})
	worker, err := os.ReadFile(f.workerYAML)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(f.workerYAML, append(worker, []byte("git_identity: { name: Bot Name, email: bot@example.com }\n")...), 0o600))
	code, out, errOut := f.run(t, "--start", "work", "--input", "issue=ABC-1", "--exit")
	require.Equal(t, 0, code, "stdout:\n%s\nstderr:\n%s", out, errOut)
	// the workflow's own commit comes after the agent's; the agent's is its parent or earlier
	log := gitRun(t, f.bare, "log", "--format=%s|%an,%ae,%cn,%ce", "bot/agent")
	require.Contains(t, log, "agent commit|Bot Name,bot@example.com,Bot Name,bot@example.com")
}
