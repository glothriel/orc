// Package capabilities holds the capabilities an agent node can grant: extra
// MCP tools that run in the edge process.
package capabilities

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"orc/internal/core"
)

// MaxCILogsBytes is the largest answer of the ci_failed_logs tool.
const MaxCILogsBytes = 1 << 20

// perJobOverhead is reserved in a job's share for its heading and the
// truncation marker.
const perJobOverhead = 512

const jobsPageSize = 100

var (
	runURLPattern = regexp.MustCompile(`^https://[^/]+/([^/]+)/([^/]+)/actions/runs/(\d+)(?:/|$)`)
	runIDPattern  = regexp.MustCompile(`^\d+$`)
	repoPattern   = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
)

// CILogs is the capability github.ci-logs: the tool ci_failed_logs returns
// the logs of the failed jobs of the granted GitHub workflow runs. It uses
// only the edge's egress tunnel, so it works with every sandbox driver.
type CILogs struct {
	Tunnel core.EgressTunnel
	// Proxy is the name of the CP's proxy that reaches the GitHub API.
	Proxy string
	// Redirects fetches the signed URL the logs endpoint redirects to; it
	// must not follow redirects itself and carries no credentials.
	// nil: a plain client.
	Redirects *http.Client
}

var _ core.Capability = CILogs{}

// Name is the name in `capabilities`.
func (CILogs) Name() string { return "github.ci-logs" }

type ciLogsParams struct {
	Repo string          `json:"repo"`
	Runs json.RawMessage `json:"runs"`
}

// Tools returns ci_failed_logs for the runs in params.
func (c CILogs) Tools(params json.RawMessage) ([]core.CapabilityTool, error) {
	var p ciLogsParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("github.ci-logs: parameters: %w", err)
	}
	if !repoPattern.MatchString(p.Repo) || strings.Contains(p.Repo, "..") {
		return nil, fmt.Errorf("github.ci-logs: repo %q is not owner/name", p.Repo)
	}
	runs, err := parseRuns(p.Repo, p.Runs)
	if err != nil {
		return nil, err
	}
	granted := &ciLogsTool{c: c, repo: p.Repo, runs: runs}
	return []core.CapabilityTool{{
		Name: "ci_failed_logs",
		Description: "Returns the logs of the failed jobs of the failed GitHub workflow runs of this pull request, " +
			"each headed by workflow and job; long logs keep their end. " +
			"Optional run: one run's URL or id, to read only that run.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"run":{"type":"string","description":"URL or id of one granted run"}},"additionalProperties":false}`),
		Call:        granted.call,
	}}, nil
}

