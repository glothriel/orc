package github

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"orc/internal/core"
)

type fakeTunnel struct {
	handler  func(path string) (int, string, http.Header)
	requests []string
	accesses []core.JobGrant
}

func (f *fakeTunnel) RoundTrip(_ context.Context, service string, access core.JobGrant, req *http.Request) (*http.Response, error) {
	f.accesses = append(f.accesses, access)
	f.requests = append(f.requests, service+" "+req.URL.RequestURI())
	code, body, h := f.handler(req.URL.Path)
	if h == nil {
		h = http.Header{}
	}
	return &http.Response{StatusCode: code, Header: h, Body: io.NopCloser(strings.NewReader(body))}, nil
}

// ToolRoundTrip records the grant the CP would build from the tool call in ctx.
func (f *fakeTunnel) ToolRoundTrip(ctx context.Context, proxy string, req *http.Request) (*http.Response, error) {
	tc, _ := core.ToolCallFrom(ctx)
	var params map[string]any
	_ = json.Unmarshal(tc.Params, &params)
	return f.RoundTrip(ctx, proxy, core.JobGrant{Job: tc.Job, Tool: tc.Tool, Access: map[string]map[string]any{proxy: params}}, req)
}

func tool(t *testing.T, c WorkflowRunLogs, params string) core.MCPTool {
	t.Helper()
	tools, err := c.MCPTools(json.RawMessage(params))
	if err != nil {
		t.Fatal(err)
	}
	return tools[0]
}

const runParams = `{"repo":"o/r","runs":[{"workflow":"CI","conclusion":"failure","url":"https://github.com/o/r/actions/runs/7"}]}`

func jobsBody() string {
	return `{"jobs":[{"id":1,"name":"build","workflow_name":"CI","conclusion":"success"},{"id":2,"name":"test","workflow_name":"CI","conclusion":"failure"}]}`
}

func jobsHandler(p string) (int, string, http.Header) {
	switch p {
	case "/repos/o/r/actions/runs/7/jobs":
		return 200, jobsBody(), nil
	case "/repos/o/r/actions/jobs/1/logs":
		return 200, "built\n", nil
	case "/repos/o/r/actions/jobs/2/logs":
		return 200, "boom\n", nil
	}
	return 404, "", nil
}

func call(t *testing.T, args string) (string, *fakeTunnel, error) {
	t.Helper()
	ft := &fakeTunnel{handler: jobsHandler}
	out, err := tool(t, WorkflowRunLogs{Tunnel: ft, Proxy: "gh-logs"}, runParams).Call(core.WithToolCall(context.Background(), core.ToolCall{Job: "j1", Tool: RunLogsTool, Params: json.RawMessage(runParams)}), json.RawMessage(args))
	return out, ft, err
}

