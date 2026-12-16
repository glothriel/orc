package cp_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"orc/internal/core"
	"orc/internal/core/mocks"
	"orc/internal/cp"
	"orc/internal/store/memory"
	sysmemory "orc/internal/sys/memory"
)

type starterFunc func(context.Context, core.StartRequest) (string, error)

func (f starterFunc) Start(ctx context.Context, r core.StartRequest) (string, error) {
	return f(ctx, r)
}

type workersFunc func() []core.WorkerInfo

func (f workersFunc) Workers() []core.WorkerInfo { return f() }

var t0 = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC) //nolint:gochecknoglobals // test apiFixture

// apiFixture is an API over in-memory stores wrapped by the publishing
// decorators, as in the composition root.
type apiFixture struct {
	api          *cp.API
	hub          *cp.Hub
	clock        *sysmemory.Clock
	workflowRuns *memory.WorkflowRuns
	defs         *memory.Workflows
	runs         core.NodeRunStore
	maps         core.MapStore
	jobEvents    core.JobEventStore
	jobs         core.JobStore
	subs         core.SubscriptionStore
	writer       core.WorkflowRunWriter
}

func newAPIFixture(t *testing.T, front http.Handler) *apiFixture {
	t.Helper()
	f := &apiFixture{hub: cp.NewHub(), clock: sysmemory.NewClock(t0), workflowRuns: memory.NewWorkflowRuns(), defs: memory.NewWorkflows()}
	pub := cp.NewPublishing(f.hub, nil)
	f.runs = pub.NodeRuns(memory.NewNodeRuns())
	f.maps = pub.Maps(memory.NewMaps())
	f.jobEvents = pub.JobEvents(memory.NewJobEvents())
	f.jobs = memory.NewJobs()
	f.subs = memory.NewSubscriptions()
	f.writer = pub.WorkflowRuns(f.workflowRuns, f.workflowRuns)
	f.api = cp.NewAPI(cp.APIDeps{
		Starter:       starterFunc(func(context.Context, core.StartRequest) (string, error) { return "x/1", nil }),
		WorkflowRuns:  f.workflowRuns,
		Workflows:     f.defs,
		NodeRuns:      f.runs,
		Maps:          f.maps,
		JobEvents:     f.jobEvents,
		Jobs:          f.jobs,
		Subscriptions: f.subs,
		Workers: workersFunc(func() []core.WorkerInfo {
			return []core.WorkerInfo{{ID: "laptop", Version: "v1", Repos: []string{"org/api"}, Connected: true, ActiveJobs: 1, LastSeen: t0}, {ID: "old"}}
		}),
		Broadcaster: f.hub,
		Clock:       f.clock,
		Front:       front,
	}, cp.APIConfig{Username: "admin", Password: "pw"})
	return f
}

func (f *apiFixture) get(t *testing.T, path string, out any) int {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.SetBasicAuth("admin", "pw")
	rr := httptest.NewRecorder()
	f.api.ServeHTTP(rr, req)
	if out != nil && rr.Code == http.StatusOK {
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), out), rr.Body.String())
	}
	return rr.Code
}

// seed stores a root workflow run with state, node runs and a map, plus a
// child and a finished workflow run.
func (f *apiFixture) seed(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, f.defs.Put(ctx, core.Workflow{Name: "demo", Hash: "h1",
		Budgets: map[string]core.Budget{"fix": {Max: 3}},
		Nodes: []core.NodeSpec{
			{ID: "plan", Type: "agent", On: map[string]string{"done": "fan", "failed": "bad"}, Attrs: map[string]any{"role": "planner"}, Sandbox: map[string]any{"image": "big"}},
			{ID: "fan", Type: "map", Budget: "fix", On: map[string]string{"done": "end", "invalid": "bad", "exhausted": ""}, Attrs: map[string]any{"run": "task"}},
			{ID: "end", Type: "end"},
			{ID: "bad", Type: "end"},
		}}))
	require.NoError(t, f.writer.Create(ctx, core.WorkflowRun{ID: "demo/1", WorkflowName: "demo", WorkflowHash: "h1", Subject: "ABC-1", Status: core.WorkflowRunRunning, CreatedAt: t0, UpdatedAt: t0.Add(time.Minute)}))
	require.NoError(t, f.writer.SaveState(ctx, core.WorkflowRunState{WorkflowRunID: "demo/1", Node: "fan", NodeRuns: map[string]int{"plan": 1, "fan": 1}, Budgets: map[string]int{"fix": 1}, Ports: map[string]string{"plan": "done"}}))
	require.NoError(t, f.runs.Upsert(ctx, core.NodeRun{WorkflowRunID: "demo/1", NodeID: "plan", Number: 1, Status: core.NodeRunDone, Port: "done", JobID: "demo/1/plan/1", StartedAt: t0, FinishedAt: t0.Add(time.Second)}))
	require.NoError(t, f.runs.Upsert(ctx, core.NodeRun{WorkflowRunID: "demo/1", NodeID: "fan", Number: 1, Status: core.NodeRunRunning, StartedAt: t0.Add(2 * time.Second)}))
	require.NoError(t, f.maps.Upsert(ctx, core.MapExpansion{WorkflowRunID: "demo/1", NodeID: "fan", Run: "task", Items: []core.MapItem{
		{Key: "T1", ChildID: "demo/1/fan/T1", Status: core.MapItemDone, Output: map[string]any{"ok": true}},
		{Key: "T2", Needs: []string{"T1"}, Group: "org/api", ChildID: "demo/1/fan/T2", Status: core.MapItemRunning},
	}}))
	require.NoError(t, f.writer.Create(ctx, core.WorkflowRun{ID: "demo/1/fan/T1", WorkflowName: "task", WorkflowHash: "gone", ParentID: "demo/1", ParentNode: "fan", Key: "T1", Status: core.WorkflowRunRunning, CreatedAt: t0}))
	require.NoError(t, f.writer.Finish(ctx, "demo/1/fan/T1", core.WorkflowRunEnd{Status: core.WorkflowRunSuccess, At: t0.Add(time.Minute)}))
	require.NoError(t, f.writer.Create(ctx, core.WorkflowRun{ID: "other/2", WorkflowName: "other", WorkflowHash: "h2", Status: core.WorkflowRunRunning, CreatedAt: t0, UpdatedAt: t0}))
	require.NoError(t, f.writer.Finish(ctx, "other/2", core.WorkflowRunEnd{Status: core.WorkflowRunFailed, Error: "boom", At: t0.Add(2 * time.Minute)}))
	for seq := int64(1); seq <= 3; seq++ {
		require.NoError(t, f.jobEvents.Append(ctx, core.JobEvent{JobID: "demo/1/plan/1", Seq: seq, Kind: "agent_message", Data: json.RawMessage(fmt.Sprintf(`{"n":%d}`, seq)), At: t0}))
	}
}

// stopper stops workflow runs with one function, given the action.
type stopper func(ctx context.Context, action, id string) error

func (f stopper) Terminate(ctx context.Context, id string) error { return f(ctx, "terminate", id) }
func (f stopper) Interrupt(ctx context.Context, id string) error { return f(ctx, "interrupt", id) }

// TestAPIStopWorkflowRun: terminate and interrupt answer the workflow run, 409
// when it ended, 404 when unknown.
func TestAPIStopWorkflowRun(t *testing.T) {
	for action, status := range map[string]string{"terminate": "terminated", "interrupt": "running"} {
		t.Run(action, func(t *testing.T) {
			ctx := context.Background()
			workflowRuns := memory.NewWorkflowRuns()
			require.NoError(t, workflowRuns.Create(ctx, core.WorkflowRun{ID: "i/1", WorkflowName: "d", Status: core.WorkflowRunRunning, CreatedAt: t0}))
			api := cp.NewAPI(cp.APIDeps{WorkflowRuns: workflowRuns, Stopper: stopper(func(ctx context.Context, got, id string) error {
				require.Equal(t, action, got)
				switch id {
				case "i/1":
					if action == "terminate" {
						return workflowRuns.Finish(ctx, id, core.WorkflowRunEnd{Status: core.WorkflowRunTerminated, At: t0})
					}
					return nil
				case "ended":
					return fmt.Errorf("%s %s: %w", action, id, core.ErrWorkflowRunEnded)
				case "boom":
					return errors.New("boom")
				}
				return fmt.Errorf("workflow run %s: %w", id, core.ErrNotFound)
			})}, cp.APIConfig{Username: "admin", Password: "pw"})
			post := func(id string) *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodPost, "/api/workflow-runs/"+url.PathEscape(id)+"/"+action, nil)
				req.SetBasicAuth("admin", "pw")
				rr := httptest.NewRecorder()
				api.ServeHTTP(rr, req)
				return rr
			}
			rr := post("i/1")
			require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
			var v cp.WorkflowRunView
			require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &v))
			require.Equal(t, status, v.Status)
			require.Equal(t, http.StatusConflict, post("ended").Code)
			require.Equal(t, http.StatusNotFound, post("nope").Code)
			require.Equal(t, http.StatusInternalServerError, post("boom").Code)
		})
	}
}