// parseRuns reads run ids from the run URLs: a list of URL strings or of
// objects with a url (the failed list of a github.pr_ci_failed event).
func parseRuns(repo string, raw json.RawMessage) ([]int64, error) {
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return nil, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("github.ci-logs: runs must be a list: %w", err)
	}
	var ids []int64
	for _, it := range items {
		var u string
		if err := json.Unmarshal(it, &u); err != nil {
			var obj struct {
				URL string `json:"url"`
			}
			if err := json.Unmarshal(it, &obj); err != nil {
				return nil, fmt.Errorf("github.ci-logs: a run is a URL or an object with url: %w", err)
			}
			u = obj.URL
		}
		id, err := runFromURL(repo, u)
		if err != nil {
			return nil, fmt.Errorf("github.ci-logs: %w", err)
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

// runFromURL returns the run id of a run URL of repo.
func runFromURL(repo, raw string) (int64, error) {
	m := runURLPattern.FindStringSubmatch(raw)
	if m == nil {
		return 0, fmt.Errorf("%q is not a GitHub workflow run URL", raw)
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

type ciLogsTool struct {
	c    CILogs
	repo string
	runs []int64
}

type ciJob struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	WorkflowName string `json:"workflow_name"`
	Conclusion   string `json:"conclusion"`
}

func (t *ciLogsTool) call(ctx context.Context, args json.RawMessage) (string, error) {
	var in struct {
		Run string `json:"run"`
	}
	if len(bytes.TrimSpace(args)) > 0 {
		if err := json.Unmarshal(args, &in); err != nil {
			return "", fmt.Errorf("arguments: %w", err)
		}
	}
	runs := t.runs
	if in.Run != "" {
		id, err := t.requested(in.Run)
		if err != nil {
			return "", err
		}
		runs = []int64{id}
	}
	var jobs []ciJob
	for _, run := range runs {
		js, err := t.failedJobs(ctx, run)
		if err != nil {
			return "", err
		}
		jobs = append(jobs, js...)
	}
	if len(jobs) == 0 {
		return "", nil
	}
	limit := max(MaxCILogsBytes/len(jobs)-perJobOverhead, 0)
	var out strings.Builder
	for _, j := range jobs {
		logs, cut, err := t.jobLogs(ctx, j.ID, limit)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&out, "=== %s / %s ===\n", j.WorkflowName, j.Name)
		if cut > 0 {
			fmt.Fprintf(&out, "[... %d bytes of the start of this log were cut ...]\n", cut)
		}
		out.Write(logs)
		if !bytes.HasSuffix(logs, []byte("\n")) {
			out.WriteString("\n")
		}
	}
	return out.String(), nil
}

// requested resolves the run argument; it must be granted.
func (t *ciLogsTool) requested(arg string) (int64, error) {
	var id int64
	if runIDPattern.MatchString(arg) {
		n, err := strconv.ParseInt(arg, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("run %q: %w", arg, err)
		}
		id = n
	} else {
		n, err := runFromURL(t.repo, arg)
		if err != nil {
			return 0, err
		}
		id = n
	}
	if !containsID(t.runs, id) {
		return 0, fmt.Errorf("run %d is not granted to this agent", id)
	}
	return id, nil
}

func (t *ciLogsTool) failedJobs(ctx context.Context, run int64) ([]ciJob, error) {
	var failed []ciJob
	for page := 1; ; page++ {
		path := fmt.Sprintf("/repos/%s/actions/runs/%d/jobs?per_page=%d&page=%d", t.repo, run, jobsPageSize, page)
		body, err := t.get(ctx, path, fmt.Sprintf("run %d", run))
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(io.LimitReader(body, 16<<20))
		_ = body.Close()
		if err != nil {
			return nil, fmt.Errorf("run %d: reading jobs: %w", run, err)
		}
		var resp struct {
			Jobs []ciJob `json:"jobs"`
		}
		if err := json.Unmarshal(data, &resp); err != nil {
			return nil, fmt.Errorf("run %d: decoding jobs: %w", run, err)
		}
		for _, j := range resp.Jobs {
			if j.Conclusion == "failure" || j.Conclusion == "timed_out" {
				failed = append(failed, j)
			}
		}
		if len(resp.Jobs) < jobsPageSize {
			return failed, nil
		}
	}
}

// get sends one request through the tunnel and returns the body of a 200.
func (t *ciLogsTool) get(ctx context.Context, path, what string) (io.ReadCloser, error) {
	resp, err := t.roundTrip(ctx, path)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusOK {
		return resp.Body, nil
	}
	defer func() { _ = resp.Body.Close() }()
	return nil, t.statusError(resp, what)
}

func (t *ciLogsTool) roundTrip(ctx context.Context, path string) (*http.Response, error) {
	u, err := url.Parse(path)
	if err != nil {
		return nil, fmt.Errorf("request %s: %w", path, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("request: %w", err)
	}
	resp, err := t.c.Tunnel.RoundTrip(ctx, t.c.Proxy, core.SandboxAccess{Egress: map[string]map[string]any{t.c.Proxy: {"repo": t.repo}}}, req)
	if err != nil {
		return nil, fmt.Errorf("proxy %s: %w", t.c.Proxy, err)
	}
	return resp, nil
}

func (t *ciLogsTool) statusError(resp *http.Response, what string) error {
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	text := strings.TrimSpace(string(msg))
	switch {
	case resp.StatusCode == http.StatusNotFound && strings.Contains(text, "no proxy"):
		return fmt.Errorf("the %s proxy is not configured on the control plane", t.c.Proxy)
	case resp.StatusCode == http.StatusNotFound:
		return fmt.Errorf("%s not found (or its logs expired)", what)
	case resp.StatusCode == http.StatusForbidden:
		return fmt.Errorf("%s: forbidden by the control plane or GitHub: %s", what, text)
	default:
		return fmt.Errorf("%s: GitHub answered %d: %s", what, resp.StatusCode, text)
	}
}

// jobLogs returns the last limit bytes of a job's log and how many bytes
// were cut from its start.
func (t *ciLogsTool) jobLogs(ctx context.Context, job int64, limit int) ([]byte, int, error) {
	what := fmt.Sprintf("logs of job %d", job)
	resp, err := t.roundTrip(ctx, fmt.Sprintf("/repos/%s/actions/jobs/%d/logs", t.repo, job))
	if err != nil {
		return nil, 0, err
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		loc := resp.Header.Get("Location")
		_ = resp.Body.Close()
		resp, err = t.follow(ctx, loc)
		if err != nil {
			return nil, 0, fmt.Errorf("%s: %w", what, err)
		}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, 0, t.statusError(resp, what)
	}
	return tail(resp.Body, limit)
}

// follow fetches the redirect target with a plain client: no credentials.
func (t *ciLogsTool) follow(ctx context.Context, loc string) (*http.Response, error) {
	u, err := url.Parse(loc)
	if err != nil || u.Scheme != "https" && u.Scheme != "http" {
		return nil, errors.New("the logs redirect has no usable location")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("request: %w", err)
	}
	client := t.c.Redirects
	if client == nil {
		client = &http.Client{Timeout: 2 * time.Minute}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetching the logs: %w", err)
	}
	return resp, nil
}

// tail reads r keeping only its last limit bytes (from a line start when
// bytes were cut); cut is the number of bytes dropped.
func tail(r io.Reader, limit int) ([]byte, int, error) {
	var buf []byte
	total := 0
	chunk := make([]byte, 32<<10)
	for {
		n, err := r.Read(chunk)
		buf = append(buf, chunk[:n]...)
		total += n
		if len(buf) > 2*limit+len(chunk) {
			buf = append([]byte(nil), buf[len(buf)-limit:]...)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, 0, fmt.Errorf("reading the log: %w", err)
		}
	}
	if len(buf) > limit {
		buf = buf[len(buf)-limit:]
		if i := bytes.IndexByte(buf, '\n'); i >= 0 && i < len(buf)-1 {
			buf = buf[i+1:]
		}
	}
	return buf, total - len(buf), nil
}
