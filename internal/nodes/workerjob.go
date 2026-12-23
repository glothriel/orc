package nodes

import (
	"context"
	"encoding/json"
	"fmt"

	"orc/internal/core"
)

// jobRequest renders the workspace (workflow default merged with the
// node override) and the templated params of a worker job in a durable
// step; raw params are added as they are.
func jobRequest(ctx context.Context, x core.ExecContext, spec core.NodeSpec, kind, pool string, params, raw map[string]any) (core.JobRequest, error) {
	req := core.JobRequest{
		ID:            core.NodeRunID(x.WorkflowRun.WorkflowRunID, x.Node, x.Number),
		WorkflowRunID: x.WorkflowRun.WorkflowRunID, SandboxRunID: x.WorkflowRun.SandboxRunID, Node: x.Node, Number: x.Number, Kind: kind, ConcurrencyPool: pool,
	}
	tmpl := mergeWorkspace(x.Workflow.Workspace, spec.Workspace)
	imageTmpl, named := spec.Sandbox["image"]
	if !named {
		imageTmpl, named = x.Workflow.Sandbox["image"]
	}
	in := map[string]any{"workspace": tmpl, "params": params}
	if named {
		in["image"] = imageTmpl
	}
	access := mergeAccess(x.Workflow.Sandbox, spec.Sandbox)
	if kind == "agent" || kind == "shell" {
		if len(access) > 0 {
			in["access"] = access
		}
	}
	if kind == "agent" || kind == "shell" {
		// rendered apart, merged per name after: either may be one template
		for k, sb := range map[string]map[string]any{"workflowCaches": x.Workflow.Sandbox, "nodeCaches": spec.Sandbox} {
			if c, ok := sb["caches"]; ok {
				in[k] = c
			}
		}
	}
	var rendered struct {
		WorkflowCaches any            `json:"workflowCaches"`
		NodeCaches     any            `json:"nodeCaches"`
		Workspace      map[string]any `json:"workspace"`
		Params         map[string]any `json:"params"`
		Image          any            `json:"image"`
		Access         map[string]any `json:"access"`
	}
	if err := x.Durable.Step(ctx, x.Prefix+"/job", func(ctx context.Context) (any, error) {
		v, err := x.Eval.Render(ctx, x.Env, in)
		if err != nil {
			return nil, fmt.Errorf("render job: %w", err)
		}
		return v, nil
	}, &rendered); err != nil {
		return req, fmt.Errorf("node %s: %w", spec.ID, err)
	}
	ws, err := workspaceRef(rendered.Workspace)
	if err != nil {
		return req, fmt.Errorf("node %s: %w", spec.ID, err)
	}
	req.Workspace = ws
	if req.Image, err = resolveImage(x, named, rendered.Image); err != nil {
		return req, fmt.Errorf("node %s: %w", spec.ID, err)
	}
	if req.Caches, err = mergeCaches(rendered.WorkflowCaches, rendered.NodeCaches); err != nil {
		return req, fmt.Errorf("node %s: %w", spec.ID, err)
	}
	if rendered.Params == nil {
		rendered.Params = map[string]any{}
	}
	for k, v := range raw {
		rendered.Params[k] = v
	}
	if len(rendered.Access) > 0 {
		rendered.Params["access"] = rendered.Access
	}
	b, err := json.Marshal(rendered.Params)
	if err != nil {
		return req, fmt.Errorf("node %s: encode params: %w", spec.ID, err)
	}
	req.Params = b
	return req, nil
}

