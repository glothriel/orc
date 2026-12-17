package cp

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"

	"orc/internal/core"
)

// WorkflowRunStarter starts workflow runs of the latest workflow with a name
// (events.WorkflowRunStarter in the composition root).
type WorkflowRunStarter interface {
	Start(ctx context.Context, req core.StartRequest) (string, error)
}

// WorkflowRunStopper stops running workflow runs (engine.Terminate and
// engine.Interrupt on the workflow host in the composition root):
// core.ErrNotFound for an unknown workflow run, core.ErrWorkflowRunEnded for an
// ended one.
type WorkflowRunStopper interface {
	// Terminate stops a workflow run for good, at once.
	Terminate(ctx context.Context, id string) error
	// Interrupt asks a workflow run to stop through its interrupted route.
	Interrupt(ctx context.Context, id string) error
}

// WorkflowRunArchiver archives and unarchives root workflow runs (*ArchiveService):
// core.ErrNotFound for an unknown workflow run, core.ErrNotArchivable for a
// child or (archive) an unfinished root.
type WorkflowRunArchiver interface {
	Archive(ctx context.Context, id string) error
	Unarchive(ctx context.Context, id string) error
}

// WorkflowGetter reads a workflow by hash.
type WorkflowGetter interface {
	Get(ctx context.Context, hash string) (core.Workflow, error)
}

// NodeTypeGetter looks up node types by name.
type NodeTypeGetter interface {
	Get(name string) (core.NodeType, bool)
}

// NodeRunLister lists the node runs of a workflow run.
type NodeRunLister interface {
	List(ctx context.Context, workflowRunID string) ([]core.NodeRun, error)
}

// MapLister lists the map expansions of a workflow run.
type MapLister interface {
	List(ctx context.Context, workflowRunID string) ([]core.MapExpansion, error)
}

// JobEventReader reads job progress events after a sequence number.
type JobEventReader interface {
	After(ctx context.Context, jobID string, after int64) ([]core.JobEvent, error)
}

// WorkerLister lists the known workers (the Registry).
type WorkerLister interface {
	Workers() []core.WorkerInfo
}

// ProxyAuth authenticates requests by the identity headers of a trusted
// reverse proxy (an OAuth proxy). A request with the email header is served
// when the email or any group is on the lists (both lists empty: any), else
// it gets 403. Matching is case-insensitive.
type ProxyAuth struct {
	// EmailHeader defaults to X-Forwarded-Email.
	EmailHeader string
	// GroupsHeader (comma-separated) defaults to X-Forwarded-Groups.
	GroupsHeader string
	Emails       []string
	Groups       []string
}

func (p *ProxyAuth) emailHeader() string {
	if p.EmailHeader == "" {
		return "X-Forwarded-Email"
	}
	return p.EmailHeader
}

func (p *ProxyAuth) groupsHeader() string {
	if p.GroupsHeader == "" {
		return "X-Forwarded-Groups"
	}
	return p.GroupsHeader
}

func (p *ProxyAuth) allows(email string, groupHeaders []string) bool {
	if len(p.Emails) == 0 && len(p.Groups) == 0 {
		return true
	}
	for _, e := range p.Emails {
		if strings.EqualFold(strings.TrimSpace(e), email) {
			return true
		}
	}
	for _, h := range groupHeaders {
		for _, g := range strings.Split(h, ",") {
			g = strings.TrimSpace(g)
			if g == "" {
				continue
			}
			for _, want := range p.Groups {
				if strings.EqualFold(strings.TrimSpace(want), g) {
					return true
				}
			}
		}
	}
	return false
}

// APIConfig holds the HTTP Basic credentials of the API and the optional
// proxy header authentication.
type APIConfig struct {
	Username string
	// Password is a fixed password; PasswordFunc, when set, replaces it and
	// is called for every request that authenticates (a secret ref resolved
	// at use). A failing PasswordFunc rejects the request.
	Password     string
	PasswordFunc func(ctx context.Context) (string, error)
	Proxy        *ProxyAuth
}

