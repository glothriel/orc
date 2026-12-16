package fake_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/integrations/github/fake"
	sysmem "orc/internal/sys/memory"
)

type issueEvent struct {
	Event string `json:"event"`
	Actor struct {
		Login string `json:"login"`
	} `json:"actor"`
	Label struct {
		Name string `json:"name"`
	} `json:"label"`
}

func listEvents(t *testing.T, srv *httptest.Server, path string) []issueEvent {
	t.Helper()
	resp, err := http.Get(srv.URL + path)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	var out []issueEvent
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))
	return out
}

func TestUnlabeledEvents(t *testing.T) {
	clock := sysmem.NewClock(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC))
	gh := fake.New(clock, "bot", "")
	srv := httptest.NewServer(gh.Handler())
	defer srv.Close()
	n := gh.AddIssue("org/api", "t", "b")
	path := "/repos/org/api/issues/1/events"
	require.Equal(t, 1, n)

	gh.AddLabel("org/api", n, fake.User{Login: "alice"}, "agent")
	gh.RemoveLabel("org/api", n, "agent", fake.User{Login: "bob"})
	gh.AddLabel("org/api", n, fake.User{Login: "carol"}, "agent")
	require.NoError(t, gh.Remove(context.Background(), "org/api", n, []string{"agent", "missing"}))

	evs := listEvents(t, srv, path)
	var got []string
	for _, e := range evs {
		got = append(got, e.Event+":"+e.Label.Name+":"+e.Actor.Login)
	}
	require.Equal(t, []string{
		"labeled:agent:alice", "unlabeled:agent:bob", "labeled:agent:carol", "unlabeled:agent:bot",
	}, got)

	req, err := http.NewRequest(http.MethodDelete, srv.URL+"/repos/org/api/issues/1/labels/agent", nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusNotFound, resp.StatusCode, "no unlabeled event for a missing label")
	require.Len(t, listEvents(t, srv, path), 4)

	clock.Advance(time.Hour)
	gh.DelayLabelEvents(time.Minute)
	gh.AddLabel("org/api", n, fake.User{Login: "dave"}, "x")
	gh.RemoveLabel("org/api", n, "x", fake.User{Login: "dave"})
	require.Len(t, listEvents(t, srv, path), 4, "both kinds lag")
	clock.Advance(time.Minute)
	require.Len(t, listEvents(t, srv, path), 6)
}