func TestAPIStartWorkflowRun(t *testing.T) {
	var got core.StartRequest
	api := cp.NewAPI(cp.APIDeps{Starter: starterFunc(func(_ context.Context, r core.StartRequest) (string, error) {
		got = r
		switch r.Workflow {
		case "nope":
			return "", fmt.Errorf("x: %w", core.ErrNotFound)
		case "bad":
			return "", fmt.Errorf("x: %w", core.ErrInvalidInput)
		case "boom":
			return "", errors.New("boom")
		}
		return r.Workflow + "/1234", nil
	})}, cp.APIConfig{Username: "admin", Password: "pw"})
	for _, tc := range []struct {
		name, user, pass, method, body string
		code                           int
	}{
		{"ok", "admin", "pw", http.MethodPost, `{"workflow":"smoke","subject":"s","input":{"k":"v"}}`, http.StatusCreated},
		{"no auth", "", "", http.MethodPost, `{"workflow":"smoke"}`, http.StatusUnauthorized},
		{"bad password", "admin", "x", http.MethodPost, `{"workflow":"smoke"}`, http.StatusUnauthorized},
		{"bad user", "root", "pw", http.MethodPost, `{"workflow":"smoke"}`, http.StatusUnauthorized},
		{"bad json", "admin", "pw", http.MethodPost, `{`, http.StatusBadRequest},
		{"no workflow", "admin", "pw", http.MethodPost, `{}`, http.StatusBadRequest},
		{"unknown", "admin", "pw", http.MethodPost, `{"workflow":"nope"}`, http.StatusNotFound},
		{"invalid input", "admin", "pw", http.MethodPost, `{"workflow":"bad"}`, http.StatusBadRequest},
		{"error", "admin", "pw", http.MethodPost, `{"workflow":"boom"}`, http.StatusInternalServerError},
		{"put", "admin", "pw", http.MethodPut, ``, http.StatusMethodNotAllowed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "/api/workflow-runs", bytes.NewBufferString(tc.body))
			if tc.user != "" {
				req.SetBasicAuth(tc.user, tc.pass)
			}
			rr := httptest.NewRecorder()
			api.ServeHTTP(rr, req)
			require.Equal(t, tc.code, rr.Code, rr.Body.String())
		})
	}
	req := httptest.NewRequest(http.MethodPost, "/api/workflow-runs", bytes.NewBufferString(`{"workflow":"smoke","subject":"s","input":{"k":"v"}}`))
	req.SetBasicAuth("admin", "pw")
	rr := httptest.NewRecorder()
	api.ServeHTTP(rr, req)
	var res cp.StartResponse
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &res))
	require.Equal(t, "smoke/1234", res.ID)
	require.Equal(t, core.StartRequest{Workflow: "smoke", Subject: "s", Input: map[string]any{"k": "v"}}, got)

	noPass := cp.NewAPI(cp.APIDeps{}, cp.APIConfig{Username: "admin"})
	req = httptest.NewRequest(http.MethodPost, "/api/workflow-runs", nil)
	req.SetBasicAuth("admin", "")
	rr = httptest.NewRecorder()
	noPass.ServeHTTP(rr, req)
	require.Equal(t, http.StatusUnauthorized, rr.Code, "an empty password never authenticates")
}

func TestAPIListWorkflowRuns(t *testing.T) {
	f := newAPIFixture(t, nil)
	f.seed(t)
	for _, tc := range []struct {
		name, query string
		ids         []string
	}{
		{"roots, most recent first", "", []string{"other/2", "demo/1"}},
		{"status", "?status=running", []string{"demo/1"}},
		{"workflow", "?workflow=other", []string{"other/2"}},
		{"children of a parent", "?parent=demo/1", []string{"demo/1/fan/T1"}},
		{"none", "?status=success", []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var list cp.WorkflowRunList
			require.Equal(t, http.StatusOK, f.get(t, "/api/workflow-runs"+tc.query, &list))
			ids := []string{}
			for _, i := range list.Items {
				ids = append(ids, i.ID)
			}
			require.Equal(t, tc.ids, ids)
		})
	}
	var list cp.WorkflowRunList
	f.get(t, "/api/workflow-runs?status=running", &list)
	require.Equal(t, cp.AttentionWorking, list.Items[0].Attention.State)
	require.Equal(t, "fan", list.Items[0].Attention.Node)
	require.Equal(t, t0.Add(2*time.Second), list.Items[0].Attention.Since, "since the current node run started")
	require.Equal(t, "ABC-1", list.Items[0].Subject)
	require.Equal(t, "running", list.Items[0].Status)
}

func TestAPIGetWorkflowRun(t *testing.T) {
	f := newAPIFixture(t, nil)
	f.seed(t)
	var d cp.WorkflowRunDetail
	require.Equal(t, http.StatusOK, f.get(t, "/api/workflow-runs/"+url.PathEscape("demo/1"), &d))
	require.Equal(t, "demo/1", d.WorkflowRun.ID)
	require.NotNil(t, d.State)
	require.Equal(t, "fan", d.State.Node)
	require.Equal(t, map[string]int{"fix": 1}, d.State.Budgets)
	require.Equal(t, "done", d.State.Ports["plan"])

	require.Equal(t, "demo", d.Workflow.Name)
	require.Len(t, d.Workflow.Nodes, 4)
	fan := d.Workflow.Nodes[1]
	require.Equal(t, map[string]any{"image": "big"}, d.Workflow.Nodes[0].Sandbox)
	require.Equal(t, cp.NodeView{ID: "fan", Type: "map", Ports: []string{"done", "exhausted", "invalid"}, Budget: "fix", BudgetMax: 3, Attrs: map[string]any{"run": "task"}}, fan)
	require.Equal(t, []cp.EdgeView{
		{From: "plan", Port: "done", To: "fan"}, {From: "plan", Port: "failed", To: "bad"},
		{From: "fan", Port: "done", To: "end"}, {From: "fan", Port: "invalid", To: "bad"},
	}, d.Workflow.Edges, "ports without a target have no edge")

	require.Len(t, d.NodeRuns, 2)
	require.Equal(t, "plan", d.NodeRuns[0].Node)
	require.Equal(t, "demo/1/plan/1", d.NodeRuns[0].JobID)
	require.NotNil(t, d.NodeRuns[0].FinishedAt)
	require.Nil(t, d.NodeRuns[1].FinishedAt)

	require.Len(t, d.Maps, 1)
	require.Equal(t, "task", d.Maps[0].Run)
	require.Equal(t, []string{}, d.Maps[0].Items[0].Needs)
	require.Equal(t, cp.MapItemView{Key: "T2", Needs: []string{"T1"}, Group: "org/api", ChildID: "demo/1/fan/T2", Status: "running"}, d.Maps[0].Items[1])

	// a child whose workflow is unknown still renders (empty graph), without state
	var child cp.WorkflowRunDetail
	require.Equal(t, http.StatusOK, f.get(t, "/api/workflow-runs/"+url.PathEscape("demo/1/fan/T1"), &child))
	require.Equal(t, "success", child.WorkflowRun.Status)
	require.Equal(t, "demo/1", child.WorkflowRun.ParentID)
	require.Nil(t, child.State)
	require.Equal(t, "task", child.Workflow.Name)
	require.Empty(t, child.Workflow.Nodes)
	require.Empty(t, child.NodeRuns)
	require.Empty(t, child.Maps)

	require.Equal(t, http.StatusNotFound, f.get(t, "/api/workflow-runs/nope", nil))
}