// mergeAccess merges the node's sandbox.access over the workflow's: one
// entry per proxy name, the node's settings replacing the workflow's.
func mergeAccess(workflow, node map[string]any) map[string]any {
	out := map[string]any{}
	for _, sb := range []map[string]any{workflow, node} {
		m, _ := sb["access"].(map[string]any)
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

// mergeCaches merges the rendered node sandbox.caches over the workflow's:
// one entry per cache name, the node's path replacing the workflow's. The
// result is validated; an error names the cache.
func mergeCaches(workflow, node any) (map[string]string, error) {
	out := map[string]string{}
	for _, c := range []any{workflow, node} {
		if c == nil {
			continue
		}
		m, ok := c.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("sandbox.caches must render to a mapping of cache names to paths, got %T", c)
		}
		for name, v := range m {
			p, ok := v.(string)
			if !ok {
				return nil, fmt.Errorf("sandbox.caches: cache %q path must be a string, got %T", name, v)
			}
			out[name] = p
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	if err := core.ValidateCaches(out); err != nil {
		return nil, err
	}
	return out, nil
}

// resolveImage returns the image name of a job: the rendered node or
// workflow sandbox.image, else the inherited one, else "default". A shared
// child (sandbox: parent) never takes the inherited image or the default: it
// sends "" (keep the sandbox's current image) unless one is named.
func resolveImage(x core.ExecContext, named bool, rendered any) (string, error) {
	if named {
		return imageName(rendered)
	}
	switch {
	case x.WorkflowRun.SandboxOwner() != x.WorkflowRun.WorkflowRunID:
		return "", nil
	case x.WorkflowRun.Image != "":
		return x.WorkflowRun.Image, nil
	}
	return core.DefaultImage, nil
}

// imageName checks a rendered sandbox.image.
func imageName(v any) (string, error) {
	s, _ := v.(string)
	if s == "" {
		return "", fmt.Errorf("sandbox.image rendered empty")
	}
	if !core.ValidImageName(s) {
		return "", fmt.Errorf("sandbox.image %q is not an image name", s)
	}
	return s, nil
}

// mergeWorkspace merges a node's workspace over the workflow's. A node
// naming repositories (repo or repos) replaces the workflow's set
// (repo, branch, from, repos); other keys (mode) are merged.
func mergeWorkspace(def, node map[string]any) map[string]any {
	out := map[string]any{}
	_, nodeRepo := node["repo"]
	_, nodeRepos := node["repos"]
	for k, v := range def {
		if (nodeRepo || nodeRepos) && (k == "repo" || k == "branch" || k == "from" || k == "repos") {
			continue
		}
		out[k] = v
	}
	for k, v := range node {
		out[k] = v
	}
	return out
}

// workspaceRef converts a rendered workspace: repo/branch/from is the
// first repository; every entry of repos is a repository name (read-only,
// at the manifest base) or a map {repo, branch, from, mode}; mode
// read-only and snapshot apply to every repository.
func workspaceRef(m map[string]any) (core.WorkspaceRef, error) {
	ws := core.WorkspaceRef{}
	mode, _ := m["mode"].(string)
	if _, set := m["mode"]; set && mode != "read-only" && mode != "snapshot" {
		return ws, fmt.Errorf("workspace.mode must be read-only or snapshot, got %v", m["mode"])
	}
	readOnly, snapshot := mode != "", mode == "snapshot"
	if repo, _ := m["repo"].(string); repo != "" {
		branch, _ := m["branch"].(string)
		from, _ := m["from"].(string)
		if branch == "" {
			return ws, fmt.Errorf("workspace.branch is required with workspace.repo")
		}
		ws.Repos = append(ws.Repos, core.RepoRef{Repo: repo, Branch: branch, From: from, ReadOnly: readOnly, Snapshot: snapshot})
	}
	if r, ok := m["repos"]; ok {
		list, ok := r.([]any)
		if !ok {
			return ws, fmt.Errorf("workspace.repos must render to a list, got %T", r)
		}
		for i, e := range list {
			ref, err := repoEntry(e, readOnly, snapshot)
			if err != nil {
				return ws, fmt.Errorf("workspace.repos[%d]: %w", i, err)
			}
			ws.Repos = append(ws.Repos, ref)
		}
	}
	if len(ws.Repos) == 0 {
		return ws, fmt.Errorf("no workspace: set workspace.repo or workspace.repos")
	}
	seen := map[string]bool{}
	for _, r := range ws.Repos {
		if seen[r.Repo] {
			return ws, fmt.Errorf("workspace: repository %s appears twice", r.Repo)
		}
		seen[r.Repo] = true
	}
	return ws, nil
}

func repoEntry(e any, readOnly, snapshot bool) (core.RepoRef, error) {
	switch v := e.(type) {
	case string:
		if v == "" {
			return core.RepoRef{}, fmt.Errorf("empty repository")
		}
		return core.RepoRef{Repo: v, ReadOnly: true, Snapshot: snapshot}, nil
	case map[string]any:
		ref := core.RepoRef{ReadOnly: readOnly, Snapshot: snapshot}
		for k, val := range v {
			s, ok := val.(string)
			if !ok {
				return ref, fmt.Errorf("%s must be a string, got %T", k, val)
			}
			switch k {
			case "repo":
				ref.Repo = s
			case "branch":
				ref.Branch = s
			case "from":
				ref.From = s
			case "mode":
				switch s {
				case "read-only":
					ref.ReadOnly = true
				case "snapshot":
					ref.ReadOnly, ref.Snapshot = true, true
				default:
					return ref, fmt.Errorf("mode must be read-only or snapshot, got %q", s)
				}
			default:
				return ref, fmt.Errorf("unknown key %q", k)
			}
		}
		switch {
		case ref.Repo == "":
			return ref, fmt.Errorf("repo is required")
		case ref.Branch == "" && !ref.ReadOnly:
			return ref, fmt.Errorf("%s: a writable repository needs a branch (or mode: read-only)", ref.Repo)
		case ref.Branch == "" && ref.From != "":
			return ref, fmt.Errorf("%s: from needs a branch", ref.Repo)
		}
		return ref, nil
	}
	return core.RepoRef{}, fmt.Errorf("expected a repository name or {repo, branch, from, mode}, got %T", e)
}

// jobOutcome maps a job result to a port: ok -> the result port or
// okPort, failed -> failedPort, error -> failed.
func jobOutcome(res core.JobResult, okPort, failedPort string) core.Outcome {
	out := map[string]any{}
	for k, v := range res.Output {
		out[k] = v
	}
	if res.Error != "" {
		out["error"] = res.Error
	}
	switch res.Status {
	case core.JobOK:
		port := res.Port
		if port == "" {
			port = okPort
		}
		return core.Outcome{Port: port, Output: out}
	case core.JobFailed:
		return core.Outcome{Port: failedPort, Output: out}
	default:
		if res.Error == "" {
			out["error"] = fmt.Sprintf("job ended with status %q", res.Status)
		}
		return core.Outcome{Port: PortFailed, Output: out}
	}
}

// poolOf returns the node's concurrency_pool, else the heavy pool.
func poolOf(spec core.NodeSpec) string {
	if p, _ := spec.Attrs["concurrency_pool"].(string); p != "" {
		return p
	}
	return core.PoolHeavy
}

// checkPool reports a concurrency_pool that is not a valid pool name.
func checkPool(spec core.NodeSpec) []core.Problem {
	if p, ok := spec.Attrs["concurrency_pool"].(string); ok && !core.ValidPoolName(p) {
		return []core.Problem{problem(spec, "concurrency_pool", "concurrency_pool %q is not a valid pool name", p)}
	}
	return nil
}

// runWorkerJob builds the request, runs the job and maps its result.
func runWorkerJob(ctx context.Context, x core.ExecContext, spec core.NodeSpec, kind, pool string, params map[string]any, okPort, failedPort string) (core.Outcome, error) {
	req, err := jobRequest(ctx, x, spec, kind, pool, params, nil)
	if err != nil {
		return core.Outcome{}, err
	}
	res, err := x.Jobs.Run(ctx, x.Durable, req)
	if err != nil {
		return core.Outcome{}, fmt.Errorf("node %s: %w", spec.ID, err)
	}
	return jobOutcome(res, okPort, failedPort), nil
}
