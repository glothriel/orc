package cp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"orc/internal/core"
)

// Attention states of a workflow run.
const (
	AttentionWorking = "working"
	AttentionWaiting = "waiting"
	AttentionBlocked = "blocked"
	AttentionDone    = "done"
	AttentionFailed  = "failed"
)

// PathStep is one hop from a parent down to the child that is the origin
// of a bubbled attention: the child workflow run, the map node of its parent
// and its key in that map.
type PathStep struct {
	WorkflowRun string `json:"workflow_run"`
	Node        string `json:"node"`
	Key         string `json:"key"`
}

// AttentionView says whether a workflow run needs a human and why.
type AttentionView struct {
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
	// WaitingFor is the current wait's stored subscription filters, one
	// entry per event type: the type, then the match as JSON.
	WaitingFor []string `json:"waiting_for,omitempty"`
	// WaitingOn says the wait in plain words, with a link when a plugin
	// gives one; set whenever WaitingFor is.
	WaitingOn *WaitingOnView `json:"waiting_on,omitempty"`
	Since     time.Time      `json:"since"`
	// Node is the node the state comes from (of the origin when bubbled);
	// Node run is its failed node run when the state comes from a failure.
	Node   string `json:"node,omitempty"`
	Number int    `json:"number,omitempty"`
	// Path lists the workflow runs from the parent down to the origin; empty
	// when the attention is the workflow run's own.
	Path []PathStep `json:"path,omitempty"`
}

// WaitingOnView is what a workflow run waits on in words, e.g. "a review or
// a comment on glothriel/orc#334", and where to see it.
type WaitingOnView struct {
	Text string     `json:"text"`
	Link *core.Link `json:"link,omitempty"`
}

func attentionRank(state string) int {
	switch state {
	case AttentionBlocked:
		return 3
	case AttentionWaiting:
		return 2
	}
	return 1
}

// attentionDeriver derives attention on read. It memoizes per workflow run,
// so one is made per request.
type attentionDeriver struct {
	d       APIDeps
	memo    map[string]*AttentionView
	ownMemo map[string]*AttentionView
}

func newAttentionDeriver(d APIDeps) *attentionDeriver {
	return &attentionDeriver{d: d, memo: map[string]*AttentionView{}, ownMemo: map[string]*AttentionView{}}
}

// of returns the attention of a workflow run: from the status when it ended
// (nothing else is read), else derived from its state, its current wait
// and its running children, the worst one winning. nil when the workflow run
// has no state yet.
func (a *attentionDeriver) of(ctx context.Context, inst core.WorkflowRun) (*AttentionView, error) {
	if v, ok := a.memo[inst.ID]; ok {
		return v, nil
	}
	v, err := a.derive(ctx, inst)
	if err != nil {
		return nil, err
	}
	a.memo[inst.ID] = v
	return v, nil
}

// ownOf is the attention of a workflow run by itself, not bubbled from its
// children (running: its own node or wait; failed: its own failure;
// ended: done). Memoized apart from of.
func (a *attentionDeriver) ownOf(ctx context.Context, inst core.WorkflowRun) (*AttentionView, error) {
	if v, ok := a.ownMemo[inst.ID]; ok {
		return v, nil
	}
	var v *AttentionView
	switch inst.Status {
	case core.WorkflowRunRunning:
		st, err := a.d.WorkflowRuns.State(ctx, inst.ID)
		switch {
		case errors.Is(err, core.ErrNotFound):
		case err != nil:
			return nil, fmt.Errorf("workflow run state: %w", err)
		default:
			o, err := a.own(ctx, inst, st)
			if err != nil {
				return nil, err
			}
			v = &o
		}
	case core.WorkflowRunFailed:
		var err error
		if v, err = a.failedWith(ctx, inst, false); err != nil {
			return nil, err
		}
	default:
		v = &AttentionView{State: AttentionDone, Since: inst.UpdatedAt}
	}
	a.ownMemo[inst.ID] = v
	return v, nil
}

func (a *attentionDeriver) derive(ctx context.Context, inst core.WorkflowRun) (*AttentionView, error) {
	switch inst.Status {
	case core.WorkflowRunRunning:
		return a.running(ctx, inst)
	case core.WorkflowRunFailed:
		return a.failed(ctx, inst)
	default: // success, or ended from the outside (terminated, interrupted)
		return &AttentionView{State: AttentionDone, Since: inst.UpdatedAt}, nil
	}
}

