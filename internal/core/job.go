package core

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// NodeRunID identifies a node run: "<workflow run>/<node>/<number>". It is the
// ID of the node run's job, of its event subscription and the marker of the
// comments it writes.
func NodeRunID(workflowRunID, node string, number int) string {
	return fmt.Sprintf("%s/%s/%d", workflowRunID, node, number)
}

// JobStatus is the closed set of job result statuses.
type JobStatus string

// Job statuses.
const (
	JobOK     JobStatus = "ok"
	JobFailed JobStatus = "failed"
	JobError  JobStatus = "error"
)

// WorkspaceRef describes the workspace a job runs in: one or more
// repositories, each writable on a branch or read-only.
type WorkspaceRef struct {
	Repos []RepoRef
}

// RepoRef is one repository of a workspace. With Branch it is the
// workflow run's worktree on that branch (started from From, else the
// manifest base, when the branch does not exist yet); ReadOnly then only
// means that nothing is committed. Without Branch it must be ReadOnly and
// is a detached checkout of the manifest base.
//
// Snapshot is a detached worktree at <workflow run>/snapshot/<repo>: of the
// local branch of the sandbox's bare clone (commits only, no uncommitted
// edits of another worktree), or of the manifest base without a branch.
// Snapshot implies ReadOnly: a RepoRef with Snapshot and not ReadOnly is
// invalid and the worker rejects it.
type RepoRef struct {
	Repo     string
	Branch   string
	From     string
	ReadOnly bool
	Snapshot bool
	// Manifest, when set, is the manifest source (YAML) used instead of
	// the repository's .orc/repo.yaml.
	Manifest string
}

// RepoNames returns the repositories of the workspace in order.
func (w WorkspaceRef) RepoNames() []string {
	out := make([]string, len(w.Repos))
	for i, r := range w.Repos {
		out[i] = r.Repo
	}
	return out
}

// JobRequest is what a node asks the job dispatcher to execute.
type JobRequest struct {
	// ID is "<workflow run>/<node>/<number>".
	ID            string
	WorkflowRunID string
	// SandboxRunID is the sandbox owner; empty means WorkflowRunID.
	SandboxRunID string
	Node         string
	Number       int
	Kind         string
	Workspace    WorkspaceRef
	Params       json.RawMessage
	// Image is the sandbox image name the job runs on; empty keeps the
	// sandbox's current image.
	Image string
	// ConcurrencyPool is the concurrency pool the job takes a slot of; empty
	// means PoolHeavy on the worker.
	ConcurrencyPool string
	// Skills are the sorted names of the skills the job's agent gets.
	Skills []string
	// Caches are the rendered, validated sandbox.caches of the job: cache
	// name -> path (see ValidateCaches).
	Caches map[string]string
}

// Job is a unit of work on a worker (CP record).
type Job struct {
	ID            string
	WorkflowRunID string
	// SandboxRunID is the sandbox owner; empty means WorkflowRunID.
	SandboxRunID string
	Kind         string
	Worker       string
	// Image is the sandbox image name the job runs on; empty keeps the
	// sandbox's current image.
	Image string
	// ConcurrencyPool is the concurrency pool the job takes a slot of.
	ConcurrencyPool string
	// SkillNames are the names selected on the control plane layers
	// (orc.yaml, workflow, node) of an agent job.
	SkillNames []string
	// Skills are the files of those SkillNames that the control plane pool
	// has; the worker resolves the rest.
	Skills []Skill
	// Caches are the caches of the job: cache name -> path.
	Caches map[string]string
	// Outcome is the final status of the workflow run, set on the release
	// job only; empty means unknown (the sandbox's caches are discarded).
	Outcome   WorkflowRunStatus
	Workspace WorkspaceRef
	Params    json.RawMessage
	Result    *JobResult
	CreatedAt time.Time
}

// JobResult is the outcome of a job.
type JobResult struct {
	Status JobStatus
	Port   string
	Output map[string]any
	Error  string
	Worker string
}

// JobEvent is one element of a job progress stream.
type JobEvent struct {
	JobID string
	Seq   int64
	Kind  string
	Data  json.RawMessage
	At    time.Time
}

// WorkerInfo describes a known worker.
type WorkerInfo struct {
	ID         string
	Version    string
	Repos      []string
	Agents     []string
	Connected  bool
	ActiveJobs int
	LastSeen   time.Time
	// Sandboxes are the IDs of the sandboxes the worker kept from an earlier
	// process (set in the registration only).
	Sandboxes []string
	// Proxies are the names of the proxies the worker uses (set in the
	// registration only).
	Proxies []string
	// Images are the image names the worker has (set in the registration
	// only); none: the worker ignores images.
	Images []string
	// ConcurrencyPools are the concurrency pool names the worker has (set in
	// the registration only).
	ConcurrencyPools []string
	// Tools are the proxies the tools of the worker may call, by tool name
	// (set in the registration only).
	Tools map[string][]string
}

// ResultContract is the decision contract of an agent job.
type ResultContract struct {
	Verdicts     []string
	ResultSchema json.RawMessage
	// Tools are the extra MCP tools of the granted tools, served next
	// to submit_result.
	Tools []MCPTool
}

