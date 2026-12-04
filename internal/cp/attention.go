package cp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"orc/internal/core"
)

// Attention states of an instance.
const (
	AttentionWorking = "working"
	AttentionWaiting = "waiting"
	AttentionBlocked = "blocked"
	AttentionDone    = "done"
	AttentionFailed  = "failed"
)

// PathStep is one hop from a parent down to the child that is the origin
// of a bubbled attention: the child instance, the map node of its parent
// and its key in that map.
type PathStep struct {
	Instance string `json:"instance"`
	Node     string `json:"node"`
	Key      string `json:"key"`
}

// AttentionView says whether an instance needs a human and why.
type AttentionView struct {
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
	// WaitingFor is the current wait's stored subscription filters, one
	// entry per event type: the type, then the match as JSON.
	WaitingFor []string  `json:"waiting_for,omitempty"`
	Since      time.Time `json:"since"`
	// Node is the node the state comes from (of the origin when bubbled).
	Node string `json:"node,omitempty"`
	// Path lists the instances from the parent down to the origin; empty
	// when the attention is the instance's own.
	Path []PathStep `json:"path,omitempty"`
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

// attentionDeriver derives attention on read. It memoizes per instance,
// so one is made per request.
type attentionDeriver struct {
	d    APIDeps
	memo map[string]*AttentionView
}

func newAttentionDeriver(d APIDeps) *attentionDeriver {
	return &attentionDeriver{d: d, memo: map[string]*AttentionView{}}
}

// of returns the attention of an instance: from the status when it ended
// (nothing else is read), else derived from its state, its current wait
// and its running children, the worst one winning. nil when the instance
// has no state yet.
func (a *attentionDeriver) of(ctx context.Context, inst core.Instance) (*AttentionView, error) {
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

func (a *attentionDeriver) derive(ctx context.Context, inst core.Instance) (*AttentionView, error) {
	switch inst.Status {
	case core.InstanceRunning:
	case core.InstanceFailed:
		return &AttentionView{State: AttentionFailed, Reason: inst.Error, Since: inst.UpdatedAt}, nil
	default: // success, or ended from the outside (terminated, interrupted)
		return &AttentionView{State: AttentionDone, Since: inst.UpdatedAt}, nil
	}
	st, err := a.d.Instances.State(ctx, inst.ID)
	if errors.Is(err, core.ErrNotFound) {
		return nil, nil //nolint:nilnil // no state yet: no attention
	}
	if err != nil {
		return nil, fmt.Errorf("instance state: %w", err)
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
			if it.ChildID == "" || it.Status != core.MapItemRunning {
				continue
			}
			ca, err := a.child(ctx, it.ChildID)
			if err != nil {
				return nil, err
			}
			if ca == nil || attentionRank(ca.State) <= attentionRank(best.State) {
				continue
			}
			b := *ca
			b.Path = append([]PathStep{{Instance: it.ChildID, Node: m.NodeID, Key: it.Key}}, ca.Path...)
			best = b
		}
	}
	return &best, nil
}

// child is the attention of a map item's child; nil when it is gone,
// ended or has no state.
func (a *attentionDeriver) child(ctx context.Context, id string) (*AttentionView, error) {
	c, err := a.d.Instances.Get(ctx, id)
	if errors.Is(err, core.ErrNotFound) {
		return nil, nil //nolint:nilnil // the item's child is gone
	}
	if err != nil {
		return nil, fmt.Errorf("child instance: %w", err)
	}
	if c.Status != core.InstanceRunning {
		return nil, nil //nolint:nilnil // an ended child needs nobody
	}
	return a.of(ctx, c)
}

// own is the attention of a running instance by itself.
func (a *attentionDeriver) own(ctx context.Context, inst core.Instance, st core.InstanceState) (AttentionView, error) {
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
			if r.NodeID == st.Node && (cur == nil || r.Visit >= cur.Visit) {
				cur = &runs[i]
			}
		}
	}
	if cur != nil {
		v.Node, v.Since = cur.NodeID, cur.StartedAt
	}
	isWait := false
	def, err := a.d.Definitions.Get(ctx, inst.DefinitionHash)
	switch {
	case err == nil:
		for _, n := range def.Nodes {
			if n.ID == v.Node {
				isWait = n.Type == "wait"
			}
		}
	case !errors.Is(err, core.ErrNotFound):
		return v, fmt.Errorf("definition: %w", err)
	}
	if !isWait {
		return v, nil
	}
	v.State = AttentionWaiting
	if a.d.Subscriptions != nil {
		subs, err := a.d.Subscriptions.ForInstance(ctx, inst.ID)
		if err != nil {
			return v, fmt.Errorf("subscriptions: %w", err)
		}
		for _, s := range subs {
			for _, f := range s.Events {
				v.WaitingFor = append(v.WaitingFor, filterString(f))
			}
		}
	}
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

// failureReason is "node#visit exhausted budget ...: error".
func failureReason(f *core.Failure) string {
	s := fmt.Sprintf("%s#%d", f.Node, f.Visit)
	if f.Budget != nil {
		s += fmt.Sprintf(" exhausted budget %s (max %d)", f.Budget.Name, f.Budget.Max)
	}
	if f.Error != "" {
		s += ": " + f.Error
	}
	return s
}