func TestAPIJobEventsAndWorkers(t *testing.T) {
	f := newAPIFixture(t, nil)
	f.seed(t)
	job := "/api/jobs/" + url.PathEscape("demo/1/plan/1") + "/events"
	for _, tc := range []struct {
		name, query string
		code        int
		seqs        []int64
	}{
		{"all", "", http.StatusOK, []int64{1, 2, 3}},
		{"after", "?after=1", http.StatusOK, []int64{2, 3}},
		{"after the last", "?after=3", http.StatusOK, []int64{}},
		{"bad after", "?after=x", http.StatusBadRequest, nil},
		{"negative after", "?after=-1", http.StatusBadRequest, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var evs []cp.JobEventView
			require.Equal(t, tc.code, f.get(t, job+tc.query, &evs))
			if tc.code != http.StatusOK {
				return
			}
			seqs := []int64{}
			for _, e := range evs {
				seqs = append(seqs, e.Seq)
			}
			require.Equal(t, tc.seqs, seqs)
		})
	}
	var evs []cp.JobEventView
	f.get(t, job, &evs)
	require.Equal(t, cp.JobEventView{Seq: 1, Kind: "agent_message", Data: json.RawMessage(`{"n":1}`), At: t0}, evs[0])

	var workers []cp.WorkerInfoView
	require.Equal(t, http.StatusOK, f.get(t, "/api/workers", &workers))
	require.Equal(t, []cp.WorkerInfoView{
		{ID: "laptop", Version: "v1", Repos: []string{"org/api"}, Agents: []string{}, Connected: true, ActiveJobs: 1, LastSeen: t0},
		{ID: "old", Repos: []string{}, Agents: []string{}},
	}, workers)

	require.Equal(t, http.StatusNotFound, f.get(t, "/api/nope", nil))
	require.Equal(t, http.StatusNotFound, f.get(t, "/workflow-runs/x", nil), "no front configured")
}

func TestAPIFront(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html":       {Data: []byte("<html>orc</html>")},
		"assets/app-1.js":  {Data: []byte("console.log(1)")},
		"favicon.svg":      {Data: []byte("<svg/>")},
		"assets/dir/x.css": {Data: []byte("a{}")},
	}
	f := newAPIFixture(t, cp.NewFront(fsys))
	for _, tc := range []struct {
		name, method, path string
		code               int
		body, cache        string
	}{
		{"root", http.MethodGet, "/", http.StatusOK, "<html>orc</html>", "no-cache"},
		{"index", http.MethodGet, "/index.html", http.StatusOK, "<html>orc</html>", "no-cache"},
		{"spa route", http.MethodGet, "/workflow-runs/" + url.PathEscape("demo/1"), http.StatusOK, "<html>orc</html>", "no-cache"},
		{"workers route", http.MethodGet, "/workers", http.StatusOK, "<html>orc</html>", "no-cache"},
		{"asset", http.MethodGet, "/assets/app-1.js", http.StatusOK, "console.log(1)", "public, max-age=31536000, immutable"},
		{"file", http.MethodGet, "/favicon.svg", http.StatusOK, "<svg/>", ""},
		{"missing asset", http.MethodGet, "/assets/nope.js", http.StatusNotFound, "", ""},
		{"directory", http.MethodGet, "/assets/dir", http.StatusNotFound, "", ""},
		{"post", http.MethodPost, "/", http.StatusMethodNotAllowed, "", ""},
		{"post api", http.MethodPost, "/api/workers", http.StatusMethodNotAllowed, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			req.SetBasicAuth("admin", "pw")
			rr := httptest.NewRecorder()
			f.api.ServeHTTP(rr, req)
			require.Equal(t, tc.code, rr.Code, rr.Body.String())
			if tc.body != "" {
				require.Equal(t, tc.body, rr.Body.String())
			}
			require.Equal(t, tc.cache, rr.Header().Get("Cache-Control"))
		})
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rr := httptest.NewRecorder()
	f.api.ServeHTTP(rr, req)
	require.Equal(t, http.StatusUnauthorized, rr.Code, "the front is behind HTTP Basic too")

	for _, h := range []http.Handler{cp.NewFront(nil), cp.NewFront(fstest.MapFS{})} {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
		require.Equal(t, http.StatusNotFound, rr.Code)
		require.Contains(t, rr.Body.String(), "make build")
	}
}

// sseEvent is one parsed server-sent event.
type sseEvent struct {
	id, event, data string
}

// sseStream reads events from a live SSE response.
type sseStream struct {
	events chan sseEvent
	resp   *http.Response
}

func openSSE(t *testing.T, srv *httptest.Server, path string, header http.Header) *sseStream {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+path, nil)
	require.NoError(t, err)
	req.SetBasicAuth("admin", "pw")
	for k, v := range header {
		req.Header[k] = v
	}
	resp, err := srv.Client().Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))
	s := &sseStream{events: make(chan sseEvent, 64), resp: resp}
	go func() {
		defer close(s.events)
		sc := bufio.NewScanner(resp.Body)
		var ev sseEvent
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "":
				if ev != (sseEvent{}) {
					s.events <- ev
				}
				ev = sseEvent{}
			case strings.HasPrefix(line, "id: "):
				ev.id = strings.TrimPrefix(line, "id: ")
			case strings.HasPrefix(line, "event: "):
				ev.event = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				ev.data = strings.TrimPrefix(line, "data: ")
			case strings.HasPrefix(line, ":"):
				ev.event = "comment"
			}
		}
	}()
	// every stream starts with an open comment, before any event
	require.Equal(t, "comment", s.next(t).event)
	return s
}

func (s *sseStream) next(t *testing.T) sseEvent {
	t.Helper()
	select {
	case ev, ok := <-s.events:
		require.True(t, ok, "stream ended")
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("no event")
		return sseEvent{}
	}
}

func TestAPIStreamWorkflowRunTopic(t *testing.T) {
	f := newAPIFixture(t, nil)
	f.seed(t)
	srv := httptest.NewServer(f.api)
	t.Cleanup(srv.Close) // after the streams are cancelled (cleanups run last-in first-out)
	s := openSSE(t, srv, "/api/stream?topic="+url.QueryEscape("workflow_run:demo/1"), nil)
	ctx := context.Background()
	next := func() sseEvent {
		ev := s.next(t)
		if ev.event != "message" {
			return ev
		}
		var m struct {
			Topic, Event string
			Data         json.RawMessage
		}
		require.NoError(t, json.Unmarshal([]byte(ev.data), &m))
		require.Equal(t, "workflow_run:demo/1", m.Topic)
		return sseEvent{event: m.Event, data: string(m.Data)}
	}

	require.NoError(t, f.runs.Upsert(ctx, core.NodeRun{WorkflowRunID: "other/2", NodeID: "x", Number: 1, Status: core.NodeRunRunning}))
	require.NoError(t, f.runs.Upsert(ctx, core.NodeRun{WorkflowRunID: "demo/1", NodeID: "fan", Number: 1, Status: core.NodeRunDone, Port: "done"}))
	ev := next()
	require.Equal(t, cp.EventNodeRun, ev.event, "other workflow runs are not streamed")
	var run cp.NodeRunView
	require.NoError(t, json.Unmarshal([]byte(ev.data), &run))
	require.Equal(t, "fan", run.Node)
	require.Equal(t, "done", run.Port)

	require.NoError(t, f.writer.SaveState(ctx, core.WorkflowRunState{WorkflowRunID: "demo/1", Node: "end"}))
	ev = next()
	require.Equal(t, cp.EventState, ev.event)
	require.Contains(t, ev.data, `"node":"end"`)

	require.NoError(t, f.maps.Upsert(ctx, core.MapExpansion{WorkflowRunID: "demo/1", NodeID: "fan", Run: "task", Items: []core.MapItem{{Key: "T1", Status: core.MapItemFailed}}}))
	ev = next()
	require.Equal(t, cp.EventMap, ev.event)
	require.Contains(t, ev.data, `"status":"failed"`)

	require.NoError(t, f.writer.Finish(ctx, "demo/1", core.WorkflowRunEnd{Status: core.WorkflowRunSuccess, At: t0.Add(time.Hour)}))
	ev = next()
	require.Equal(t, cp.EventWorkflowRun, ev.event)
	var inst cp.WorkflowRunView
	require.NoError(t, json.Unmarshal([]byte(ev.data), &inst))
	require.Equal(t, "success", inst.Status)

	// idle streams get a keep-alive comment
	f.clock.BlockUntil(1)
	f.clock.Advance(15 * time.Second)
	require.Equal(t, "comment", s.next(t).event)
}

