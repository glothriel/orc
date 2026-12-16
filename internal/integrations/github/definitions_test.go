package github

import (
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

// TestEventDataIsDeclared diffs snapshots that raise every event type and
// compares the data of each event with the fields its definition declares.
func TestEventDataIsDeclared(t *testing.T) {
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	snap := func(ref core.EntityRef, v any) core.EntitySnapshot {
		data, err := toMap(v)
		require.NoError(t, err)
		return core.EntitySnapshot{Ref: ref, Data: data, TakenAt: at}
	}
	prRef := core.EntityRef{Source: SourceName, Kind: KindPR, ID: "org/api#1"}
	issueRef := core.EntityRef{Source: SourceName, Kind: KindIssue, ID: "org/api#2"}
	runRef := core.EntityRef{Source: SourceName, Kind: KindRun, ID: "org/api/actions/runs/7"}
	alice := actor{Login: "alice"}
	pr := func(mut func(*prState)) core.EntitySnapshot {
		s := prState{Repo: "org/api", Number: 1, State: "open", Labels: []string{}, Reviews: []rev{}, Comments: []comment{}, CI: ci{State: ciPending, SHA: "a", Failed: []ciRun{}}}
		mut(&s)
		return snap(prRef, s)
	}
	issue := func(mut func(*issueState)) core.EntitySnapshot {
		s := issueState{Repo: "org/api", Number: 2, State: "open", Title: "t", Body: "b", Labels: []string{}, Comments: []comment{}}
		mut(&s)
		return snap(issueRef, s)
	}
	base := pr(func(*prState) {})
	baseIssue := issue(func(*issueState) {})
	d := NewDiffer("bot")
	var events []core.Event
	diff := func(prev *core.EntitySnapshot, cur core.EntitySnapshot) {
		evs, err := d.Diff(prev, cur)
		require.NoError(t, err)
		events = append(events, evs...)
	}
	diff(&base, pr(func(s *prState) {
		s.Labels, s.LabeledBy = []string{"x"}, map[string]actor{"x": alice}
		s.Reviews = []rev{{ID: 5, State: "COMMENTED", Body: "b", Author: alice, Comments: []revComment{{ID: 6, Path: "a.go", Line: 3, Body: "c"}}}}
		s.Comments = []comment{{ID: 9, Body: "hi", Author: alice}}
		s.HeadSHA, s.MergeableState = "a", "dirty"
		s.CI = ci{State: ciFailure, SHA: "a", Failed: []ciRun{{Workflow: "test", Conclusion: "failure", URL: "u"}}}
	}))
	labeledPR := pr(func(s *prState) { s.Labels = []string{"x"} })
	diff(&labeledPR, pr(func(s *prState) { s.UnlabeledBy = map[string]actor{"x": alice} }))
	diff(&base, pr(func(s *prState) { s.CI = ci{State: ciSuccess, SHA: "a", Failed: []ciRun{}} }))
	diff(&base, pr(func(s *prState) { s.State, s.Merged, s.MergedBy = "closed", true, alice }))
	diff(&base, pr(func(s *prState) { s.State = "closed" }))
	diff(&baseIssue, issue(func(s *issueState) {
		s.Labels, s.LabeledBy = []string{"x"}, map[string]actor{"x": alice}
		s.Comments = []comment{{ID: 3, Body: "hi", Author: alice}}
		s.State, s.ClosedBy = "closed", alice
	}))
	labeledIssue := issue(func(s *issueState) { s.Labels = []string{"x"} })
	diff(&labeledIssue, issue(func(s *issueState) { s.UnlabeledBy = map[string]actor{"x": alice} }))
	diff(nil, snap(runRef, runState{Repo: "org/api", RunID: 7, RunAttempt: 1, URL: "u", Workflow: "build", Ref: "main", HeadSHA: "a", Status: "completed", Conclusion: "success"}))

	defs := map[string]core.EventDef{}
	for _, e := range eventDefs() {
		defs[e.Type] = e
	}
	seen := map[string]bool{}
	for _, ev := range events {
		def, ok := defs[ev.Type]
		require.True(t, ok, "event %s is not defined", ev.Type)
		seen[ev.Type] = true
		var declared, got []string
		for _, f := range def.Data {
			declared = append(declared, f.Name)
		}
		for k := range ev.Data {
			got = append(got, k)
		}
		sort.Strings(declared)
		sort.Strings(got)
		require.Equal(t, declared, got, "data of %s", ev.Type)
	}
	for typ := range defs {
		require.True(t, seen[typ], "the test raises no %s", typ)
	}
	require.ElementsMatch(t, eventTypes(), func() []string {
		var out []string
		for typ := range defs {
			out = append(out, typ)
		}
		return out
	}())
}

func TestPluginConfigKeysAreDocumented(t *testing.T) {
	keys, err := core.KeysOf(PluginConfig{})
	require.NoError(t, err)
	var paths []string
	for _, k := range keys {
		paths = append(paths, k.Path)
	}
	require.Equal(t, []string{"api_url", "token", "app_id", "private_key", "bot_login", "webhook_secret", "repos", "delete_branches", "poll_interval", "trusted", "trusted.logins", "trusted.permission"}, paths)
}
