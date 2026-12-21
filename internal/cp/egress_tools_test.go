package cp_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/store/memory"
)

// seenProxy keeps the grant Prepare was called with.
type seenProxy struct {
	base *url.URL
	seen []core.JobGrant
}

func (p *seenProxy) Prepare(_ context.Context, _ string, access core.JobGrant, req *http.Request) error {
	p.seen = append(p.seen, access)
	cp.Target(p.base, req)
	return nil
}

type workerTools map[string]map[string][]string

func (w workerTools) WorkerToolProxies(workerID, tool string) ([]string, bool) {
	p, ok := w[workerID][tool]
	return p, ok
}

func TestEgressToolCalls(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	t.Cleanup(srv.Close)
	base, err := url.Parse(srv.URL)
	require.NoError(t, err)
	jobs := memory.NewJobs()
	put := func(id, worker, params string) {
		require.NoError(t, jobs.Put(ctx, core.Job{ID: id, Worker: worker, Params: json.RawMessage(params)}))
	}
	put("j1", "e1", `{"tools":{"jira.read":{"project":"A","n":1},"loki.logs":{}}}`)
	put("other", "e2", `{"tools":{"jira.read":{"project":"A","n":1}}}`)
	put("done", "e1", `{"tools":{"jira.read":{"project":"A","n":1}}}`)
	put("none", "e1", `{}`)
	_, err = jobs.SetResult(ctx, "done", core.JobResult{Status: core.JobOK})
	require.NoError(t, err)

	p := &seenProxy{base: base}
	e := cp.NewEgress(map[string]cp.Proxy{"jira": p, "github": p, "loki": p}, nil, nil).
		WithTools(jobs, workerTools{"e1": {"loki.logs": {"loki"}}}, map[string][]string{"jira.read": {"jira"}})

	call := func(job, tool, proxy string, params map[string]any) int {
		t.Helper()
		g := core.JobGrant{Job: job, Tool: tool, Access: map[string]map[string]any{proxy: params}}
		resp, err := e.Egress(ctx, "e1", proxy, g, httptest.NewRequest("GET", "/x", nil))
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		return resp.StatusCode
	}
	same := map[string]any{"n": 1.0, "project": "A"}

	require.Equal(t, 200, call("j1", "jira.read", "jira", same), "granted, equal parameters, declared proxy")
	require.Len(t, p.seen, 1)
	require.Equal(t, "j1", p.seen[0].Job)
	require.Equal(t, "jira.read", p.seen[0].Tool)
	require.Equal(t, map[string]map[string]any{"jira": same}, p.seen[0].Access)
	require.Equal(t, 200, call("j1", "loki.logs", "loki", map[string]any{}), "a tool of the worker's registration")

	for name, code := range map[string]int{
		"unknown job":         call("nope", "jira.read", "jira", same),
		"finished job":        call("done", "jira.read", "jira", same),
		"job of another":      call("other", "jira.read", "jira", same),
		"ungranted tool":      call("none", "jira.read", "jira", same),
		"other parameters":    call("j1", "jira.read", "jira", map[string]any{"project": "B", "n": 1.0}),
		"undeclared proxy":    call("j1", "jira.read", "github", same),
		"worker's undeclared": call("j1", "loki.logs", "jira", map[string]any{}),
		"unreported tool":     call("j1", "jira.write", "jira", same),
	} {
		require.Equal(t, http.StatusForbidden, code, name)
	}
	require.Len(t, p.seen, 2, "a refused call never reaches Prepare")

	bare := cp.NewEgress(map[string]cp.Proxy{"jira": p}, nil, nil)
	resp, err := bare.Egress(ctx, "e1", "jira", core.JobGrant{Job: "j1", Tool: "jira.read"}, httptest.NewRequest("GET", "/x", nil))
	require.NoError(t, err)
	require.Equal(t, http.StatusForbidden, resp.StatusCode, "no tool check set: refused")
}