// Tool is a named set of MCP tools the worker adds to the tool server of
// an agent job that the workflow granted it to.
type Tool interface {
	Name() string
	// MCPTools returns the MCP tools for the rendered parameters of the grant; an
	// error rejects the parameters.
	MCPTools(params json.RawMessage) ([]MCPTool, error)
	// Proxies returns the names of the proxies its MCP tools may call.
	Proxies() []string
}

// MCPTool is one MCP tool of a tool.
type MCPTool struct {
	Name        string
	Description string
	InputSchema json.RawMessage
	// Call runs the tool; the text (or the error) is what the agent reads.
	Call func(ctx context.Context, args json.RawMessage) (string, error)
}

// ReservedResultFields are the agent node output fields set by orc; a
// result schema must not declare them.
func ReservedResultFields() []string {
	return []string{"summary", "verdict", "session_id", "chat_session_id", "prompt", "worker", "error", "effects"}
}

// ReservedFieldsIn returns the top-level properties of a JSON schema that
// are in ReservedResultFields().
func ReservedFieldsIn(schema map[string]any) []string {
	props, _ := schema["properties"].(map[string]any)
	var bad []string
	for _, k := range ReservedResultFields() {
		if _, ok := props[k]; ok {
			bad = append(bad, k)
		}
	}
	return bad
}

// AgentResult is the last valid submit_result of an agent.
type AgentResult struct {
	Verdict string
	Summary string
	Fields  map[string]any
}

// MCPServer describes an MCP server (streamable HTTP) handed to an agent.
type MCPServer struct {
	Name    string
	URL     string
	Headers map[string]string
}

// AgentSpec describes an agent session to open.
type AgentSpec struct {
	Agent string
	// Sandbox is where the agent runs: its process, its tools and its
	// files. Cwd is a directory inside it.
	Sandbox Sandbox
	Cwd     string
	// Env is added to the agent's environment (under the config's own):
	// the sandbox grant's variables.
	Env map[string]string
	// SessionID loads an existing session; ForkFrom opens a new session
	// forked from that one (its history, nothing of it changes). At most
	// one of them is set.
	SessionID string
	ForkFrom  string
	MCP       []MCPServer
	// Model is the model to set through the session's config options;
	// empty keeps the agent's default.
	Model string
}

// RepoManifest is .orc/repo.yaml of a repository. The file is optional:
// a repository without it has the empty manifest. Base defaults to the
// repository's default branch, Description to its description where the
// hosting service is at hand (control plane).
type RepoManifest struct {
	Repo        string
	Description string
	Base        string
	Merge       string
	Rules       string
	Setup       []string
	Validate    []string
	Interfaces  []string
	// SkillPool maps a skill name to its directory, relative to .orc/.
	SkillPool map[string]string
	// Skills are the names of the skills the repository selects.
	Skills []string
}

// WorkspaceDir is an acquired workspace on a worker. Path is the working
// directory of the job: the worktree itself for a single repository, else
// a directory holding every repository as <org>__<repo>. Root always is
// such a directory, a path valid inside the sandbox.
type WorkspaceDir struct {
	Root  string
	Path  string
	Repos []RepoDir
}

// RepoDir is one acquired repository of a workspace.
type RepoDir struct {
	Repo     string
	Branch   string
	Path     string
	Manifest RepoManifest
	ReadOnly bool
}

// Target is the repository a single-repository job (check, git.push,
// git.sync-base) works on: the only writable one, else the only one.
func (w WorkspaceDir) Target() (RepoDir, error) {
	var writable []RepoDir
	for _, r := range w.Repos {
		if !r.ReadOnly {
			writable = append(writable, r)
		}
	}
	switch {
	case len(writable) == 1:
		return writable[0], nil
	case len(writable) == 0 && len(w.Repos) == 1:
		return w.Repos[0], nil
	}
	return RepoDir{}, fmt.Errorf("the job needs exactly one writable repository, the workspace has %d (%d writable); narrow the node's workspace",
		len(w.Repos), len(writable))
}

// ExecSpec describes an external process.
type ExecSpec struct {
	Command string
	Args    []string
	Dir     string
	Env     []string
	// Shell runs Command through "bash -lc".
	Shell   bool
	Timeout time.Duration
}

// ExecResult is the outcome of an external process.
type ExecResult struct {
	ExitCode int
	Stdout   string
	Stderr   string
}

// SandboxOwner returns the ID of the workflow run that owns the sandbox the
// job runs in: SandboxRunID, else WorkflowRunID.
func (j Job) SandboxOwner() string {
	if j.SandboxRunID != "" {
		return j.SandboxRunID
	}
	return j.WorkflowRunID
}

// SandboxOwner returns the ID of the workflow run that owns the sandbox the
// job will run in: SandboxRunID, else WorkflowRunID.
func (r JobRequest) SandboxOwner() string {
	if r.SandboxRunID != "" {
		return r.SandboxRunID
	}
	return r.WorkflowRunID
}