func TestAPIStreamTopics(t *testing.T) {
	f := newAPIFixture(t, nil)
	f.seed(t)
	srv := httptest.NewServer(f.api)
	t.Cleanup(srv.Close)
	ctx := context.Background()
	const job = "demo/1/plan/1"
	q := url.Values{}
	q.Add("topic", "workflow_run:demo/1")
	q.Add("topic", "job:"+job)
	q.Add("after", job+":1")
	s := openSSE(t, srv, "/api/stream?"+q.Encode(), nil)

	type msg struct {
		Topic, Event, ID string
		Data             json.RawMessage
	}
	read := func(st *sseStream) msg {
		ev := st.next(t)
		require.Equal(t, "message", ev.event)
		var m msg
		require.NoError(t, json.Unmarshal([]byte(ev.data), &m))
		return m
	}
	for _, want := range []string{"2", "3"} {
		m := read(s)
		require.Equal(t, "job:"+job, m.Topic)
		require.Equal(t, cp.EventJob, m.Event)
		require.Equal(t, want, m.ID)
	}
	require.NoError(t, f.jobEvents.Append(ctx, core.JobEvent{JobID: job, Seq: 4, Kind: "tool_call", Data: json.RawMessage(`{}`), At: t0}))
	require.Equal(t, "4", read(s).ID)
	// a duplicate is dropped
	f.hub.Publish(cp.JobEventsTopic(job), cp.Message{Event: cp.EventJob, ID: "4", Data: map[string]any{}})
	require.NoError(t, f.runs.Upsert(ctx, core.NodeRun{WorkflowRunID: "demo/1", NodeID: "fan", Number: 1, Status: core.NodeRunDone, Port: "done"}))
	m := read(s)
	require.Equal(t, "workflow_run:demo/1", m.Topic)
	require.Equal(t, cp.EventNodeRun, m.Event)
	require.Contains(t, string(m.Data), `"node":"fan"`)

	// a subscriber that falls behind ends the stream
	for i := 0; i < 1000; i++ {
		f.hub.Publish(cp.WorkflowRunTopic("demo/1"), cp.Message{Event: cp.EventState, Data: map[string]any{}})
	}
	require.Eventually(t, func() bool {
		for {
			select {
			case _, ok := <-s.events:
				if !ok {
					return true
				}
			default:
				return false
			}
		}
	}, 5*time.Second, 10*time.Millisecond)

	get := func(api *cp.API, query string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/stream"+query, nil)
		req.SetBasicAuth("admin", "pw")
		rr := httptest.NewRecorder()
		api.ServeHTTP(rr, req)
		return rr
	}
	var many strings.Builder
	for i := 0; i < 33; i++ {
		many.WriteString("&topic=workflow_run:" + strconv.Itoa(i))
	}
	for query, cause := range map[string]string{
		"":                        "no topic",
		"?topic=bogus":            "malformed",
		"?topic=nope:x":           "unknown",
		"?topic=job:":             "malformed",
		"?topic=chats":            "chats are not served",
		"?topic=chat:c1":          "chats are not served",
		"?topic=job:x&after=x":    "after",
		"?topic=job:x&after=x:-1": "non-negative",
		"?" + strings.TrimPrefix(many.String(), "&"): "too many",
	} {
		rr := get(f.api, query)
		require.Equal(t, http.StatusBadRequest, rr.Code, query)
		require.Contains(t, rr.Body.String(), cause, query)
	}
}

func TestAPIStoreErrors(t *testing.T) {
	boom := errors.New("boom")
	inst := core.WorkflowRun{ID: "x", WorkflowHash: "h", Status: core.WorkflowRunRunning}
	for _, tc := range []struct {
		name, path string
		setup      func(i *mocks.MockWorkflowRunReader, d *mocks.MockWorkflowStore, r *mocks.MockNodeRunStore, m *mocks.MockMapStore, e *mocks.MockJobEventStore)
	}{
		{"list", "/api/workflow-runs", func(i *mocks.MockWorkflowRunReader, _ *mocks.MockWorkflowStore, _ *mocks.MockNodeRunStore, _ *mocks.MockMapStore, _ *mocks.MockJobEventStore) {
			i.EXPECT().List(gomock.Any(), gomock.Any()).Return(nil, boom)
		}},
		{"list state", "/api/workflow-runs", func(i *mocks.MockWorkflowRunReader, _ *mocks.MockWorkflowStore, _ *mocks.MockNodeRunStore, _ *mocks.MockMapStore, _ *mocks.MockJobEventStore) {
			i.EXPECT().List(gomock.Any(), gomock.Any()).Return([]core.WorkflowRun{inst}, nil)
			i.EXPECT().State(gomock.Any(), "x").Return(core.WorkflowRunState{}, boom)
		}},
		{"get", "/api/workflow-runs/x", func(i *mocks.MockWorkflowRunReader, _ *mocks.MockWorkflowStore, _ *mocks.MockNodeRunStore, _ *mocks.MockMapStore, _ *mocks.MockJobEventStore) {
			i.EXPECT().Get(gomock.Any(), "x").Return(core.WorkflowRun{}, boom)
		}},
		{"state", "/api/workflow-runs/x", func(i *mocks.MockWorkflowRunReader, _ *mocks.MockWorkflowStore, _ *mocks.MockNodeRunStore, _ *mocks.MockMapStore, _ *mocks.MockJobEventStore) {
			i.EXPECT().Get(gomock.Any(), "x").Return(inst, nil)
			i.EXPECT().State(gomock.Any(), "x").Return(core.WorkflowRunState{}, boom)
		}},
		{"workflow", "/api/workflow-runs/x", func(i *mocks.MockWorkflowRunReader, d *mocks.MockWorkflowStore, _ *mocks.MockNodeRunStore, _ *mocks.MockMapStore, _ *mocks.MockJobEventStore) {
			i.EXPECT().Get(gomock.Any(), "x").Return(inst, nil)
			i.EXPECT().State(gomock.Any(), "x").Return(core.WorkflowRunState{}, core.ErrNotFound)
			d.EXPECT().Get(gomock.Any(), "h").Return(core.Workflow{}, boom)
		}},
		{"node runs", "/api/workflow-runs/x", func(i *mocks.MockWorkflowRunReader, d *mocks.MockWorkflowStore, r *mocks.MockNodeRunStore, _ *mocks.MockMapStore, _ *mocks.MockJobEventStore) {
			i.EXPECT().Get(gomock.Any(), "x").Return(inst, nil)
			i.EXPECT().State(gomock.Any(), "x").Return(core.WorkflowRunState{}, core.ErrNotFound)
			d.EXPECT().Get(gomock.Any(), "h").Return(core.Workflow{}, nil)
			r.EXPECT().List(gomock.Any(), "x").Return(nil, boom)
		}},
		{"maps", "/api/workflow-runs/x", func(i *mocks.MockWorkflowRunReader, d *mocks.MockWorkflowStore, r *mocks.MockNodeRunStore, m *mocks.MockMapStore, _ *mocks.MockJobEventStore) {
			i.EXPECT().Get(gomock.Any(), "x").Return(inst, nil)
			i.EXPECT().State(gomock.Any(), "x").Return(core.WorkflowRunState{}, core.ErrNotFound)
			d.EXPECT().Get(gomock.Any(), "h").Return(core.Workflow{}, nil)
			r.EXPECT().List(gomock.Any(), "x").Return(nil, nil)
			m.EXPECT().List(gomock.Any(), "x").Return(nil, boom)
		}},
		{"job events", "/api/jobs/x/events", func(_ *mocks.MockWorkflowRunReader, _ *mocks.MockWorkflowStore, _ *mocks.MockNodeRunStore, _ *mocks.MockMapStore, e *mocks.MockJobEventStore) {
			e.EXPECT().After(gomock.Any(), "x", int64(0)).Return(nil, boom)
		}},
		{"job stream", "/api/stream?topic=job:x", func(_ *mocks.MockWorkflowRunReader, _ *mocks.MockWorkflowStore, _ *mocks.MockNodeRunStore, _ *mocks.MockMapStore, e *mocks.MockJobEventStore) {
			e.EXPECT().After(gomock.Any(), "x", int64(0)).Return(nil, boom)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			i, d, r := mocks.NewMockWorkflowRunReader(ctrl), mocks.NewMockWorkflowStore(ctrl), mocks.NewMockNodeRunStore(ctrl)
			m, e := mocks.NewMockMapStore(ctrl), mocks.NewMockJobEventStore(ctrl)
			tc.setup(i, d, r, m, e)
			api := cp.NewAPI(cp.APIDeps{WorkflowRuns: i, Workflows: d, NodeRuns: r, Maps: m, JobEvents: e, Broadcaster: cp.NewHub()},
				cp.APIConfig{Username: "admin", Password: "pw"})
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			req.SetBasicAuth("admin", "pw")
			rr := httptest.NewRecorder()
			api.ServeHTTP(rr, req)
			require.Equal(t, http.StatusInternalServerError, rr.Code, rr.Body.String())
		})
	}
}