// running is the attention of a running workflow run: its own, or the worst
// of its running map items' children when that one is worse.
func (a *attentionDeriver) running(ctx context.Context, inst core.WorkflowRun) (*AttentionView, error) {
	st, err := a.d.WorkflowRuns.State(ctx, inst.ID)
	if errors.Is(err, core.ErrNotFound) {
		return nil, nil //nolint:nilnil // no state yet: no attention
	}
	if err != nil {
		return nil, fmt.Errorf("workflow run state: %w", err)
	}
	best, err := a.own(ctx, inst, st)
	if err != nil {
		return nil, err
	}
	maps, err := a.d.Maps.List(ctx, inst.ID)
	if err != nil {
		return nil, fmt.Errorf("maps: %w", err)
	}
	for _, m := range maps {
		for _, it := range m.Items {
			if it.Status != core.MapItemRunning {
				continue
			}
			ca, err := a.child(ctx, it, core.WorkflowRunRunning)
			if err != nil {
				return nil, err
			}
			if ca == nil || attentionRank(ca.State) <= attentionRank(best.State) {
				continue
			}
			best = bubbled(m, it, ca)
		}
	}
	return &best, nil
}

// failed is the attention of a failed workflow run: its last failed node run,
// or, when that node run is a map's, the first of its failed items'
// children; the workflow run's error when it has no recorded failure.
func (a *attentionDeriver) failed(ctx context.Context, inst core.WorkflowRun) (*AttentionView, error) {
	return a.failedWith(ctx, inst, true)
}

// failedWith is failed; without descend it stops at the workflow run's own
// failure.
func (a *attentionDeriver) failedWith(ctx context.Context, inst core.WorkflowRun, descend bool) (*AttentionView, error) {
	v := AttentionView{State: AttentionFailed, Reason: inst.Error, Since: inst.UpdatedAt}
	st, err := a.d.WorkflowRuns.State(ctx, inst.ID)
	if errors.Is(err, core.ErrNotFound) {
		return &v, nil
	}
	if err != nil {
		return nil, fmt.Errorf("workflow run state: %w", err)
	}
	f := st.Failure
	if f == nil {
		return &v, nil
	}
	v.Node, v.Number = f.Node, f.Number
	if why := failureWhy(f); why != "" {
		v.Reason = why
	}
	if !descend {
		return &v, nil
	}
	maps, err := a.d.Maps.List(ctx, inst.ID)
	if err != nil {
		return nil, fmt.Errorf("maps: %w", err)
	}
	for _, m := range maps {
		if m.NodeID != f.Node {
			continue
		}
		for _, it := range m.Items {
			if it.Status != core.MapItemFailed {
				continue
			}
			ca, err := a.child(ctx, it, core.WorkflowRunFailed)
			if err != nil {
				return nil, err
			}
			if ca != nil {
				b := bubbled(m, it, ca)
				return &b, nil
			}
		}
	}
	return &v, nil
}

// bubbled is the attention of a map item's child seen from the map's
// workflow run: the child's, one step longer.
func bubbled(m core.MapExpansion, it core.MapItem, ca *AttentionView) AttentionView {
	b := *ca
	b.Path = append([]PathStep{{WorkflowRun: it.ChildID, Node: m.NodeID, Key: it.Key}}, ca.Path...)
	return b
}

// child is the attention of a map item's child when the child has the
// status; nil when it has none, is gone, has another status or no state.
func (a *attentionDeriver) child(ctx context.Context, it core.MapItem, status core.WorkflowRunStatus) (*AttentionView, error) {
	if it.ChildID == "" {
		return nil, nil //nolint:nilnil // the item never started
	}
	c, err := a.d.WorkflowRuns.Get(ctx, it.ChildID)
	if errors.Is(err, core.ErrNotFound) {
		return nil, nil //nolint:nilnil // the item's child is gone
	}
	if err != nil {
		return nil, fmt.Errorf("child workflow run: %w", err)
	}
	if c.Status != status {
		return nil, nil //nolint:nilnil // not the child sought
	}
	return a.of(ctx, c)
}