// APIDeps are the dependencies of the HTTP API. Front serves every path
// outside /api (nil: 404).
type APIDeps struct {
	Starter WorkflowRunStarter
	Stopper WorkflowRunStopper
	// Archiver archives finished roots; nil: no archive routes.
	Archiver     WorkflowRunArchiver
	WorkflowRuns core.WorkflowRunReader
	Workflows    WorkflowGetter
	NodeRuns     NodeRunLister
	Maps         MapLister
	JobEvents    JobEventReader
	// Jobs explains why a job waits; nil: no waiting reasons.
	Jobs core.JobStore
	// Subscriptions gives the filters a waiting workflow run holds; nil: no
	// waiting_for.
	Subscriptions core.SubscriptionStore
	// SubjectLinkers give the subject links; NodeTypes the output links of
	// node runs; both optional.
	SubjectLinkers []core.SubjectLinker
	// EventDescribers say in words what the filters of a wait wait for.
	EventDescribers []core.EventDescriber
	NodeTypes       NodeTypeGetter
	// Eval renders the workflow run titles; nil: no titles.
	Eval    core.Evaluator
	Workers WorkerLister
	// UI is the plugin UI metadata served on /api/plugins/ui.
	UI []core.UIEntry
	// UIConfig is the whitelabel of the web UI (title and icon); the zero
	// value is the default.
	UIConfig    UIConfig
	Broadcaster Broadcaster
	// Chats serves the side chats; nil: no chat endpoints.
	Chats  *ChatService
	Clock  core.Clock
	Front  http.Handler
	Logger *slog.Logger
}

// API is the HTTP API of the control plane (HTTP Basic on every path it
// serves): /api and the front.
type API struct {
	d   APIDeps
	cfg APIConfig
	mux *http.ServeMux
}

// NewAPI returns the API handler.
func NewAPI(d APIDeps, cfg APIConfig) *API {
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	a := &API{d: d, cfg: cfg, mux: http.NewServeMux()}
	a.mux.HandleFunc("POST /api/workflow-runs", a.startWorkflowRun)
	a.mux.HandleFunc("GET /api/workflow-runs", a.listWorkflowRuns)
	a.mux.HandleFunc("GET /api/workflow-runs/{id}", a.getWorkflowRun)
	a.mux.HandleFunc("GET /api/stream", a.streamTopics)
	if d.Archiver != nil {
		a.mux.HandleFunc("POST /api/workflow-runs/{id}/archive", a.archiveWorkflowRun("archive", d.Archiver.Archive))
		a.mux.HandleFunc("POST /api/workflow-runs/{id}/unarchive", a.archiveWorkflowRun("unarchive", d.Archiver.Unarchive))
	}
	if d.Stopper != nil {
		a.mux.HandleFunc("POST /api/workflow-runs/{id}/terminate", a.stopWorkflowRun("terminate", d.Stopper.Terminate))
		a.mux.HandleFunc("POST /api/workflow-runs/{id}/interrupt", a.stopWorkflowRun("interrupt", d.Stopper.Interrupt))
	}
	a.mux.HandleFunc("GET /api/jobs/{id}/events", a.jobEvents)
	a.mux.HandleFunc("GET /api/jobs/{id}/workspace", a.jobWorkspace)
	a.mux.HandleFunc("GET /api/workers", a.listWorkers)
	a.mux.HandleFunc("GET /api/plugins/ui", a.pluginUI)
	a.mux.HandleFunc("GET /api/ui", a.uiConfig)
	a.mux.HandleFunc("GET /api/ui/icon", a.uiIcon)
	if d.Chats != nil {
		a.mux.HandleFunc("POST /api/workflow-runs/{id}/chats", a.sendChat)
		a.mux.HandleFunc("GET /api/workflow-runs/{id}/chats", a.listChats)
		a.mux.HandleFunc("GET /api/workflow-runs/{id}/chat-targets", a.chatTargets)
		a.mux.HandleFunc("GET /api/chats/{chat}", a.getChat)
	}
	// every other path: the front, except unknown /api/ paths (a pattern
	// "/api/" would hide the 405 of known paths)
	a.mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if d.Front == nil || strings.HasPrefix(r.URL.Path, "/api/") {
			writeError(w, http.StatusNotFound, "not found")
			return
		}
		d.Front.ServeHTTP(w, r)
	})
	return a
}