func TestAPIWaitingReason(t *testing.T) {
	f := newAPIFixture(t, nil)
	ctx := context.Background()
	f.seed(t)
	job := core.Job{ID: "demo/1/fan/1", WorkflowRunID: "demo/1", Kind: "agent", Params: json.RawMessage(`{"agent":"codex"}`),
		Workspace: core.WorkspaceRef{Repos: []core.RepoRef{{Repo: "org/api"}, {Repo: "org/web"}}}, CreatedAt: t0}
	require.NoError(t, f.jobs.Put(ctx, job))
	waiting := func() string {
		var d cp.WorkflowRunDetail
		require.Equal(t, http.StatusOK, f.get(t, "/api/workflow-runs/"+url.PathEscape("demo/1"), &d))
		for _, r := range d.NodeRuns {
			if r.Node == "fan" {
				return r.Waiting
			}
		}
		t.Fatal("no fan run")
		return ""
	}
	require.Equal(t, "waiting for a connected worker with agent codex serving org/api, org/web", waiting())

	job.Worker = "laptop"
	require.NoError(t, f.jobs.Put(ctx, job))
	require.Empty(t, waiting())

	job.Worker = ""
	require.NoError(t, f.jobs.Put(ctx, job))
	require.NotEmpty(t, waiting())
	_, err := f.jobs.SetResult(ctx, job.ID, core.JobResult{Status: core.JobOK})
	require.NoError(t, err)
	require.Empty(t, waiting())
}

func TestAPIProxyAuth(t *testing.T) {
	list := &cp.ProxyAuth{Emails: []string{"Alice@Example.com"}, Groups: []string{"Admins"}}
	tests := []struct {
		name   string
		proxy  *cp.ProxyAuth
		pass   string
		header map[string]string
		basic  bool
		want   int
	}{
		{"email on list", list, "", map[string]string{"X-Forwarded-Email": "alice@example.com"}, false, 200},
		{"group on list", list, "", map[string]string{"X-Forwarded-Email": "bob@x", "X-Forwarded-Groups": "dev, ADMINS"}, false, 200},
		{"neither matches", list, "pw", map[string]string{"X-Forwarded-Email": "bob@x", "X-Forwarded-Groups": "dev"}, true, 403},
		{"empty lists allow any", &cp.ProxyAuth{}, "", map[string]string{"X-Forwarded-Email": "bob@x"}, false, 200},
		{"custom headers", &cp.ProxyAuth{EmailHeader: "X-E", GroupsHeader: "X-G", Groups: []string{"g"}}, "", map[string]string{"X-E": "a@b", "X-G": "g"}, false, 200},
		{"default header ignored when custom", &cp.ProxyAuth{EmailHeader: "X-E"}, "", map[string]string{"X-Forwarded-Email": "a@b"}, false, 401},
		{"no header, valid basic", list, "pw", nil, true, 200},
		{"no header, no basic", list, "pw", nil, false, 401},
		{"no header, basic unconfigured", list, "", nil, true, 401},
		{"no proxy config, header ignored", nil, "", map[string]string{"X-Forwarded-Email": "a@b"}, false, 401},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			api := cp.NewAPI(cp.APIDeps{Workers: workersFunc(func() []core.WorkerInfo { return nil })},
				cp.APIConfig{Username: "admin", Password: tc.pass, Proxy: tc.proxy})
			req := httptest.NewRequest(http.MethodGet, "/api/workers", nil)
			for k, v := range tc.header {
				req.Header.Set(k, v)
			}
			if tc.basic {
				req.SetBasicAuth("admin", "pw")
			}
			rr := httptest.NewRecorder()
			api.ServeHTTP(rr, req)
			require.Equal(t, tc.want, rr.Code)
			if tc.want == 401 {
				require.Contains(t, rr.Header().Get("WWW-Authenticate"), "Basic")
			}
		})
	}
}

// attentionFixture: a root with a map of three running children, to
// bubble and select the worst of.
func (f *apiFixture) seedAttention(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	wait := core.NodeSpec{ID: "human", Type: "wait"}
	work := core.NodeSpec{ID: "build", Type: "shell"}
	require.NoError(t, f.defs.Put(ctx, core.Workflow{Name: "root", Hash: "hr", Nodes: []core.NodeSpec{{ID: "fan", Type: "map"}}}))
	require.NoError(t, f.defs.Put(ctx, core.Workflow{Name: "kid", Hash: "hk", Nodes: []core.NodeSpec{wait, work}}))
	running := func(id, parent, key string) {
		inst := core.WorkflowRun{ID: id, WorkflowName: "kid", WorkflowHash: "hk", ParentID: parent, Key: key, Status: core.WorkflowRunRunning, CreatedAt: t0, UpdatedAt: t0}
		if parent == "" {
			inst.WorkflowName, inst.WorkflowHash = "root", "hr"
		}
		require.NoError(t, f.writer.Create(ctx, inst))
	}
	// the stored state names the last finished node; the running node run is the current one
	state := func(id, node string, failure *core.Failure) {
		require.NoError(t, f.writer.SaveState(ctx, core.WorkflowRunState{WorkflowRunID: id, Node: "finished", Failure: failure}))
		require.NoError(t, f.runs.Upsert(ctx, core.NodeRun{WorkflowRunID: id, NodeID: node, Number: 1, Status: core.NodeRunRunning, StartedAt: t0.Add(time.Hour)}))
	}
	running("r/1", "", "")
	state("r/1", "fan", nil)
	for _, k := range []string{"w", "x", "y"} {
		running("r/1/fan/"+k, "r/1", k)
	}
	state("r/1/fan/w", "build", &core.Failure{Node: "build", Number: 1, Port: "failed", Error: "ignored: not at a wait"})
	state("r/1/fan/x", "human", nil)
	state("r/1/fan/y", "human", &core.Failure{Node: "build", Number: 3, Port: "exhausted", Budget: &core.FailureBudget{Name: "fix", Max: 2}, Error: "tests fail"})
	require.NoError(t, f.subs.Add(ctx, core.Subscription{ID: "r/1/fan/x/human/1", WorkflowRunID: "r/1/fan/x", Events: []core.EventFilter{{Type: "github.pr_merged"}}}))
	require.NoError(t, f.subs.Add(ctx, core.Subscription{ID: "r/1/fan/y/human/1", WorkflowRunID: "r/1/fan/y",
		Events: []core.EventFilter{{Type: "github.issue_label_added", Match: map[string]any{"label": "orc:resume"}}, {Type: "github.pr_closed"}}}))
	items := []core.MapItem{{Key: "w", ChildID: "r/1/fan/w", Status: core.MapItemRunning}, {Key: "x", ChildID: "r/1/fan/x", Status: core.MapItemRunning},
		{Key: "y", ChildID: "r/1/fan/y", Status: core.MapItemRunning}, {Key: "z", Status: core.MapItemPending}}
	require.NoError(t, f.maps.Upsert(ctx, core.MapExpansion{WorkflowRunID: "r/1", NodeID: "fan", Run: "kid", Items: items}))
}

