package github_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/integrations/github"
	"orc/internal/integrations/github/fake"
)

func trustSource(e *env, c *github.Client, t github.Trusted) *github.Source {
	return github.NewSource(c, github.Config{Repos: []string{"org/api"}, BotLogin: "my-bot", Trusted: t}, e.clock)
}

func fetchPR(t *testing.T, s *github.Source, n string) core.EntitySnapshot {
	t.Helper()
	snap, err := s.Fetch(context.Background(), core.EntityRef{Source: "github", Kind: "pr", ID: "org/api#" + n})
	require.NoError(t, err)
	return snap
}

// commentActor returns the actor of the only event a new comment makes.
func commentActor(t *testing.T, s *github.Source, e *env, login string) core.Actor {
	t.Helper()
	n := e.gh.AddPR("org/api", "h", "main", "t")
	first := fetchPR(t, s, "1")
	_ = n
	e.gh.AddComment("org/api", 1, fake.User{Login: login}, "hi")
	second := fetchPR(t, s, "1")
	evs, err := github.NewDiffer("my-bot").Diff(&first, second)
	require.NoError(t, err)
	require.Len(t, evs, 1)
	return evs[0].Actor
}

func TestTrustThreshold(t *testing.T) {
	for _, tc := range []struct {
		role      string
		threshold string
		untrusted bool
	}{
		{"none", "", true},
		{"read", "", true},
		{"triage", "", true},
		{"write", "", false},
		{"maintain", "", false},
		{"admin", "", false},
		{"triage", "triage", false},
		{"read", "triage", true},
		{"maintain", "admin", true},
		{"admin", "admin", false},
	} {
		t.Run(tc.role+">="+tc.threshold, func(t *testing.T) {
			e := newEnv(t)
			e.gh.SetPermission("org/api", "Eve", tc.role)
			s := trustSource(e, e.c, github.Trusted{Permission: tc.threshold})
			require.Equal(t, core.Actor{Login: "eve", Untrusted: tc.untrusted},
				commentActor(t, s, e, "eve"), "lookups ignore the case of the login")
		})
	}
}

func TestTrustListedLoginNeedsNoLookup(t *testing.T) {
	e := newEnv(t)
	s := trustSource(e, e.c, github.Trusted{Logins: []string{"Mallory"}})
	require.Equal(t, core.Actor{Login: "mallory"}, commentActor(t, s, e, "mallory"))
	for _, r := range e.gh.Requests() {
		require.NotContains(t, r, "collaborators")
	}
}

func TestTrustBotsAndOrcCommentsAreNotLookedUp(t *testing.T) {
	e := newEnv(t)
	s := trustSource(e, e.c, github.Trusted{})
	e.gh.AddPR("org/api", "h", "main", "t")
	first := fetchPR(t, s, "1")
	e.gh.AddComment("org/api", 1, fake.User{Login: "my-bot"}, "hi")
	e.gh.AddComment("org/api", 1, fake.User{Login: "dependabot", Bot: true}, "hi")
	second := fetchPR(t, s, "1")
	evs, err := github.NewDiffer("my-bot").Diff(&first, second)
	require.NoError(t, err)
	require.Len(t, evs, 2)
	for _, ev := range evs {
		require.True(t, ev.Actor.Bot)
		require.False(t, ev.Actor.Untrusted)
	}
	for _, r := range e.gh.Requests() {
		require.NotContains(t, r, "collaborators")
	}
}

func TestTrustCache(t *testing.T) {
	e := newEnv(t)
	e.gh.SetPermission("org/api", "eve", "write")
	s := trustSource(e, e.c, github.Trusted{})
	lookups := func() int {
		n := 0
		for _, r := range e.gh.Requests() {
			if strings.Contains(r, "collaborators") {
				n++
			}
		}
		return n
	}
	e.gh.AddPR("org/api", "h", "main", "t")
	e.gh.AddComment("org/api", 1, fake.User{Login: "eve"}, "a")
	require.False(t, fetchActor(t, s).Untrusted)
	require.Equal(t, 1, lookups())

	e.gh.SetPermission("org/api", "eve", "read")
	e.clock.Advance(4 * time.Minute)
	require.False(t, fetchActor(t, s).Untrusted, "cached")
	require.Equal(t, 1, lookups())

	e.clock.Advance(2 * time.Minute)
	require.True(t, fetchActor(t, s).Untrusted, "expired")
	require.Equal(t, 2, lookups())
}

func fetchActor(t *testing.T, s *github.Source) core.Actor {
	t.Helper()
	snap := fetchPR(t, s, "1")
	empty := core.EntitySnapshot{Ref: snap.Ref, Data: map[string]any{"repo": "org/api", "number": 1, "state": "open", "reviews": []any{}, "comments": []any{}, "labels": []any{}}, TakenAt: snap.TakenAt}
	evs, err := github.NewDiffer("my-bot").Diff(&empty, snap)
	require.NoError(t, err)
	require.Len(t, evs, 1)
	return evs[0].Actor
}

// flaky fails permission lookups while down is set.
type flaky struct{ down *bool }

func (f flaky) RoundTrip(r *http.Request) (*http.Response, error) {
	if *f.down && strings.Contains(r.URL.Path, "collaborators") {
		return nil, errors.New("boom")
	}
	return http.DefaultTransport.RoundTrip(r)
}

func TestTrustErrorIsUntrustedAndNotCached(t *testing.T) {
	e := newEnv(t)
	e.gh.SetPermission("org/api", "eve", "write")
	e.gh.AddPR("org/api", "h", "main", "t")
	e.gh.AddComment("org/api", 1, fake.User{Login: "eve"}, "a")
	down := true
	c := github.NewClient(e.gh.Server().URL, "tok", &http.Client{Transport: flaky{&down}})
	s := trustSource(e, c, github.Trusted{})
	require.True(t, fetchActor(t, s).Untrusted, "a failed lookup is untrusted")
	down = false
	require.False(t, fetchActor(t, s).Untrusted, "the failure was not cached")
}

func TestUntrustedReviewIsNotAnApproval(t *testing.T) {
	e := newEnv(t)
	e.gh.SetPermission("org/api", "boss", "admin")
	s := trustSource(e, e.c, github.Trusted{})
	e.gh.AddPR("org/api", "h", "main", "t")
	first := fetchPR(t, s, "1")
	e.gh.AddReview("org/api", 1, fake.User{Login: "outsider"}, "APPROVED", "lgtm")
	e.gh.AddReview("org/api", 1, fake.User{Login: "boss"}, "APPROVED", "ok")
	evs, err := github.NewDiffer("my-bot").Diff(&first, fetchPR(t, s, "1"))
	require.NoError(t, err)
	require.Len(t, evs, 2)
	require.Equal(t, core.Actor{Login: "outsider", Untrusted: true}, evs[0].Actor)
	require.Equal(t, core.Actor{Login: "boss"}, evs[1].Actor)
}
