package nodes

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"orc/internal/core"
)

// scheduler is the deterministic map planning loop. Its state is derived
// only from durable results (expansion step, child messages).
type scheduler struct {
	m        *Map
	x        core.ExecContext
	spec     core.NodeSpec
	exp      core.MapExpansion
	total    int
	perGroup int
	running  int
	groups   map[string]int
	idx      map[string]int
	// interrupted: the workflow run took an interrupt; no item starts any
	// more, the running children (interrupted too) are waited for.
	interrupted bool
}

func (s *scheduler) limits() {
	s.groups = map[string]int{}
	s.idx = map[string]int{}
	for i, it := range s.exp.Items {
		s.idx[it.Key] = i
	}
	if _, ok := s.spec.Attrs["group"]; ok {
		s.perGroup = 1
	}
	c, _ := s.spec.Attrs["concurrency"].(map[string]any)
	if n, ok := c["total"].(float64); ok {
		s.total = int(n)
	}
	if n, ok := c["per_group"].(float64); ok {
		s.perGroup = int(n)
	}
}

func (s *scheduler) run(ctx context.Context) error {
	for {
		if err := s.startReady(ctx); err != nil {
			return err
		}
		if s.running == 0 {
			return s.blockStuck(ctx)
		}
		res, i, err := s.recvChild(ctx)
		if err != nil {
			return err
		}
		it := &s.exp.Items[i]
		s.running--
		s.groups[it.Group]--
		it.Output = res.Output
		it.Status = core.MapItemStatusOf(res.Status)
		if it.Status == core.MapItemFailed {
			s.block(it.Key)
		}
		if err := s.project(ctx, "result:"+it.Key); err != nil {
			return err
		}
	}
}

// startReady starts pending items whose needs are done, in list order,
// within the concurrency limits, unless the workflow run was interrupted.
func (s *scheduler) startReady(ctx context.Context) error {
	checked := false
	for i := range s.exp.Items {
		it := s.exp.Items[i]
		if it.Status != core.MapItemPending || !s.needsDone(it) {
			continue
		}
		if s.total > 0 && s.running >= s.total {
			return nil
		}
		if it.Group != "" && s.perGroup > 0 && s.groups[it.Group] >= s.perGroup {
			continue
		}
		if !checked && !s.interrupted {
			checked = true
			ok, err := s.x.Interrupted(ctx)
			if err != nil {
				return fmt.Errorf("item %s: %w", it.Key, err)
			}
			s.interrupted = ok
		}
		if s.interrupted {
			return nil
		}
		if err := s.start(ctx, i); err != nil {
			return err
		}
	}
	return nil
}

func (s *scheduler) needsDone(it core.MapItem) bool {
	for _, n := range it.Needs {
		if s.exp.Items[s.idx[n]].Status != core.MapItemDone {
			return false
		}
	}
	return true
}

func (s *scheduler) start(ctx context.Context, i int) error {
	it := &s.exp.Items[i]
	needsResults := map[string]any{}
	for _, n := range it.Needs {
		needsResults[n] = s.exp.Items[s.idx[n]].Output
	}
	var with map[string]any
	if err := s.x.Durable.Step(ctx, s.x.Prefix+"/with:"+it.Key, func(ctx context.Context) (any, error) {
		w, ok := s.spec.Attrs["with"]
		if !ok {
			return map[string]any{}, nil
		}
		env := withScope(s.x.Env, map[string]any{"item": it.Item, "needs_results": needsResults})
		v, err := s.x.Eval.Render(ctx, env, w)
		if err != nil {
			return nil, fmt.Errorf("render with: %w", err)
		}
		return v, nil
	}, &with); err != nil {
		return fmt.Errorf("item %s: %w", it.Key, err)
	}
	var image string
	if v, _ := s.spec.Attrs["sandbox"].(string); v != SandboxParent {
		var err error
		if image, err = s.inheritedImage(ctx, it.Key); err != nil {
			return fmt.Errorf("item %s: %w", it.Key, err)
		}
	}
	it.Attempt++
	it.ChildID = s.childID(it.Key, it.Attempt)
	child := core.RunInput{
		WorkflowRunID: it.ChildID, WorkflowHash: s.exp.RunHash, Input: with,
		ParentID: s.x.WorkflowRun.WorkflowRunID, ParentNode: s.spec.ID, Key: it.Key, Subject: s.x.WorkflowRun.Subject,
	}
	if v, _ := s.spec.Attrs["sandbox"].(string); v == SandboxParent {
		child.SandboxRunID = s.x.WorkflowRun.SandboxOwner()
	} else {
		child.Image = image
	}
	// The item is stored as running before the child starts, so a terminate
	// at any moment finds the child it may have started.
	it.Status = core.MapItemRunning
	if err := s.project(ctx, "start:"+it.Key); err != nil {
		return err
	}
	if err := s.x.Durable.StartChild(ctx, child); err != nil {
		startErr := fmt.Errorf("start child %s: %w", it.ChildID, err)
		if errors.Is(err, core.ErrInterrupted) {
			return startErr
		}
		it.Status = core.MapItemPending
		it.Attempt--
		it.ChildID = ""
		if it.Attempt > 0 {
			it.ChildID = s.childID(it.Key, it.Attempt)
		}
		if perr := s.project(ctx, "unstart:"+it.Key); perr != nil {
			return errors.Join(startErr, perr)
		}
		return startErr
	}
	s.running++
	s.groups[it.Group]++
	return nil
}