func TestAPIAttention(t *testing.T) {
	f := newAPIFixture(t, nil)
	f.seedAttention(t)
	var d cp.WorkflowRunDetail
	require.Equal(t, http.StatusOK, f.get(t, "/api/workflow-runs/r%2F1", &d))
	require.Equal(t, &cp.AttentionView{
		State:      cp.AttentionBlocked,
		Reason:     "build#3 exhausted budget fix (max 2): tests fail",
		WaitingFor: []string{`github.issue_label_added {"label":"orc:resume"}`, "github.pr_closed"},
		WaitingOn:  &cp.WaitingOnView{Text: "an event github.issue_label_added or an event github.pr_closed"},
		Since:      t0.Add(time.Hour),
		Node:       "human",
		Path:       []cp.PathStep{{WorkflowRun: "r/1/fan/y", Node: "fan", Key: "y"}},
	}, d.WorkflowRun.Attention, "the blocked child wins over waiting and working, with its path")

	byKey := map[string]*cp.AttentionView{}
	for _, it := range d.Maps[0].Items {
		byKey[it.Key] = it.Attention
	}
	require.Equal(t, cp.AttentionWorking, byKey["w"].State, "a failure outside a wait does not block")
	require.Equal(t, &cp.AttentionView{State: cp.AttentionWaiting, WaitingFor: []string{"github.pr_merged"}, WaitingOn: &cp.WaitingOnView{Text: "an event github.pr_merged"}, Since: t0.Add(time.Hour), Node: "human"}, byKey["x"])
	require.Equal(t, cp.AttentionBlocked, byKey["y"].State)
	require.Empty(t, byKey["y"].Path, "an item's own attention has no path")
	require.Nil(t, byKey["z"], "a pending item has no child")

	// without the blocked child the waiting one is the worst
	require.NoError(t, f.writer.Finish(context.Background(), "r/1/fan/y", core.WorkflowRunEnd{Status: core.WorkflowRunSuccess, At: t0}))
	require.NoError(t, f.maps.Upsert(context.Background(), core.MapExpansion{WorkflowRunID: "r/1", NodeID: "fan", Run: "kid", Items: []core.MapItem{
		{Key: "w", ChildID: "r/1/fan/w", Status: core.MapItemRunning}, {Key: "x", ChildID: "r/1/fan/x", Status: core.MapItemRunning},
		{Key: "y", ChildID: "r/1/fan/y", Status: core.MapItemDone}}}))
	var list cp.WorkflowRunList
	require.Equal(t, http.StatusOK, f.get(t, "/api/workflow-runs", &list))
	require.Len(t, list.Items, 1, "roots only")
	require.Equal(t, cp.AttentionWaiting, list.Items[0].Attention.State)
	require.Equal(t, []string{"github.pr_merged"}, list.Items[0].Attention.WaitingFor)
	require.Equal(t, "r/1/fan/x", list.Items[0].Attention.Path[0].WorkflowRun)
}

// TestAPIAttentionEnded: ended workflow runs take their attention from the
// status, without being derived.
func TestAPIAttentionEnded(t *testing.T) {
	f := newAPIFixture(t, nil)
	f.seed(t)
	var list cp.WorkflowRunList
	f.get(t, "/api/workflow-runs?status=failed", &list)
	require.Equal(t, &cp.AttentionView{State: cp.AttentionFailed, Reason: "boom", Since: t0.Add(2 * time.Minute)}, list.Items[0].Attention)
	f.get(t, "/api/workflow-runs?parent=demo%2F1", &list)
	require.Equal(t, cp.AttentionDone, list.Items[0].Attention.State)
}

// TestAPIAttentionFailed: a failed workflow run says why from its last failed
// node run, following a failed map's failed items down to the child that
// failed first; its error only when nothing better is stored.
func TestAPIAttentionFailed(t *testing.T) {
	f := newAPIFixture(t, nil)
	ctx := context.Background()
	require.NoError(t, f.defs.Put(ctx, core.Workflow{Name: "d", Hash: "h", Nodes: []core.NodeSpec{{ID: "implement", Type: "map"}, {ID: "agent", Type: "agent"}}}))
	failed := func(id, parent, key string, at time.Duration, failure *core.Failure) {
		require.NoError(t, f.writer.Create(ctx, core.WorkflowRun{ID: id, WorkflowName: "d", WorkflowHash: "h", ParentID: parent, Key: key,
			Status: core.WorkflowRunRunning, CreatedAt: t0, UpdatedAt: t0}))
		if failure != nil {
			require.NoError(t, f.writer.SaveState(ctx, core.WorkflowRunState{WorkflowRunID: id, Node: "bad", Failure: failure}))
		}
		require.NoError(t, f.writer.Finish(ctx, id, core.WorkflowRunEnd{Status: core.WorkflowRunFailed, Error: "failed", At: t0.Add(at)}))
	}
	mapFailure := &core.Failure{Node: "implement", Number: 1, Port: "failed", Error: "failed items: b; blocked: none"}
	expand := func(id string, items ...core.MapItem) {
		require.NoError(t, f.maps.Upsert(ctx, core.MapExpansion{WorkflowRunID: id, NodeID: "implement", Run: "d", Items: items}))
	}
	attention := func(id string) *cp.AttentionView {
		var d cp.WorkflowRunDetail
		require.Equal(t, http.StatusOK, f.get(t, "/api/workflow-runs/"+url.PathEscape(id), &d))
		return d.WorkflowRun.Attention
	}

	// a direct node failure
	failed("direct", "", "", time.Minute, &core.Failure{Node: "agent", Number: 2, Port: "failed", Error: "tests fail"})
	require.Equal(t, &cp.AttentionView{State: cp.AttentionFailed, Reason: "tests fail", Node: "agent", Number: 2, Since: t0.Add(time.Minute)}, attention("direct"))
	failed("budget", "", "", time.Minute, &core.Failure{Node: "agent", Number: 3, Port: "exhausted", Budget: &core.FailureBudget{Name: "fix", Max: 2}})
	require.Equal(t, "exhausted budget fix (max 2)", attention("budget").Reason)

	// no recorded failure: the workflow run's error
	failed("bare", "", "", time.Minute, nil)
	require.Equal(t, &cp.AttentionView{State: cp.AttentionFailed, Reason: "failed", Since: t0.Add(time.Minute)}, attention("bare"))

	// a failed map: the first failed item whose child failed, with its path
	failed("p/1/implement/b", "p/1", "b", time.Minute, &core.Failure{Node: "agent", Number: 1, Port: "failed", Error: "agent crashed"})
	failed("p/1", "", "", 2*time.Minute, mapFailure)
	expand("p/1", core.MapItem{Key: "a", ChildID: "p/1/implement/a", Status: core.MapItemDone},
		core.MapItem{Key: "b", ChildID: "p/1/implement/b", Status: core.MapItemFailed}, core.MapItem{Key: "c", Status: core.MapItemBlocked})
	require.Equal(t, &cp.AttentionView{State: cp.AttentionFailed, Reason: "agent crashed", Node: "agent", Number: 1, Since: t0.Add(time.Minute),
		Path: []cp.PathStep{{WorkflowRun: "p/1/implement/b", Node: "implement", Key: "b"}}}, attention("p/1"))
	var d cp.WorkflowRunDetail
	require.Equal(t, http.StatusOK, f.get(t, "/api/workflow-runs/p%2F1", &d))
	require.Nil(t, d.Maps[0].Items[0].Attention, "a done item needs no why")
	require.Equal(t, "agent crashed", d.Maps[0].Items[1].Attention.Reason, "a failed item says why its child failed")
	require.Empty(t, d.Maps[0].Items[1].Attention.Path, "an item's own attention has no path")

	// nested: the path goes down every failed map
	failed("n/1/implement/x/implement/b", "n/1/implement/x", "b", time.Minute, &core.Failure{Node: "agent", Number: 4, Port: "failed", Error: "deep"})
	failed("n/1/implement/x", "n/1", "x", 2*time.Minute, mapFailure)
	expand("n/1/implement/x", core.MapItem{Key: "b", ChildID: "n/1/implement/x/implement/b", Status: core.MapItemFailed})
	failed("n/1", "", "", 3*time.Minute, mapFailure)
	expand("n/1", core.MapItem{Key: "x", ChildID: "n/1/implement/x", Status: core.MapItemFailed})
	require.Equal(t, &cp.AttentionView{State: cp.AttentionFailed, Reason: "deep", Node: "agent", Number: 4, Since: t0.Add(time.Minute),
		Path: []cp.PathStep{{WorkflowRun: "n/1/implement/x", Node: "implement", Key: "x"}, {WorkflowRun: "n/1/implement/x/implement/b", Node: "implement", Key: "b"}}}, attention("n/1"))

	// a failed map whose failed items have no failed child: the map's own failure
	failed("m/1", "", "", time.Minute, mapFailure)
	expand("m/1", core.MapItem{Key: "b", Status: core.MapItemFailed})
	require.Equal(t, &cp.AttentionView{State: cp.AttentionFailed, Reason: "failed items: b; blocked: none", Node: "implement", Number: 1, Since: t0.Add(time.Minute)}, attention("m/1"))
}

