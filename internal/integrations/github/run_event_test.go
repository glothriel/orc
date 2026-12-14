package github_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/integrations/github"
	"orc/internal/integrations/github/fake"
)

func runSub(repo string, id any) []core.Subscription {
	return []core.Subscription{{ID: "r/n/1", Events: []core.EventFilter{{Type: github.EventWorkflowRunCompleted, Match: map[string]any{"repo": repo, "run_id": id}}}}}
}

// read fetches and diffs a run; prev is the previous snapshot.
func readRun(t *testing.T, src *github.Source, ref core.EntityRef, prev *core.EntitySnapshot) (core.EntitySnapshot, []core.Event) {
	t.Helper()
	cur, err := src.Fetch(context.Background(), ref)
	require.NoError(t, err)
	evs, err := github.NewDiffer("bot").Diff(prev, cur)
	require.NoError(t, err)
	return cur, evs
}

func TestRunCompletedOnFirstRead(t *testing.T) {
	e := newEnv(t)
	src := e.source()
	id := e.gh.AddRun("org/api", fake.Run{HeadSHA: "abc", Name: "build", Branch: "main", Status: "completed", Conclusion: "success"})
	refs := src.Subscribed(runSub("org/api", float64(id)))
	want := core.EntityRef{Source: "github", Kind: "run", ID: fmt.Sprintf("org/api/actions/runs/%d", id)}
	require.Equal(t, []core.EntityRef{want}, refs)

	snap, evs := readRun(t, src, want, nil)
	require.Len(t, evs, 1)
	ev := evs[0]
	require.Equal(t, "github.workflow_run_completed", ev.Type)
	require.Equal(t, "github:"+want.ID, ev.Subject)
	require.True(t, ev.Actor.Bot)
	require.Equal(t, fmt.Sprintf("org/api/%d/1", id), ev.DedupeKey)
	require.Equal(t, "success", ev.Data["conclusion"])
	require.Equal(t, "build", ev.Data["workflow"])
	require.Equal(t, "main", ev.Data["ref"])
	require.Equal(t, "abc", ev.Data["head_sha"])
	require.EqualValues(t, 1, ev.Data["run_attempt"])

	_, evs = readRun(t, src, want, &snap)
	require.Empty(t, evs, "the same attempt gives one event")
}

func TestRunCompletedAfterProgress(t *testing.T) {
	e := newEnv(t)
	src := e.source()
	id := e.gh.AddRun("org/api", fake.Run{Status: "in_progress"})
	ref := src.Subscribed(runSub("org/api", fmt.Sprint(id)))[0]
	snap, evs := readRun(t, src, ref, nil)
	require.Empty(t, evs)
	e.gh.UpdateRun("org/api", id, "completed", "failure")
	_, evs = readRun(t, src, ref, &snap)
	require.Len(t, evs, 1)
	require.Equal(t, "failure", evs[0].Data["conclusion"])
}

func TestRunRerunAttempt(t *testing.T) {
	e := newEnv(t)
	src := e.source()
	id := e.gh.AddRun("org/api", fake.Run{Status: "completed", Conclusion: "failure"})
	ref := src.Subscribed(runSub("org/api", id))[0]
	snap, evs := readRun(t, src, ref, nil)
	require.Len(t, evs, 1)
	e.gh.RerunRun("org/api", id)
	snap, evs = readRun(t, src, ref, &snap)
	require.Empty(t, evs)
	e.gh.UpdateRun("org/api", id, "completed", "success")
	_, evs = readRun(t, src, ref, &snap)
	require.Len(t, evs, 1)
	require.EqualValues(t, 2, evs[0].Data["run_attempt"])
	require.Equal(t, fmt.Sprintf("org/api/%d/2", id), evs[0].DedupeKey)
}

func TestRunSubscribedFilters(t *testing.T) {
	src := newEnv(t).source()
	require.Empty(t, src.Subscribed(runSub("org/other", 5)), "repo outside the configuration")
	require.Empty(t, src.Subscribed([]core.Subscription{{Events: []core.EventFilter{{Type: github.EventWorkflowRunCompleted, Match: map[string]any{"run_id": 5}}}}}), "no repo")
	require.Empty(t, src.Subscribed(runSub("org/api", "x")))
	require.Empty(t, src.Subscribed(runSub("org/api", nil)))
}

func TestRunWebhookTracked(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	src := github.NewSource(e.c, github.Config{WebhookSecret: "s3", Repos: []string{"org/api"}}, e.clock)
	hook := func(body string) []core.EntityRef {
		h := http.Header{}
		h.Set("X-GitHub-Event", "workflow_run")
		h.Set("X-Hub-Signature-256", sign("s3", body))
		refs, err := src.Webhook(ctx, h, []byte(body))
		require.NoError(t, err)
		return refs
	}
	body := func(action string, id int) string {
		return fmt.Sprintf(`{"action":%q,"repository":{"full_name":"org/api"},"workflow_run":{"id":%d,"head_sha":"x","pull_requests":[{"number":1}]}}`, action, id)
	}
	pr := core.EntityRef{Source: "github", Kind: "pr", ID: "org/api#1"}
	run := core.EntityRef{Source: "github", Kind: "run", ID: "org/api/actions/runs/9"}

	require.Equal(t, []core.EntityRef{pr}, hook(body("completed", 9)), "untracked run: no run ref")
	src.Subscribed(runSub("org/api", 9))
	require.Equal(t, []core.EntityRef{pr, run}, hook(body("completed", 9)))
	require.Equal(t, []core.EntityRef{pr}, hook(body("completed", 10)), "another run")
	require.Equal(t, []core.EntityRef{pr}, hook(body("in_progress", 9)), "not completed")
	src.Subscribed(nil)
	require.Equal(t, []core.EntityRef{pr}, hook(body("completed", 9)), "replaced on each call")
}

// TestRunWebhookAndPollOneEvent: both paths read the same run and share the dedupe key.
func TestRunWebhookAndPollOneEvent(t *testing.T) {
	e := newEnv(t)
	src := e.source()
	id := e.gh.AddRun("org/api", fake.Run{Status: "completed", Conclusion: "success"})
	ref := src.Subscribed(runSub("org/api", id))[0]
	_, a := readRun(t, src, ref, nil)
	_, b := readRun(t, src, ref, nil)
	require.Len(t, a, 1)
	require.Equal(t, a[0].DedupeKey, b[0].DedupeKey)
}