func (a *API) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if px := a.cfg.Proxy; px != nil {
		if email := strings.TrimSpace(r.Header.Get(px.emailHeader())); email != "" {
			if px.allows(email, r.Header.Values(px.groupsHeader())) {
				a.mux.ServeHTTP(w, r)
				return
			}
			writeError(w, http.StatusForbidden, "forbidden")
			return
		}
	}
	if !a.basicOK(r) {
		w.Header().Set("WWW-Authenticate", `Basic realm="orc"`)
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	a.mux.ServeHTTP(w, r)
}

func (a *API) basicOK(r *http.Request) bool {
	u, p, ok := r.BasicAuth()
	if !ok {
		return false
	}
	password := a.cfg.Password
	if a.cfg.PasswordFunc != nil {
		var err error
		if password, err = a.cfg.PasswordFunc(r.Context()); err != nil {
			a.d.Logger.Error("auth.password cannot be resolved", "err", err)
			return false
		}
	}
	return password != "" &&
		subtle.ConstantTimeCompare([]byte(u), []byte(a.cfg.Username)) == 1 &&
		subtle.ConstantTimeCompare([]byte(p), []byte(password)) == 1
}

// StartRequest is the body of POST /api/workflow-runs.
type StartRequest struct {
	Workflow string         `json:"workflow"`
	Input    map[string]any `json:"input"`
	Subject  string         `json:"subject"`
}

// StartResponse is the answer of POST /api/workflow-runs.
type StartResponse struct {
	ID string `json:"id"`
}

func (a *API) startWorkflowRun(w http.ResponseWriter, r *http.Request) {
	var req StartRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil || req.Workflow == "" {
		writeError(w, http.StatusBadRequest, "expected {workflow, input, subject}")
		return
	}
	id, err := a.d.Starter.Start(r.Context(), core.StartRequest{Workflow: req.Workflow, Input: req.Input, Subject: req.Subject})
	switch {
	case errors.Is(err, core.ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
		return
	case errors.Is(err, core.ErrInvalidInput):
		writeError(w, http.StatusBadRequest, err.Error())
		return
	case err != nil:
		a.d.Logger.Error("start workflow run", "workflow", req.Workflow, "err", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, StartResponse{ID: id})
}

// archiveWorkflowRun handles archive and unarchive: it returns the workflow run,
// 404 for an unknown one and 409 when it cannot be (un)archived.
func (a *API) archiveWorkflowRun(what string, do func(ctx context.Context, id string) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, id := r.Context(), r.PathValue("id")
		err := do(ctx, id)
		switch {
		case errors.Is(err, core.ErrNotFound):
			writeError(w, http.StatusNotFound, "workflow run not found")
			return
		case errors.Is(err, core.ErrNotArchivable):
			writeError(w, http.StatusConflict, err.Error())
			return
		case err != nil:
			a.internal(w, what+" workflow run", err)
			return
		}
		inst, err := a.d.WorkflowRuns.Get(ctx, id)
		if err != nil {
			a.internal(w, "get workflow run", err)
			return
		}
		writeJSON(w, http.StatusOK, a.newViewer().workflowRunView(ctx, inst))
	}
}

// stopWorkflowRun handles terminate (the workflow run ends terminated at once)
// and interrupt (the workflow run takes the interrupt and goes on through its
// interrupted route; repeated, it does nothing): it returns the workflow run,
// 404 for an unknown one and 409 when it already ended.
func (a *API) stopWorkflowRun(what string, stop func(ctx context.Context, id string) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, id := r.Context(), r.PathValue("id")
		err := stop(ctx, id)
		switch {
		case errors.Is(err, core.ErrNotFound):
			writeError(w, http.StatusNotFound, "workflow run not found")
			return
		case errors.Is(err, core.ErrWorkflowRunEnded):
			writeError(w, http.StatusConflict, err.Error())
			return
		case err != nil:
			a.internal(w, what+" workflow run", err)
			return
		}
		inst, err := a.d.WorkflowRuns.Get(ctx, id)
		if err != nil {
			a.internal(w, "get workflow run", err)
			return
		}
		writeJSON(w, http.StatusOK, a.newViewer().workflowRunView(ctx, inst))
	}
}