// own is the attention of a running workflow run by itself.
func (a *attentionDeriver) own(ctx context.Context, inst core.WorkflowRun, st core.WorkflowRunState) (AttentionView, error) {
	// The stored state names the last node that finished, so a node that
	// is running (a wait, in particular) comes from the node runs.
	v := AttentionView{State: AttentionWorking, Node: st.Node, Since: inst.UpdatedAt}
	runs, err := a.d.NodeRuns.List(ctx, inst.ID)
	if err != nil {
		return v, fmt.Errorf("node runs: %w", err)
	}
	var cur *core.NodeRun
	for i, r := range runs {
		if r.Status == core.NodeRunRunning && (cur == nil || !r.StartedAt.Before(cur.StartedAt)) {
			cur = &runs[i]
		}
	}
	if cur == nil {
		for i, r := range runs {
			if r.NodeID == st.Node && (cur == nil || r.Number >= cur.Number) {
				cur = &runs[i]
			}
		}
	}
	if cur != nil {
		v.Node, v.Since = cur.NodeID, cur.StartedAt
	}
	isWait := false
	def, err := a.d.Workflows.Get(ctx, inst.WorkflowHash)
	switch {
	case err == nil:
		for _, n := range def.Nodes {
			if n.ID == v.Node {
				isWait = n.Type == "wait"
			}
		}
	case !errors.Is(err, core.ErrNotFound):
		return v, fmt.Errorf("workflow: %w", err)
	}
	if !isWait {
		return v, nil
	}
	if a.d.Subscriptions != nil {
		subs, err := a.d.Subscriptions.ForWorkflowRun(ctx, inst.ID)
		if err != nil {
			return v, fmt.Errorf("subscriptions: %w", err)
		}
		// The wait has not subscribed yet (it is starting, or takes a
		// pending event): it is working, not waiting or blocked. A wait
		// that subscribed and holds no subscription any more has taken
		// its event and is ending: it is still reported as waiting.
		if len(subs) == 0 && (cur == nil || !cur.Subscribed) {
			return v, nil
		}
		var filters []core.EventFilter
		for _, s := range subs {
			for _, f := range s.Events {
				v.WaitingFor = append(v.WaitingFor, filterString(f))
				filters = append(filters, f)
			}
		}
		v.WaitingOn = describeWait(a.d.EventDescribers, filters)
	}
	v.State = AttentionWaiting
	if f := st.Failure; f != nil {
		v.State = AttentionBlocked
		v.Reason = failureReason(f)
	}
	return v, nil
}

func filterString(f core.EventFilter) string {
	if len(f.Match) == 0 {
		return f.Type
	}
	b, err := json.Marshal(f.Match)
	if err != nil {
		return f.Type
	}
	return f.Type + " " + string(b)
}

// failureReason is "node#number exhausted budget ...: error".
func failureReason(f *core.Failure) string {
	s := fmt.Sprintf("%s#%d", f.Node, f.Number)
	if why := failureWhy(f); why != "" {
		sep := ": "
		if f.Budget != nil {
			sep = " "
		}
		s += sep + why
	}
	return s
}

// failureWhy is "exhausted budget ...: error", either part when alone.
func failureWhy(f *core.Failure) string {
	var parts []string
	if f.Budget != nil {
		parts = append(parts, fmt.Sprintf("exhausted budget %s (max %d)", f.Budget.Name, f.Budget.Max))
	}
	if f.Error != "" {
		parts = append(parts, f.Error)
	}
	return strings.Join(parts, ": ")
}

// describeWait puts the filters of a wait in words: the whats of one target
// are grouped ("a review or a comment on org/repo#1"); a filter no describer
// knows is "an event <type>". The link is the first one given. nil without
// filters.
func describeWait(describers []core.EventDescriber, filters []core.EventFilter) *WaitingOnView {
	type group struct {
		target string
		whats  []string
	}
	var groups []*group
	var link *core.Link
	add := func(target, what string) {
		for _, g := range groups {
			if g.target == target {
				for _, w := range g.whats {
					if w == what {
						return
					}
				}
				g.whats = append(g.whats, what)
				return
			}
		}
		groups = append(groups, &group{target: target, whats: []string{what}})
	}
	for _, f := range filters {
		var d core.EventDescription
		found := false
		for _, ds := range describers {
			if d, found = ds.DescribeEvent(f); found {
				break
			}
		}
		if !found {
			add("", "an event "+f.Type)
			continue
		}
		if link == nil && d.Link != nil {
			l := *d.Link
			link = &l
		}
		add(d.Target, d.What)
	}
	if len(groups) == 0 {
		return nil
	}
	parts := make([]string, len(groups))
	for i, g := range groups {
		parts[i] = joinOr(g.whats)
		if g.target != "" {
			parts[i] += " on " + g.target
		}
	}
	return &WaitingOnView{Text: strings.Join(parts, " or "), Link: link}
}

// joinOr is "a", "a or b", "a, b or c".
func joinOr(ws []string) string {
	if len(ws) < 2 {
		return strings.Join(ws, "")
	}
	return strings.Join(ws[:len(ws)-1], ", ") + " or " + ws[len(ws)-1]
}