// TestAPIArchive: archive and unarchive roots, the list filter and the
// routes missing without an Archiver.
func TestAPIArchive(t *testing.T) {
	ctx := context.Background()
	workflowRuns := memory.NewWorkflowRuns()
	require.NoError(t, workflowRuns.Create(ctx, core.WorkflowRun{ID: "a/1", WorkflowName: "d", Status: core.WorkflowRunRunning, CreatedAt: t0, UpdatedAt: t0}))
	require.NoError(t, workflowRuns.Finish(ctx, "a/1", core.WorkflowRunEnd{Status: core.WorkflowRunSuccess, At: t0}))
	require.NoError(t, workflowRuns.Create(ctx, core.WorkflowRun{ID: "a/1/m/k", WorkflowName: "t", ParentID: "a/1", ParentNode: "m", Key: "k", Status: core.WorkflowRunRunning, CreatedAt: t0}))
	require.NoError(t, workflowRuns.Finish(ctx, "a/1/m/k", core.WorkflowRunEnd{Status: core.WorkflowRunSuccess, At: t0}))
	require.NoError(t, workflowRuns.Create(ctx, core.WorkflowRun{ID: "run/1", WorkflowName: "d", Status: core.WorkflowRunRunning, CreatedAt: t0, UpdatedAt: t0}))
	cfg := cp.APIConfig{Username: "admin", Password: "pw"}
	api := cp.NewAPI(cp.APIDeps{WorkflowRuns: workflowRuns, Workflows: memory.NewWorkflows(), NodeRuns: memory.NewNodeRuns(), Maps: memory.NewMaps(), Jobs: memory.NewJobs(), Subscriptions: memory.NewSubscriptions(),
		Archiver: cp.NewArchiveService(workflowRuns, workflowRuns)}, cfg)
	call := func(h http.Handler, method, path string, out any) int {
		req := httptest.NewRequest(method, path, nil)
		req.SetBasicAuth("admin", "pw")
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if out != nil && rr.Code == http.StatusOK {
			require.NoError(t, json.Unmarshal(rr.Body.Bytes(), out))
		}
		return rr.Code
	}
	ids := func(query string) []string {
		var list cp.WorkflowRunList
		require.Equal(t, http.StatusOK, call(api, http.MethodGet, "/api/workflow-runs"+query, &list))
		out := []string{}
		for _, i := range list.Items {
			out = append(out, i.ID)
		}
		return out
	}

	var v cp.WorkflowRunView
	require.Equal(t, http.StatusOK, call(api, http.MethodPost, "/api/workflow-runs/a%2F1/archive", &v))
	require.True(t, v.Archived)
	require.Equal(t, http.StatusConflict, call(api, http.MethodPost, "/api/workflow-runs/run%2F1/archive", nil))
	require.Equal(t, http.StatusConflict, call(api, http.MethodPost, "/api/workflow-runs/"+url.PathEscape("a/1/m/k")+"/archive", nil))
	require.Equal(t, http.StatusNotFound, call(api, http.MethodPost, "/api/workflow-runs/nope/archive", nil))

	require.Equal(t, []string{"run/1"}, ids(""))
	require.Equal(t, []string{"a/1"}, ids("?archived=1"))
	require.Equal(t, []string{"run/1"}, ids("?tree=1"))
	require.Equal(t, []string{"a/1"}, ids("?archived=1&tree=1"))
	var d cp.WorkflowRunDetail
	require.Equal(t, http.StatusOK, call(api, http.MethodGet, "/api/workflow-runs/a%2F1", &d))
	require.True(t, d.WorkflowRun.Archived)

	require.Equal(t, http.StatusConflict, call(api, http.MethodPost, "/api/workflow-runs/"+url.PathEscape("a/1/m/k")+"/unarchive", nil))
	v = cp.WorkflowRunView{}
	require.Equal(t, http.StatusOK, call(api, http.MethodPost, "/api/workflow-runs/a%2F1/unarchive", &v))
	require.False(t, v.Archived)
	require.Equal(t, []string{"a/1", "run/1"}, ids(""))
	require.Empty(t, ids("?archived=1"))

	bare := cp.NewAPI(cp.APIDeps{WorkflowRuns: workflowRuns}, cfg)
	require.NotEqual(t, http.StatusOK, call(bare, http.MethodPost, "/api/workflow-runs/a%2F1/archive", nil))
}

// TestAPIAttentionBeforeSubscribe: a wait that has not stored its
// subscription yet is working, with no reason and nothing waited for.
func TestAPIAttentionBeforeSubscribe(t *testing.T) {
	f := newAPIFixture(t, nil)
	ctx := context.Background()
	require.NoError(t, f.defs.Put(ctx, core.Workflow{Name: "kid", Hash: "hk", Nodes: []core.NodeSpec{{ID: "human", Type: "wait"}}}))
	require.NoError(t, f.writer.Create(ctx, core.WorkflowRun{ID: "i/1", WorkflowName: "kid", WorkflowHash: "hk", Status: core.WorkflowRunRunning, CreatedAt: t0, UpdatedAt: t0}))
	require.NoError(t, f.writer.SaveState(ctx, core.WorkflowRunState{WorkflowRunID: "i/1", Node: "build",
		Failure: &core.Failure{Node: "build", Number: 1, Port: "failed", Error: "boom"}}))
	require.NoError(t, f.runs.Upsert(ctx, core.NodeRun{WorkflowRunID: "i/1", NodeID: "human", Number: 1, Status: core.NodeRunRunning, StartedAt: t0}))

	var d cp.WorkflowRunDetail
	require.Equal(t, http.StatusOK, f.get(t, "/api/workflow-runs/i%2F1", &d))
	require.Equal(t, cp.AttentionWorking, d.WorkflowRun.Attention.State)
	require.Empty(t, d.WorkflowRun.Attention.Reason)
	require.Empty(t, d.WorkflowRun.Attention.WaitingFor)

	require.NoError(t, f.subs.Add(ctx, core.Subscription{ID: "i/1/human/1", WorkflowRunID: "i/1", Events: []core.EventFilter{{Type: "github.pr_merged"}}}))
	require.Equal(t, http.StatusOK, f.get(t, "/api/workflow-runs/i%2F1", &d))
	require.Equal(t, cp.AttentionBlocked, d.WorkflowRun.Attention.State)
	require.Equal(t, "build#1: boom", d.WorkflowRun.Attention.Reason)
	require.Equal(t, []string{"github.pr_merged"}, d.WorkflowRun.Attention.WaitingFor)
}

// TestAPIAttentionAfterSubscription: a wait that subscribed and whose
// subscription was removed (it took its event and is ending) is still
// reported as waiting or blocked, not working.
func TestAPIAttentionAfterSubscription(t *testing.T) {
	f := newAPIFixture(t, nil)
	ctx := context.Background()
	require.NoError(t, f.defs.Put(ctx, core.Workflow{Name: "kid", Hash: "hk", Nodes: []core.NodeSpec{{ID: "human", Type: "wait"}}}))
	require.NoError(t, f.writer.Create(ctx, core.WorkflowRun{ID: "i/1", WorkflowName: "kid", WorkflowHash: "hk", Status: core.WorkflowRunRunning, CreatedAt: t0, UpdatedAt: t0}))
	require.NoError(t, f.writer.SaveState(ctx, core.WorkflowRunState{WorkflowRunID: "i/1", Node: "build",
		Failure: &core.Failure{Node: "build", Number: 1, Port: "failed", Error: "boom"}}))
	require.NoError(t, f.runs.Upsert(ctx, core.NodeRun{WorkflowRunID: "i/1", NodeID: "human", Number: 1, Status: core.NodeRunRunning, StartedAt: t0, Subscribed: true}))

	var d cp.WorkflowRunDetail
	require.Equal(t, http.StatusOK, f.get(t, "/api/workflow-runs/i%2F1", &d))
	require.Equal(t, cp.AttentionBlocked, d.WorkflowRun.Attention.State)
	require.Empty(t, d.WorkflowRun.Attention.WaitingFor)
}

func TestPluginUI(t *testing.T) {
	get := func(api *cp.API, auth bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/plugins/ui", nil)
		if auth {
			req.SetBasicAuth("admin", "pw")
		}
		rr := httptest.NewRecorder()
		api.ServeHTTP(rr, req)
		return rr
	}
	cfg := cp.APIConfig{Username: "admin", Password: "pw"}

	rr := get(cp.NewAPI(cp.APIDeps{UI: []core.UIEntry{
		{System: "jira", Kind: "issue", Label: "Jira", Icon: []string{"M0 0z"}},
		{System: "github", Kind: "pr", Label: "PR", Icon: []string{"M1 1z"}},
		{System: "github", Kind: "issue", Label: "Issue", Icon: []string{"M2 2z"}},
	}}, cfg), true)
	require.Equal(t, 200, rr.Code)
	require.JSONEq(t, `{"version":1,"links":[
		{"system":"github","kind":"issue","label":"Issue","icon":["M2 2z"]},
		{"system":"github","kind":"pr","label":"PR","icon":["M1 1z"]},
		{"system":"jira","kind":"issue","label":"Jira","icon":["M0 0z"]}]}`, rr.Body.String())

	rr = get(cp.NewAPI(cp.APIDeps{}, cfg), true)
	require.JSONEq(t, `{"version":1,"links":[]}`, rr.Body.String())

	require.Equal(t, 401, get(cp.NewAPI(cp.APIDeps{}, cfg), false).Code)
}