func TestRunLogsAllJobs(t *testing.T) {
	out, ft, err := call(t, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if out != "=== CI / build ===\nbuilt\n=== CI / test ===\nboom\n" {
		t.Fatalf("got %q", out)
	}
	for _, r := range ft.requests {
		if !strings.HasPrefix(r, "gh-logs ") {
			t.Fatalf("request %s", r)
		}
	}
	for _, a := range ft.accesses {
		if a.Access["gh-logs"]["repo"] != "o/r" || len(a.Access) != 1 {
			t.Fatalf("access %+v names the proxy and the repo", a)
		}
	}
}

func TestRunLogsFailedOnlyAndJob(t *testing.T) {
	for args, want := range map[string]string{
		`{"failed_only":true}`:               "=== CI / test ===\nboom\n",
		`{"job":"build"}`:                    "=== CI / build ===\nbuilt\n",
		`{"job":"2"}`:                        "=== CI / test ===\nboom\n",
		`{"job":"build","failed_only":true}`: "",
	} {
		out, ft, err := call(t, args)
		if err != nil || out != want {
			t.Fatalf("%s: out %q err %v", args, out, err)
		}
		for _, r := range ft.requests {
			if strings.Contains(r, "jobs/1/") && !strings.Contains(args, "build") || strings.Contains(r, "jobs/1/") && strings.Contains(args, "failed_only") {
				t.Fatalf("%s: request %s", args, r)
			}
		}
	}
}

func TestRunLogsRunScoping(t *testing.T) {
	ft := &fakeTunnel{handler: func(string) (int, string, http.Header) { return 200, `{"jobs":[]}`, nil }}
	c := tool(t, WorkflowRunLogs{Tunnel: ft, Proxy: "gh-logs"}, runParams)
	for _, arg := range []string{`{"run":"8"}`, `{"run":"https://github.com/x/y/actions/runs/7"}`, `{"run":"nope"}`} {
		if _, err := c.Call(context.Background(), json.RawMessage(arg)); err == nil {
			t.Fatalf("%s accepted", arg)
		}
	}
	if len(ft.requests) != 0 {
		t.Fatalf("requests made: %v", ft.requests)
	}
	out, err := c.Call(context.Background(), json.RawMessage(`{"run":"7"}`))
	if err != nil || out != "" {
		t.Fatalf("out %q err %v", out, err)
	}
	if _, err := (WorkflowRunLogs{Tunnel: ft, Proxy: "gh-logs"}).MCPTools(json.RawMessage(`{"repo":"o/r","runs":["https://github.com/x/y/actions/runs/7"]}`)); err == nil {
		t.Fatal("foreign run URL granted")
	}
}

func TestRunLogsTruncation(t *testing.T) {
	long := strings.Repeat("line of log\n", 200000)
	ft := &fakeTunnel{handler: func(p string) (int, string, http.Header) {
		if strings.HasSuffix(p, "/jobs") {
			return 200, jobsBody(), nil
		}
		return 200, long + "THE END\n", nil
	}}
	out, err := tool(t, WorkflowRunLogs{Tunnel: ft, Proxy: "gh-logs"}, runParams).Call(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) > MaxRunLogsBytes || !strings.Contains(out, "were cut") || !strings.HasSuffix(out, "THE END\n") {
		t.Fatalf("len %d, marker %v", len(out), strings.Contains(out, "were cut"))
	}
}

func TestRunLogsErrors(t *testing.T) {
	for _, tc := range []struct {
		code int
		body string
		want string
	}{
		{404, "", "not found"},
		{403, "refused", "forbidden"},
		{404, `orc egress: no proxy "gh-logs"`, "not configured"},
	} {
		ft := &fakeTunnel{handler: func(string) (int, string, http.Header) { return tc.code, tc.body, nil }}
		_, err := tool(t, WorkflowRunLogs{Tunnel: ft, Proxy: "gh-logs"}, runParams).Call(context.Background(), nil)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%d: %v", tc.code, err)
		}
	}
}

func TestRunLogsRedirect(t *testing.T) {
	var auth string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		_, _ = io.WriteString(w, "from storage\n")
	}))
	defer target.Close()
	ft := &fakeTunnel{handler: func(p string) (int, string, http.Header) {
		if strings.HasSuffix(p, "/jobs") {
			return 200, jobsBody(), nil
		}
		return 302, "", http.Header{"Location": {target.URL + "/blob"}}
	}}
	out, err := tool(t, WorkflowRunLogs{Tunnel: ft, Proxy: "gh-logs"}, runParams).Call(context.Background(), nil)
	if err != nil || !strings.Contains(out, "from storage") || auth != "" {
		t.Fatalf("out %q err %v auth %q", out, err, auth)
	}
}

func TestRunLogsJobsPaging(t *testing.T) {
	var jobs []string
	for i := 0; i < jobsPageSize; i++ {
		jobs = append(jobs, `{"id":1,"name":"ok","conclusion":"success"}`)
	}
	ft := &fakeTunnel{}
	ft.handler = func(p string) (int, string, http.Header) {
		if !strings.HasSuffix(p, "/jobs") {
			return 200, "x\n", nil
		}
		if len(ft.requests) == 1 {
			return 200, `{"jobs":[` + strings.Join(jobs, ",") + `]}`, nil
		}
		return 200, `{"jobs":[]}`, nil
	}
	if _, err := tool(t, WorkflowRunLogs{Tunnel: ft, Proxy: "gh-logs"}, runParams).Call(context.Background(), json.RawMessage(`{"failed_only":true}`)); err != nil {
		t.Fatal(err)
	}
	if len(ft.requests) != 2 || !strings.Contains(ft.requests[1], "page=2") {
		t.Fatalf("requests %v", ft.requests)
	}
}