// Paging of GET /api/workflow-runs: the default and the maximum page size.
const (
	defaultPageSize = 15
	maxPageSize     = 100
)

// WorkflowRunList is the answer of GET /api/workflow-runs: the workflow runs
// of the page and the number of all that match.
type WorkflowRunList struct {
	Items []WorkflowRunView `json:"items"`
	Total int               `json:"total"`
}

// intParam reads a positive integer query parameter, def when absent.
func intParam(q url.Values, name string, def int) (int, error) {
	if !q.Has(name) {
		return def, nil
	}
	n, err := strconv.Atoi(q.Get(name))
	if err != nil || n < 1 {
		return 0, fmt.Errorf("%s must be a number of 1 or more", name)
	}
	return n, nil
}

// listWorkflowRuns lists workflow runs (only roots unless parent is given),
// most recently updated first, with their attention. Roots are paged by page
// and size; the children of parent are not.
func (a *API) listWorkflowRuns(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := core.WorkflowRunFilter{Status: core.WorkflowRunStatus(q.Get("status")), Workflow: q.Get("workflow"), ParentID: q.Get("parent")}
	f.RootsOnly = f.ParentID == ""
	page, err := intParam(q, "page", 1)
	var size int
	if err == nil {
		size, err = intParam(q, "size", defaultPageSize)
	}
	if err == nil && size > maxPageSize {
		err = fmt.Errorf("size must be at most %d", maxPageSize)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !f.RootsOnly {
		page, size = 1, 0
	}
	a.writeWorkflowRuns(w, r, f, page, size)
}

// writeWorkflowRuns answers the list: size 0 means all of them.
func (a *API) writeWorkflowRuns(w http.ResponseWriter, r *http.Request, f core.WorkflowRunFilter, page, size int) {
	q := r.URL.Query()
	list, err := a.d.WorkflowRuns.List(r.Context(), f)
	if err != nil {
		a.internal(w, "list workflow runs", err)
		return
	}
	if f.RootsOnly {
		wantArchived := q.Get("archived") == "1"
		list = slices.DeleteFunc(list, func(i core.WorkflowRun) bool { return i.Archived != wantArchived })
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].UpdatedAt.After(list[j].UpdatedAt) })
	total := len(list)
	if size > 0 {
		start := min((page-1)*size, total)
		list = list[start:min(start+size, total)]
	}
	out := make([]WorkflowRunView, 0, len(list))
	att := newAttentionDeriver(a.d)
	views := a.newViewer()
	tree := q.Get("tree") == "1" && f.RootsOnly
	var kids map[string][]core.WorkflowRun
	if tree {
		if kids, err = a.descendants(r.Context(), list); err != nil {
			a.internal(w, "list descendants", err)
			return
		}
	}
	for _, inst := range list {
		v := views.workflowRunView(r.Context(), inst)
		if v.Attention, err = att.of(r.Context(), inst); err != nil {
			a.internal(w, "attention", err)
			return
		}
		if tree {
			if err = a.fillTree(r.Context(), &v, inst, kids, att, views); err != nil {
				a.internal(w, "tree", err)
				return
			}
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, WorkflowRunList{Items: out, Total: total})
}

