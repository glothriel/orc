package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// MaxRunLogsBytes is the largest answer of a log reader.
const MaxRunLogsBytes = 1 << 20

// perJobOverhead is reserved in a job's share for its heading and the
// truncation marker.
const perJobOverhead = 512

const jobsPageSize = 100

// RunJob is a job of a GitHub workflow run whose log was read.
type RunJob struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Workflow   string `json:"workflow"`
	Conclusion string `json:"conclusion"`
}

// RunLogOptions selects the jobs to read.
type RunLogOptions struct {
	// FailedOnly keeps the jobs with the conclusion failure or timed_out.
	FailedOnly bool
	// Job is a job id or name; empty: every job.
	Job string
}

// LogReader reads the logs of the jobs of GitHub workflow runs through a
// transport function: the egress tunnel on a worker, the REST client's token
// on the control plane.
type LogReader struct {
	// Get sends one GET of an API path (with its query) and returns the
	// response without following redirects.
	Get func(ctx context.Context, path string) (*http.Response, error)
	// Proxy names the proxy behind Get, for the error of an unconfigured one;
	// empty: none.
	Proxy string
	// Redirects fetches the signed URL the logs endpoint redirects to; it
	// must not follow redirects itself and carries no credentials.
	// nil: a plain client.
	Redirects *http.Client
}

// Read returns the logs of the selected jobs of the runs of repo, each headed
// by workflow and job, within MaxRunLogsBytes, and the jobs it read.
func (r LogReader) Read(ctx context.Context, repo string, runs []int64, opt RunLogOptions) (string, []RunJob, error) {
	var jobs []RunJob
	for _, run := range runs {
		js, err := r.jobs(ctx, repo, run, opt)
		if err != nil {
			return "", nil, err
		}
		jobs = append(jobs, js...)
	}
	if len(jobs) == 0 {
		return "", nil, nil
	}
	limit := max(MaxRunLogsBytes/len(jobs)-perJobOverhead, 0)
	var out strings.Builder
	for _, j := range jobs {
		logs, cut, err := r.jobLogs(ctx, repo, j.ID, limit)
		if err != nil {
			return "", nil, err
		}
		fmt.Fprintf(&out, "=== %s / %s ===\n", j.Workflow, j.Name)
		if cut > 0 {
			fmt.Fprintf(&out, "[... %d bytes of the start of this log were cut ...]\n", cut)
		}
		out.Write(logs)
		if !bytes.HasSuffix(logs, []byte("\n")) {
			out.WriteString("\n")
		}
	}
	return out.String(), jobs, nil
}

func (r LogReader) jobs(ctx context.Context, repo string, run int64, opt RunLogOptions) ([]RunJob, error) {
	var picked []RunJob
	for page := 1; ; page++ {
		path := fmt.Sprintf("/repos/%s/actions/runs/%d/jobs?per_page=%d&page=%d", repo, run, jobsPageSize, page)
		what := fmt.Sprintf("run %d", run)
		resp, err := r.get(ctx, path)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			defer func() { _ = resp.Body.Close() }()
			return nil, r.statusError(resp, what)
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		_ = resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("run %d: reading jobs: %w", run, err)
		}
		var body struct {
			Jobs []struct {
				ID           int64  `json:"id"`
				Name         string `json:"name"`
				WorkflowName string `json:"workflow_name"`
				Conclusion   string `json:"conclusion"`
			} `json:"jobs"`
		}
		if err := json.Unmarshal(data, &body); err != nil {
			return nil, fmt.Errorf("run %d: decoding jobs: %w", run, err)
		}
		for _, j := range body.Jobs {
			if opt.FailedOnly && j.Conclusion != "failure" && j.Conclusion != "timed_out" {
				continue
			}
			if opt.Job != "" && opt.Job != strconv.FormatInt(j.ID, 10) && opt.Job != j.Name {
				continue
			}
			picked = append(picked, RunJob{ID: j.ID, Name: j.Name, Workflow: j.WorkflowName, Conclusion: j.Conclusion})
		}
		if len(body.Jobs) < jobsPageSize {
			return picked, nil
		}
	}
}

func (r LogReader) get(ctx context.Context, path string) (*http.Response, error) {
	if _, err := url.Parse(path); err != nil {
		return nil, fmt.Errorf("request %s: %w", path, err)
	}
	resp, err := r.Get(ctx, path)
	if err != nil {
		if r.Proxy != "" {
			return nil, fmt.Errorf("proxy %s: %w", r.Proxy, err)
		}
		return nil, err
	}
	return resp, nil
}

func (r LogReader) statusError(resp *http.Response, what string) error {
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	text := strings.TrimSpace(string(msg))
	switch {
	case resp.StatusCode == http.StatusNotFound && strings.Contains(text, "no proxy"):
		return fmt.Errorf("the %s proxy is not configured on the control plane", r.Proxy)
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
func (r LogReader) jobLogs(ctx context.Context, repo string, job int64, limit int) ([]byte, int, error) {
	what := fmt.Sprintf("logs of job %d", job)
	resp, err := r.get(ctx, fmt.Sprintf("/repos/%s/actions/jobs/%d/logs", repo, job))
	if err != nil {
		return nil, 0, err
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		loc := resp.Header.Get("Location")
		_ = resp.Body.Close()
		resp, err = r.follow(ctx, loc)
		if err != nil {
			return nil, 0, fmt.Errorf("%s: %w", what, err)
		}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, 0, r.statusError(resp, what)
	}
	return tail(resp.Body, limit)
}

// follow fetches the redirect target with a plain client: no credentials.
func (r LogReader) follow(ctx context.Context, loc string) (*http.Response, error) {
	u, err := url.Parse(loc)
	if err != nil || u.Scheme != "https" && u.Scheme != "http" {
		return nil, errors.New("the logs redirect has no usable location")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("request: %w", err)
	}
	client := r.Redirects
	if client == nil {
		client = &http.Client{Timeout: 2 * time.Minute}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetching the logs: %w", err)
	}
	return resp, nil
}

// tail reads rd keeping only its last limit bytes (from a line start when
// bytes were cut); cut is the number of bytes dropped.
func tail(rd io.Reader, limit int) ([]byte, int, error) {
	var buf []byte
	total := 0
	chunk := make([]byte, 32<<10)
	for {
		n, err := rd.Read(chunk)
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