// childID is the deterministic ID of the child workflow run of an attempt.
func (s *scheduler) childID(key string, attempt int) string {
	id := fmt.Sprintf("%s/%s/%s", s.x.WorkflowRun.WorkflowRunID, s.spec.ID, key)
	if attempt > 1 {
		id = fmt.Sprintf("%s@%d", id, attempt)
	}
	return id
}

// inheritedImage renders the parent's effective workflow-level image (its own
// sandbox.image, else the one it inherited) for a child with its own sandbox;
// empty when there is none.
func (s *scheduler) inheritedImage(ctx context.Context, key string) (string, error) {
	tmpl, ok := s.x.Workflow.Sandbox["image"]
	if !ok {
		return s.x.WorkflowRun.Image, nil
	}
	var image any
	if err := s.x.Durable.Step(ctx, s.x.Prefix+"/image:"+key, func(ctx context.Context) (any, error) {
		v, err := s.x.Eval.Render(ctx, s.x.Env, tmpl)
		if err != nil {
			return nil, fmt.Errorf("render sandbox.image: %w", err)
		}
		return v, nil
	}, &image); err != nil {
		return "", err
	}
	return imageName(image)
}

// recvChild waits for the result of a running child of this map. An
// interrupt of the workflow run does not cut it short: the children are
// interrupted too and each ends through its own route.
func (s *scheduler) recvChild(ctx context.Context) (core.ChildResult, int, error) {
	for {
		var res core.ChildResult
		ok, err := s.x.Durable.Recv(ctx, core.TopicChild, childRecvTimeout, &res)
		if errors.Is(err, core.ErrInterrupted) {
			s.interrupted = true
			continue
		}
		if err != nil {
			return res, 0, fmt.Errorf("recv child: %w", err)
		}
		if !ok {
			continue
		}
		i, known := s.idx[res.Key]
		if known && s.exp.Items[i].ChildID == res.WorkflowRunID && s.exp.Items[i].Status == core.MapItemRunning {
			return res, i, nil
		}
	}
}

// block marks every pending descendant of key as blocked.
func (s *scheduler) block(key string) {
	for i := range s.exp.Items {
		it := &s.exp.Items[i]
		if it.Status != core.MapItemPending {
			continue
		}
		for _, n := range it.Needs {
			if n == key {
				it.Status = core.MapItemBlocked
				s.block(it.Key)
				break
			}
		}
	}
}

// blockStuck marks pending items that can never start as blocked.
func (s *scheduler) blockStuck(ctx context.Context) error {
	changed := false
	for i := range s.exp.Items {
		if s.exp.Items[i].Status == core.MapItemPending {
			s.exp.Items[i].Status = core.MapItemBlocked
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return s.project(ctx, "blocked")
}

func (s *scheduler) project(ctx context.Context, what string) error {
	exp := s.exp
	if err := s.x.Durable.Step(ctx, s.x.Prefix+"/"+what, func(ctx context.Context) (any, error) {
		if err := s.m.maps.Upsert(ctx, exp); err != nil {
			return nil, fmt.Errorf("save expansion: %w", err)
		}
		return nil, nil
	}, nil); err != nil {
		return fmt.Errorf("project %s: %w", what, err)
	}
	return nil
}

func (s *scheduler) outcome() core.Outcome {
	results := map[string]any{}
	failed, blocked := []any{}, []any{}
	for _, it := range s.exp.Items {
		switch it.Status {
		case core.MapItemDone:
			results[it.Key] = it.Output
		case core.MapItemFailed:
			failed = append(failed, it.Key)
		case core.MapItemBlocked:
			blocked = append(blocked, it.Key)
		case core.MapItemPending, core.MapItemRunning:
		}
	}
	out := map[string]any{"results": results, "failed": failed, "blocked": blocked}
	if len(failed) == 0 && len(blocked) == 0 {
		return core.Outcome{Port: PortDone, Output: out}
	}
	out["error"] = fmt.Sprintf("failed items: %s; blocked: %s", keyList(failed), keyList(blocked))
	return core.Outcome{Port: PortFailed, Output: out}
}

func keyList(keys []any) string {
	if len(keys) == 0 {
		return "none"
	}
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprint(k)
	}
	return strings.Join(parts, ", ")
}
