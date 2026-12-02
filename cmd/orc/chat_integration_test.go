//go:build integration

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

const chatDefinition = `version: 1
name: chatflow
workspace: { repo: org/api, branch: bot/chat }
defaults: { on: { failed: bad } }
nodes:
  plan:
    type: agent
    prompt: "Plan the feature"
    on: { done: review }
  review:
    type: wait
    event: [{ type: chat.feedback }]
    timeout: 1h
    on: { chat.feedback: replan, timeout: bad }
  replan:
    type: agent
    session: continue(plan)
    prompt: "Revise the plan: {{event.data.text}} (from {{event.actor.login}})"
    on: { done: done }
  done: { type: end }
  bad: { type: end, status: failed }
`

// TestSideChat: a chat on the planner's run forks the run's snapshot
// session (it remembers the run, the workflow's session does not get the
// chat), the chat agent sends agreed feedback, the waiting step resumes
// with it, and after the instance ended the chat still answers but the
// workflow no longer accepts feedback.
func TestSideChat(t *testing.T) {
	for k, v := range map[string]string{"ORC_UI_PASSWORD": "pw", "DEMO_GH_TOKEN": "gh-tok", "DEMO_GH_SECRET": "s3",
		"DEMO_JIRA_EMAIL": "me@x", "DEMO_JIRA_TOKEN": "jt", "DEMO_JIRA_HOOK": "hook"} {
		t.Setenv(k, v)
	}
	f := newFlowFixture(t)
	makeRemote(t, f.remotes, "org/api", map[string]string{".orc/repo.yaml": "description: api\nbase: main\n", "README.md": "api\n"})
	defs := filepath.Join(f.dir, "defs")
	writeFiles(t, defs, map[string]string{"chatflow.yaml": chatDefinition})
	f.scenario = filepath.Join(f.dir, "scenario.json")
	sc, err := json.Marshal(map[string]any{"load_session": true, "rules": []any{
		map[string]any{"match": "^Plan the feature", "actions": []any{map[string]any{"submit": map[string]any{"summary": "plan v1"}}}},
		map[string]any{"match": "Why SQLite", "actions": []any{map[string]any{"history": true}, map[string]any{"message": " Because of the single writer."}}},
		map[string]any{"match": "OK, send it", "actions": []any{map[string]any{"send": "use Postgres instead"}}},
		map[string]any{"match": "^Revise the plan", "actions": []any{map[string]any{"history": true}, map[string]any{"submit": map[string]any{"summary": "plan v2"}}}},
	}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(f.scenario, sc, 0o600))
	f.configure(defs, "org/api", "project = X", false)
	f.startCP()
	f.startEdge()

	s := f.db()
	id, err := s.start(f.ctx, "chatflow", "s", nil)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return f.run(id, "review") != nil }, time.Minute, 50*time.Millisecond,
		"the instance never waited for feedback")
	plan := f.lastRun(id, "plan")
	require.Equal(t, "fake-2", plan.Output["chat_session_id"], "the run left a snapshot of its session")

	_, err = s.chats.Open(f.ctx, id, "review", 1, "admin")
	require.ErrorIs(t, err, core.ErrInvalidInput, "a wait run has no session")
	_, err = s.chats.Open(f.ctx, id, "plan", 9, "admin")
	require.ErrorIs(t, err, core.ErrNotFound)
	chat, err := s.chats.Open(f.ctx, id, "plan", 1, "admin")
	require.NoError(t, err)
	require.Equal(t, []core.RepoRef{{Repo: "org/api", Branch: "bot/chat", ReadOnly: true}}, chat.Workspace.Repos)
	accepts, err := s.chats.AcceptsFeedback(f.ctx, chat)
	require.NoError(t, err)
	require.True(t, accepts)

	turn := func(text string) core.ChatTurn {
		t.Helper()
		jobID, err := s.chats.Send(f.ctx, chat.ID, text)
		require.NoError(t, err)
		var c core.Chat
		require.Eventually(t, func() bool {
			c, err = s.chats.Get(f.ctx, chat.ID)
			require.NoError(t, err)
			return !c.Running()
		}, time.Minute, 50*time.Millisecond)
		last := c.Turns[len(c.Turns)-1]
		require.Equal(t, jobID, last.JobID)
		require.Equal(t, core.JobOK, last.Status, last.Error)
		return last
	}
	first := turn("Why SQLite?")
	require.Contains(t, first.Reply, "history: Plan the feature", "the chat remembers the planner's run")
	require.Contains(t, first.Reply, "Because of the single writer.")
	events := jobEventKinds(t, f, first.JobID)
	require.Equal(t, "user_message", events[0], "the transcript starts with the user's message")

	second := turn("OK, send it")
	require.Contains(t, second.Reply, "send_to_workflow: Sent to the workflow")
	inst := f.wait(id)
	require.Equal(t, core.InstanceSuccess, inst.Status, inst.Error)
	replan := f.lastRun(id, "replan")
	require.Equal(t, "plan v2", replan.Output["summary"])
	require.Equal(t, "fake-1", replan.Output["session_id"], "the workflow continues its own session")

	st := readState(t, f.scenario)
	var chatSession string
	for _, p := range st.Prompts {
		switch {
		case strings.HasPrefix(p.Text, "Revise the plan"):
			require.True(t, strings.HasPrefix(p.Text, "Revise the plan: use Postgres instead (from admin)\n"), p.Text)
			require.Equal(t, "fake-1", p.Session)
		case strings.Contains(p.Text, "Why SQLite"):
			chatSession = p.Session
		}
	}
	require.Equal(t, "fake-2", st.Forks[chatSession].From, "the chat forked the run's snapshot")
	for _, p := range st.Prompts {
		if p.Session == "fake-1" {
			require.NotContains(t, p.Text, "SQLite", "the chat never reached the workflow's session")
		}
	}

	// after the end (worktrees released) the chat still answers, but the
	// workflow takes no feedback any more
	c, err := s.chats.Get(f.ctx, chat.ID)
	require.NoError(t, err)
	accepts, err = s.chats.AcceptsFeedback(f.ctx, c)
	require.NoError(t, err)
	require.False(t, accepts)
	late := turn("OK, send it")
	require.Contains(t, late.Reply, "does not accept feedback")

	list, err := s.chats.List(f.ctx, id)
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Len(t, list[0].Turns, 3)

	// an offline edge: the turn is refused at once
	f.stopEdge()
	require.Eventually(t, func() bool { return !s.registry.IsConnected("laptop") }, 10*time.Second, 20*time.Millisecond)
	_, err = s.chats.Send(f.ctx, chat.ID, "still there?")
	require.ErrorIs(t, err, core.ErrNotConnected)
	_, err = s.chats.Send(f.ctx, "nope", "hi")
	require.ErrorIs(t, err, core.ErrNotFound)
}

// jobEventKinds returns the kinds of a job's stored events.
func jobEventKinds(t *testing.T, f *demoFixture, jobID string) []string {
	t.Helper()
	evs, err := f.db().db.JobEvents().After(f.ctx, jobID, 0)
	require.NoError(t, err)
	out := []string{}
	for _, ev := range evs {
		out = append(out, ev.Kind)
	}
	return out
}