// descendants lists the map descendants of the roots with one query,
// grouped by parent and sorted like roots; only those reachable from the
// roots are kept.
func (a *API) descendants(ctx context.Context, roots []core.WorkflowRun) (map[string][]core.WorkflowRun, error) {
	all, err := a.d.WorkflowRuns.List(ctx, core.WorkflowRunFilter{ChildrenOnly: true})
	if err != nil {
		return nil, fmt.Errorf("list: %w", err)
	}
	byParent := map[string][]core.WorkflowRun{}
	for _, c := range all {
		byParent[c.ParentID] = append(byParent[c.ParentID], c)
	}
	kept := map[string][]core.WorkflowRun{}
	var walk func(id string)
	walk = func(id string) {
		cs := byParent[id]
		if len(cs) == 0 {
			return
		}
		sort.SliceStable(cs, func(i, j int) bool { return cs[i].UpdatedAt.After(cs[j].UpdatedAt) })
		kept[id] = cs
		for _, c := range cs {
			walk(c.ID)
		}
	}
	for _, r := range roots {
		walk(r.ID)
	}
	return kept, nil
}

// fillTree sets the children (recursively), the counts of a row. A root keeps its bubbled attention; children carry their own.
func (a *API) fillTree(ctx context.Context, v *WorkflowRunView, inst core.WorkflowRun, kids map[string][]core.WorkflowRun,
	att *attentionDeriver, views *viewer) error {
	if def := views.def(ctx, inst); def != nil {
		runs, err := a.d.NodeRuns.List(ctx, inst.ID)
		if err != nil {
			return fmt.Errorf("node runs: %w", err)
		}
		for _, run := range runs {
			v.Links = append(v.Links, a.outputLinks(*def, run)...)
		}
	}
	for _, c := range kids[inst.ID] {
		cv := views.workflowRunView(ctx, c)
		var err error
		if cv.Attention, err = att.ownOf(ctx, c); err != nil {
			return err
		}
		if err = a.fillTree(ctx, &cv, c, kids, att, views); err != nil {
			return err
		}
		v.Children = append(v.Children, cv)
		if attentionState(cv) != AttentionDone {
			v.Links = append(v.Links, cv.Links...)
		}
		if v.Counts == nil {
			v.Counts = map[string]int{}
		}
		v.Counts[attentionState(cv)]++
		for s, n := range cv.Counts {
			v.Counts[s] += n
		}
	}
	v.Links = dedupeLinks(v.Links)
	return nil
}

// dedupeLinks drops the links whose URL an earlier link already has.
func dedupeLinks(links []core.Link) []core.Link {
	if len(links) < 2 {
		return links
	}
	seen := make(map[string]bool, len(links))
	out := links[:0:0]
	for _, l := range links {
		if seen[l.URL] {
			continue
		}
		seen[l.URL] = true
		out = append(out, l)
	}
	return out
}

// attentionState is the state of a row's attention, made from its status
// when it has none (a workflow run without state yet).
func attentionState(v WorkflowRunView) string {
	if v.Attention != nil {
		return v.Attention.State
	}
	switch v.Status {
	case string(core.WorkflowRunRunning):
		return AttentionWorking
	case string(core.WorkflowRunFailed):
		return AttentionFailed
	}
	return AttentionDone
}

