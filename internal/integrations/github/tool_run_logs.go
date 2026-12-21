package github

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"orc/internal/core"
)

// RunLogsTool is the name of the tool with the tool
// workflow_run_logs.
const RunLogsTool = "github.workflow-run-logs"

var (
	runURLPattern = regexp.MustCompile(`^https://[^/]+/([^/]+)/([^/]+)/actions/runs/(\d+)(?:/|$)`)
	runIDPattern  = regexp.MustCompile(`^\d+$`)
	repoPattern   = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
)

// WorkflowRunLogs is the tool github.workflow-run-logs: the tool
// workflow_run_logs returns the logs of the jobs of the granted GitHub
// workflow runs. It uses only the worker's egress tunnel, so it works with
// every sandbox driver.
type WorkflowRunLogs struct {
	Tunnel core.EgressTunnel
	// Proxy is the name of the CP's proxy that reaches the GitHub API.
	Proxy string
	// Redirects: see LogReader.Redirects.
	Redirects *http.Client
}

var _ core.Tool = WorkflowRunLogs{}

// Name is the name in `tools`.
func (WorkflowRunLogs) Name() string { return RunLogsTool }

type runLogsParams struct {
	Repo string          `json:"repo"`
	Runs json.RawMessage `json:"runs"`
}

// MCPTools returns workflow_run_logs for the runs in params.
func (c WorkflowRunLogs) MCPTools(params json.RawMessage) ([]core.MCPTool, error) {
	var p runLogsParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("%s: parameters: %w", RunLogsTool, err)
	}
	if !repoPattern.MatchString(p.Repo) || strings.Contains(p.Repo, "..") {
		return nil, fmt.Errorf("%s: repo %q is not owner/name", RunLogsTool, p.Repo)
	}
	runs, err := parseRuns(p.Repo, p.Runs)
	if err != nil {
		return nil, err
	}
	granted := &runLogsTool{repo: p.Repo, runs: runs}
	granted.reader = LogReader{
		Proxy:     c.Proxy,
		Redirects: c.Redirects,
		Get: func(ctx context.Context, path string) (*http.Response, error) {
			u, err := url.Parse(path)
			if err != nil {
				return nil, fmt.Errorf("request %s: %w", path, err)
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), http.NoBody)
			if err != nil {
				return nil, fmt.Errorf("request: %w", err)
			}
			access := core.JobGrant{Access: map[string]map[string]any{c.Proxy: {"repo": p.Repo}}}
			return c.Tunnel.RoundTrip(ctx, c.Proxy, access, req)
		},
	}
	return []core.MCPTool{{
		Name: "workflow_run_logs",
		Description: "Returns the logs of the jobs of the GitHub workflow runs granted to you, " +
			"each headed by workflow and job; long logs keep their end. " +
			"Optional run: one run's URL or id, to read only that run. " +
			"Optional job: a job id or name, to read only that job. " +
			"Optional failed_only: only the failed jobs (failure, timed_out).",
		InputSchema: json.RawMessage(`{"type":"object","properties":{` +
			`"run":{"type":"string","description":"URL or id of one granted run"},` +
			`"job":{"type":"string","description":"id or name of one job"},` +
			`"failed_only":{"type":"boolean","description":"only the failed jobs"}},"additionalProperties":false}`),
		Call: granted.call,
	}}, nil
}

// parseRuns reads run ids from the run URLs or ids: a list of strings or of
// objects with a url (the failed list of a github.pr_ci_failed event).
func parseRuns(repo string, raw json.RawMessage) ([]int64, error) {
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return nil, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("%s: runs must be a list: %w", RunLogsTool, err)
	}
	var ids []int64
	for _, it := range items {
		var u string
		if err := json.Unmarshal(it, &u); err != nil {
			var obj struct {
				URL string `json:"url"`
			}
			if err := json.Unmarshal(it, &obj); err != nil {
				return nil, fmt.Errorf("%s: a run is a URL, an id or an object with url: %w", RunLogsTool, err)
			}
			u = obj.URL
		}
		id, err := runRef(repo, u)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", RunLogsTool, err)
		}
		if !containsID(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func containsID(ids []int64, id int64) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

// runRef returns the run id of a run id or a run URL of repo.
func runRef(repo, raw string) (int64, error) {
	if runIDPattern.MatchString(raw) {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("run %q: %w", raw, err)
		}
		return id, nil
	}
	m := runURLPattern.FindStringSubmatch(raw)
	if m == nil {
		return 0, fmt.Errorf("%q is not a GitHub workflow run URL or id", raw)
	}
	if !strings.EqualFold(m[1]+"/"+m[2], repo) {
		return 0, fmt.Errorf("run %q belongs to another repository than %s", raw, repo)
	}
	id, err := strconv.ParseInt(m[3], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("run %q: %w", raw, err)
	}
	return id, nil
}

type runLogsTool struct {
	reader LogReader
	repo   string
	runs   []int64
}

func (t *runLogsTool) call(ctx context.Context, args json.RawMessage) (string, error) {
	var in struct {
		Run        string `json:"run"`
		Job        string `json:"job"`
		FailedOnly bool   `json:"failed_only"`
	}
	if len(bytes.TrimSpace(args)) > 0 {
		if err := json.Unmarshal(args, &in); err != nil {
			return "", fmt.Errorf("arguments: %w", err)
		}
	}
	runs := t.runs
	if in.Run != "" {
		id, err := runRef(t.repo, in.Run)
		if err != nil {
			return "", err
		}
		if !containsID(t.runs, id) {
			return "", fmt.Errorf("run %d is not granted to this agent", id)
		}
		runs = []int64{id}
	}
	out, _, err := t.reader.Read(ctx, t.repo, runs, RunLogOptions{FailedOnly: in.FailedOnly, Job: in.Job})
	return out, err
}

// Proxies is the proxy the tool reads the logs through.
func (c WorkflowRunLogs) Proxies() []string { return []string{c.Proxy} }