// TestAPIListPaging: page and size select roots, total counts all of them,
// ?parent= is not paged and bad values give 400.
func TestAPIListPaging(t *testing.T) {
	f := newAPIFixture(t, nil)
	f.seed(t)
	ids := func(l cp.WorkflowRunList) []string {
		out := []string{}
		for _, v := range l.Items {
			out = append(out, v.ID)
		}
		return out
	}
	for _, tc := range []struct {
		query string
		ids   []string
		total int
	}{
		{"?size=1", []string{"other/2"}, 2},
		{"?size=1&page=2", []string{"demo/1"}, 2},
		{"?size=1&page=3", []string{}, 2},
		{"?page=1&size=100", []string{"other/2", "demo/1"}, 2},
		{"?archived=1", []string{}, 0},
		{"?parent=demo/1&page=5&size=1", []string{"demo/1/fan/T1"}, 1},
	} {
		var l cp.WorkflowRunList
		require.Equal(t, http.StatusOK, f.get(t, "/api/workflow-runs"+tc.query, &l), tc.query)
		require.Equal(t, tc.ids, ids(l), tc.query)
		require.Equal(t, tc.total, l.Total, tc.query)
	}
	for _, q := range []string{"?page=0", "?page=x", "?size=0", "?size=101", "?size=-1", "?page="} {
		require.Equal(t, http.StatusBadRequest, f.get(t, "/api/workflow-runs"+q, nil), q)
	}
}

func TestAPIJobWorkspace(t *testing.T) {
	f := newAPIFixture(t, nil)
	job := core.Job{ID: "demo/1/plan/1", WorkflowRunID: "demo/1", Kind: "agent", CreatedAt: t0,
		Workspace: core.WorkspaceRef{Repos: []core.RepoRef{
			{Repo: "org/api", Branch: "orc/x", From: "main", Manifest: "secret: manifest"},
			{Repo: "org/web", ReadOnly: true},
		}}}
	require.NoError(t, f.jobs.Put(context.Background(), job))

	var ws cp.JobWorkspaceView
	require.Equal(t, http.StatusOK, f.get(t, "/api/jobs/"+url.PathEscape(job.ID)+"/workspace", &ws))
	require.Equal(t, []cp.RepoView{
		{Repo: "org/api", Branch: "orc/x", From: "main"},
		{Repo: "org/web", ReadOnly: true},
	}, ws.Repos)

	req := httptest.NewRequest(http.MethodGet, "/api/jobs/"+url.PathEscape(job.ID)+"/workspace", nil)
	req.SetBasicAuth("admin", "pw")
	rr := httptest.NewRecorder()
	f.api.ServeHTTP(rr, req)
	require.NotContains(t, rr.Body.String(), "manifest")

	require.Equal(t, http.StatusNotFound, f.get(t, "/api/jobs/"+url.PathEscape("nope/1")+"/workspace", nil))
}

func TestUIConfigEndpoints(t *testing.T) {
	cfg := cp.APIConfig{Username: "admin", Password: "pw"}
	get := func(api *cp.API, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.SetBasicAuth("admin", "pw")
		rr := httptest.NewRecorder()
		api.ServeHTTP(rr, req)
		return rr
	}

	def := cp.NewAPI(cp.APIDeps{}, cfg)
	rr := get(def, "/api/ui")
	require.Equal(t, 200, rr.Code)
	require.JSONEq(t, `{"title":"orc","icon":""}`, rr.Body.String())
	require.Equal(t, 404, get(def, "/api/ui/icon").Code)

	set := cp.NewAPI(cp.APIDeps{UIConfig: cp.UIConfig{Title: "Acme", Icon: []byte("<svg/>"), IconType: "image/svg+xml"}}, cfg)
	rr = get(set, "/api/ui")
	require.JSONEq(t, `{"title":"Acme","icon":"/api/ui/icon"}`, rr.Body.String())
	rr = get(set, "/api/ui/icon")
	require.Equal(t, 200, rr.Code)
	require.Equal(t, "image/svg+xml", rr.Header().Get("Content-Type"))
	require.Equal(t, "nosniff", rr.Header().Get("X-Content-Type-Options"))
	require.NotEmpty(t, rr.Header().Get("Content-Security-Policy"))
	require.Equal(t, "<svg/>", rr.Body.String())

	noAuth := httptest.NewRecorder()
	set.ServeHTTP(noAuth, httptest.NewRequest(http.MethodGet, "/api/ui", nil))
	require.Equal(t, 401, noAuth.Code)
}

func TestAPIOldStreamsGone(t *testing.T) {
	f := newAPIFixture(t, nil)
	for _, path := range []string{"/api/workflow-runs/demo%2F1/stream", "/api/jobs/demo%2F1%2Fplan%2F1/stream", "/api/chats/stream", "/api/chats/c1/stream"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.SetBasicAuth("admin", "pw")
		rr := httptest.NewRecorder()
		f.api.ServeHTTP(rr, req)
		require.Equal(t, http.StatusNotFound, rr.Code, path)
	}
}

func TestAPIWorkflowRunAsyncs(t *testing.T) {
	f := newAPIFixture(t, nil)
	ctx := context.Background()
	mk := func(r core.WorkflowRun) {
		require.NoError(t, f.writer.Create(ctx, r))
	}
	mk(core.WorkflowRun{ID: "p/1", WorkflowName: "p", Status: core.WorkflowRunSuccess, CreatedAt: t0, UpdatedAt: t0})

	var d cp.WorkflowRunDetail
	require.Equal(t, http.StatusOK, f.get(t, "/api/workflow-runs/p%2F1", &d))
	require.NotNil(t, d.Asyncs)
	require.Empty(t, d.Asyncs, "no children")

	mk(core.WorkflowRun{ID: "p/1/a/1", ParentID: "p/1", ParentNode: "a", ParentNodeRun: 1, Async: true, Inline: true, ResultNode: "a",
		WorkflowName: "p", Status: core.WorkflowRunSuccess, Output: map[string]any{"x": 1}, CreatedAt: t0.Add(time.Second), UpdatedAt: t0.Add(2 * time.Second)})
	require.NoError(t, f.runs.Upsert(ctx, core.NodeRun{WorkflowRunID: "p/1/a/1", NodeID: "a", Number: 1, Status: core.NodeRunDone, StartedAt: t0}))
	mk(core.WorkflowRun{ID: "p/1/a/2", ParentID: "p/1", ParentNode: "a", ParentNodeRun: 2, Async: true, Inline: true, ResultNode: "a",
		WorkflowName: "p", Status: core.WorkflowRunRunning, CreatedAt: t0.Add(3 * time.Second), UpdatedAt: t0.Add(3 * time.Second)})
	mk(core.WorkflowRun{ID: "p/1/b/1", ParentID: "p/1", ParentNode: "b", ParentNodeRun: 1, Async: true, WorkflowName: "task",
		Status: core.WorkflowRunFailed, Error: "boom", CreatedAt: t0.Add(time.Second), UpdatedAt: t0.Add(time.Second)})
	mk(core.WorkflowRun{ID: "p/1/m/k", ParentID: "p/1", ParentNode: "m", WorkflowName: "task", Status: core.WorkflowRunRunning, CreatedAt: t0, UpdatedAt: t0})

	require.Equal(t, http.StatusOK, f.get(t, "/api/workflow-runs/p%2F1", &d))
	require.Len(t, d.Asyncs, 3, "map children are not included")
	by := map[string]cp.AsyncView{}
	for _, a := range d.Asyncs {
		by[a.ChildID] = a
	}
	one := by["p/1/a/1"]
	require.Equal(t, "a", one.Node)
	require.Equal(t, 1, one.NodeRun)
	require.True(t, one.Inline)
	require.Equal(t, "p/1/a/1/a/1", one.JobID)
	require.Equal(t, map[string]any{"x": float64(1)}, one.Output)
	require.Nil(t, one.Attention)
	run := by["p/1/a/2"]
	require.Equal(t, "running", run.Status)
	require.Equal(t, "p/1/a/2", run.ChildID, "a running child without node runs does not fail the request")
	require.Empty(t, run.JobID)
	failed := by["p/1/b/1"]
	require.False(t, failed.Inline)
	require.Equal(t, "boom", failed.Error)
	require.NotNil(t, failed.Attention)
}