func (a *API) getWorkflowRun(w http.ResponseWriter, r *http.Request) {
	ctx, id := r.Context(), r.PathValue("id")
	inst, err := a.d.WorkflowRuns.Get(ctx, id)
	if errors.Is(err, core.ErrNotFound) {
		writeError(w, http.StatusNotFound, "workflow run not found")
		return
	}
	if err != nil {
		a.internal(w, "get workflow run", err)
		return
	}
	detail := WorkflowRunDetail{WorkflowRun: a.newViewer().workflowRunView(ctx, inst), NodeRuns: []NodeRunView{}, Maps: []MapView{}, Asyncs: []AsyncView{}}
	st, err := a.d.WorkflowRuns.State(ctx, id)
	switch {
	case err == nil:
		sv := stateView(st)
		detail.State = &sv
	case !errors.Is(err, core.ErrNotFound):
		a.internal(w, "workflow run state", err)
		return
	}
	def, err := a.d.Workflows.Get(ctx, inst.WorkflowHash)
	defFound := err == nil
	switch {
	case err == nil:
		detail.Workflow = workflowView(def)
	case errors.Is(err, core.ErrNotFound):
		detail.Workflow = WorkflowView{Name: inst.WorkflowName, Hash: inst.WorkflowHash, Nodes: []NodeView{}, Edges: []EdgeView{}}
	default:
		a.internal(w, "workflow", err)
		return
	}
	runs, err := a.d.NodeRuns.List(ctx, id)
	if err != nil {
		a.internal(w, "node runs", err)
		return
	}
	for _, run := range runs {
		v := nodeRunView(run)
		if defFound {
			v.Links = a.outputLinks(def, run)
			v.Effects = a.outputEffects(def, run)
		}
		if run.Status == core.NodeRunRunning && a.d.Jobs != nil {
			v.Waiting = a.waitingReason(ctx, v.JobID)
		}
		detail.NodeRuns = append(detail.NodeRuns, v)
	}
	maps, err := a.d.Maps.List(ctx, id)
	if err != nil {
		a.internal(w, "maps", err)
		return
	}
	att := newAttentionDeriver(a.d)
	if detail.WorkflowRun.Attention, err = att.of(ctx, inst); err != nil {
		a.internal(w, "attention", err)
		return
	}
	for _, m := range maps {
		mv := mapView(m)
		for i, it := range mv.Items {
			if it.ChildID == "" || (it.Status != string(core.MapItemRunning) && it.Status != string(core.MapItemFailed)) {
				continue
			}
			child, err := a.d.WorkflowRuns.Get(ctx, it.ChildID)
			if errors.Is(err, core.ErrNotFound) {
				continue
			}
			if err != nil {
				a.internal(w, "child workflow run", err)
				return
			}
			if mv.Items[i].Attention, err = att.of(ctx, child); err != nil {
				a.internal(w, "attention", err)
				return
			}
		}
		detail.Maps = append(detail.Maps, mv)
	}
	children, err := a.d.WorkflowRuns.List(ctx, core.WorkflowRunFilter{ParentID: id})
	if err != nil {
		a.internal(w, "child workflow runs", err)
		return
	}
	slices.SortStableFunc(children, func(x, y core.WorkflowRun) int {
		return x.CreatedAt.Compare(y.CreatedAt)
	})
	for _, c := range children {
		if !c.Async {
			continue
		}
		av := AsyncView{Node: c.ParentNode, NodeRun: c.ParentNodeRun, ChildID: c.ID, Status: string(c.Status), Error: c.Error,
			Output: c.Output, Inline: c.Inline, CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt}
		if c.Inline && c.ResultNode != "" {
			cruns, err := a.d.NodeRuns.List(ctx, c.ID)
			if err != nil {
				a.internal(w, "child node runs", err)
				return
			}
			for _, nr := range cruns {
				if nr.NodeID == c.ResultNode {
					av.JobID = nodeRunView(nr).JobID
				}
			}
		}
		if c.Status == core.WorkflowRunRunning || c.Status == core.WorkflowRunFailed {
			if av.Attention, err = att.of(ctx, c); err != nil {
				a.internal(w, "attention", err)
				return
			}
		}
		detail.Asyncs = append(detail.Asyncs, av)
	}
	writeJSON(w, http.StatusOK, detail)
}

// waitingReason says what an unassigned, unfinished job waits for; "" when
// the job is unknown, assigned or finished.
func (a *API) waitingReason(ctx context.Context, jobID string) string {
	job, err := a.d.Jobs.Get(ctx, jobID)
	if err != nil || job.Worker != "" || job.Result != nil {
		return ""
	}
	var params struct {
		Agent string `json:"agent"`
	}
	_ = json.Unmarshal(job.Params, &params)
	repos := make([]string, 0, len(job.Workspace.Repos))
	for _, r := range job.Workspace.Repos {
		repos = append(repos, r.Repo)
	}
	msg := "waiting for a connected worker"
	switch {
	case job.Kind == "agent" && params.Agent != "":
		msg += " with agent " + params.Agent
	case job.Kind == "agent":
		msg += " with an agent"
	}
	if len(repos) > 0 {
		msg += " serving " + strings.Join(repos, ", ")
	}
	return msg
}

// jobWorkspace serves the repositories of a job's workspace, never the
// manifests.
func (a *API) jobWorkspace(w http.ResponseWriter, r *http.Request) {
	if a.d.Jobs == nil {
		writeError(w, http.StatusNotFound, "job not found")
		return
	}
	job, err := a.d.Jobs.Get(r.Context(), r.PathValue("id"))
	if errors.Is(err, core.ErrNotFound) {
		writeError(w, http.StatusNotFound, "job not found")
		return
	}
	if err != nil {
		a.internal(w, "job workspace", err)
		return
	}
	out := JobWorkspaceView{Repos: make([]RepoView, 0, len(job.Workspace.Repos))}
	for _, rr := range job.Workspace.Repos {
		out.Repos = append(out.Repos, RepoView{Repo: rr.Repo, Branch: rr.Branch, From: rr.From, ReadOnly: rr.ReadOnly})
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *API) jobEvents(w http.ResponseWriter, r *http.Request) {
	after, ok := afterParam(w, r)
	if !ok {
		return
	}
	evs, err := a.d.JobEvents.After(r.Context(), r.PathValue("id"), after)
	if err != nil {
		a.internal(w, "job events", err)
		return
	}
	out := make([]JobEventView, 0, len(evs))
	for _, ev := range evs {
		out = append(out, jobEventView(ev))
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *API) listWorkers(w http.ResponseWriter, _ *http.Request) {
	workers := a.d.Workers.Workers()
	out := make([]WorkerInfoView, 0, len(workers))
	for _, e := range workers {
		out = append(out, workerInfoView(e))
	}
	writeJSON(w, http.StatusOK, out)
}

// UILinkView is one entry of the plugin UI metadata.
type UILinkView struct {
	System string   `json:"system"`
	Kind   string   `json:"kind"`
	Label  string   `json:"label"`
	Icon   []string `json:"icon"`
}

// PluginUIView is the response of GET /api/plugins/ui.
type PluginUIView struct {
	Version int          `json:"version"`
	Links   []UILinkView `json:"links"`
}

func (a *API) pluginUI(w http.ResponseWriter, _ *http.Request) {
	links := make([]UILinkView, 0, len(a.d.UI))
	for _, e := range a.d.UI {
		icon := e.Icon
		if icon == nil {
			icon = []string{}
		}
		links = append(links, UILinkView{System: e.System, Kind: e.Kind, Label: e.Label, Icon: icon})
	}
	sort.SliceStable(links, func(i, j int) bool {
		if links[i].System != links[j].System {
			return links[i].System < links[j].System
		}
		return links[i].Kind < links[j].Kind
	})
	writeJSON(w, http.StatusOK, PluginUIView{Version: core.UIVersion, Links: links})
}

// UIConfig is the whitelabel of the web UI from orc.yaml (title and icon),
// not the plugin UI metadata of APIDeps.UI.
type UIConfig struct {
	// Title is shown instead of "orc"; empty means "orc".
	Title string
	// Icon is the validated icon file; empty: no icon.
	Icon []byte
	// IconType is the content type of Icon.
	IconType string
}

// UIConfigView is the response of GET /api/ui.
type UIConfigView struct {
	Title string `json:"title"`
	// Icon is the URL of the icon, empty without a valid one.
	Icon string `json:"icon"`
}

func (a *API) uiConfig(w http.ResponseWriter, _ *http.Request) {
	v := UIConfigView{Title: a.d.UIConfig.Title}
	if v.Title == "" {
		v.Title = "orc"
	}
	if len(a.d.UIConfig.Icon) > 0 {
		v.Icon = "/api/ui/icon"
	}
	writeJSON(w, http.StatusOK, v)
}

func (a *API) uiIcon(w http.ResponseWriter, _ *http.Request) {
	c := a.d.UIConfig
	if len(c.Icon) == 0 {
		writeError(w, http.StatusNotFound, "no icon configured")
		return
	}
	h := w.Header()
	h.Set("Content-Type", c.IconType)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	h.Set("Cache-Control", "no-cache")
	_, _ = w.Write(c.Icon)
}

func (a *API) internal(w http.ResponseWriter, what string, err error) {
	a.d.Logger.Error(what, "err", err)
	writeError(w, http.StatusInternalServerError, what+": "+err.Error())
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// viewer builds the workflow run views of one request; it keeps the
// workflows it read.
type viewer struct {
	a    *API
	defs map[string]*core.Workflow
}

func (a *API) newViewer() *viewer {
	return &viewer{a: a, defs: map[string]*core.Workflow{}}
}

// workflowRunView adds the subject links and the title to the plain view.
func (vw *viewer) workflowRunView(ctx context.Context, inst core.WorkflowRun) WorkflowRunView {
	v := workflowRunView(inst)
	for _, l := range vw.a.d.SubjectLinkers {
		if link, ok := l.SubjectLink(inst.Subject); ok {
			if v.SubjectLink == nil {
				first := link
				v.SubjectLink = &first
			}
			v.Links = append(v.Links, link)
		}
	}
	v.Title = vw.title(ctx, inst)
	return v
}

// def is the workflow of the workflow run, read once per request; nil when
// it is gone.
func (vw *viewer) def(ctx context.Context, inst core.WorkflowRun) *core.Workflow {
	def, ok := vw.defs[inst.WorkflowHash]
	if !ok {
		d, err := vw.a.d.Workflows.Get(ctx, inst.WorkflowHash)
		if err == nil {
			def = &d
		} else if !errors.Is(err, core.ErrNotFound) {
			vw.a.d.Logger.Warn("workflow", "workflow_run", inst.ID, "err", err)
		}
		vw.defs[inst.WorkflowHash] = def
	}
	return def
}

// title renders the workflow's title template with the workflow run input
// (only input is in scope); "" when there is none or it does not render.
func (vw *viewer) title(ctx context.Context, inst core.WorkflowRun) string {
	if vw.a.d.Eval == nil || vw.a.d.Workflows == nil {
		return ""
	}
	def := vw.def(ctx, inst)
	if def == nil || def.Title == "" {
		return ""
	}
	out, err := vw.a.d.Eval.Render(ctx, core.EvalEnv{Scope: map[string]any{"input": inst.Input}}, def.Title)
	if err != nil {
		vw.a.d.Logger.Debug("title: render", "workflow_run", inst.ID, "err", err)
		return ""
	}
	switch t := out.(type) {
	case nil:
		return ""
	case string:
		return t
	default:
		b, _ := json.Marshal(t)
		return string(b)
	}
}

// outputLinks returns the link of the output its node type declares as
// one, when the run's output has it.
func (a *API) outputLinks(def core.Workflow, run core.NodeRun) []core.Link {
	if a.d.NodeTypes == nil || run.Output == nil {
		return nil
	}
	for _, spec := range def.Nodes {
		if spec.ID != run.NodeID {
			continue
		}
		t, ok := a.d.NodeTypes.Get(spec.Type)
		if !ok {
			return nil
		}
		ol, ok := t.(core.OutputLinker)
		if !ok {
			return nil
		}
		key, link, ok := ol.OutputLink(spec)
		if !ok {
			return nil
		}
		url, _ := run.Output[key].(string)
		if url == "" {
			return nil
		}
		link.URL = url
		return []core.Link{link}
	}
	return nil
}

// outputEffects returns the effects of the run's output, when its node
// type reports any.
func (a *API) outputEffects(def core.Workflow, run core.NodeRun) []core.Effect {
	if a.d.NodeTypes == nil || run.Output == nil {
		return nil
	}
	for _, spec := range def.Nodes {
		if spec.ID != run.NodeID {
			continue
		}
		t, ok := a.d.NodeTypes.Get(spec.Type)
		if !ok {
			return nil
		}
		oe, ok := t.(core.OutputEffector)
		if !ok {
			return nil
		}
		return oe.OutputEffects(run.Output)
	}
	return nil
}
