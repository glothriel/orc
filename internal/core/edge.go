package core

import (
	"context"
)

// Boundaries of the CP <-> edge protocol, the edge and the agent.

// EdgeMessage is a message from an edge to the CP.
type EdgeMessage struct {
	Register  *EdgeInfo
	Accepted  string
	Event     *JobEvent
	Result    *JobMessageResult
	Heartbeat *Heartbeat
	Feedback  *Feedback
}

// JobMessageResult is a job result reported by an edge.
type JobMessageResult struct {
	JobID  string
	Result JobResult
}

// Heartbeat reports edge liveness.
type Heartbeat struct {
	ActiveJobs int
}

// CPMessage is a message from the CP to an edge.
type CPMessage struct {
	Job           *Job
	Cancel        string
	FeedbackReply *FeedbackReply
	// DestroySandboxes are IDs of kept sandboxes whose workflow run is not
	// running: the edge destroys them.
	DestroySandboxes []string
}

// EdgeHandler receives edge connections on the CP side.
type EdgeHandler interface {
	// Connected is called after an edge registered; the handler may send
	// to the edge right away.
	Connected(ctx context.Context, info EdgeInfo) error
	Message(ctx context.Context, edgeID string, msg EdgeMessage) error
	Disconnected(ctx context.Context, edgeID string)
}

// EdgeServer accepts edge connections (CP side of the transport).
type EdgeServer interface {
	// Serve accepts edges until ctx is done.
	Serve(ctx context.Context, h EdgeHandler) error
	// SendTo returns ErrNotConnected when the edge is not connected.
	SendTo(ctx context.Context, edgeID string, msg CPMessage) error
}

// CPClient is the edge side of the transport. Connect may be called again
// after an error to reconnect.
type CPClient interface {
	Connect(ctx context.Context, reg EdgeInfo) error
	// Recv returns ErrNotConnected once the connection is gone.
	Recv(ctx context.Context) (CPMessage, error)
	Send(ctx context.Context, msg EdgeMessage) error
	Close() error
}

// ProgressSink receives job progress events.
type ProgressSink interface {
	Emit(ctx context.Context, kind string, data any) error
}

// JobHandler executes one kind of job in a workspace.
type JobHandler interface {
	Handle(ctx context.Context, job Job, ws WorkspaceDir, sink ProgressSink) (JobResult, error)
}

// Workspaces allocates worktrees on an edge.
type Workspaces interface {
	// Acquire prepares the workspace and locks it until release is called.
	Acquire(ctx context.Context, sandboxRunID, workflowRunID string, ref WorkspaceRef) (ws WorkspaceDir, release func(), err error)
	// Release cleans up after a workflow run: for one that is not the
	// sandbox owner it removes its files in the owner's sandbox (which it
	// never creates; a sandbox that is gone is fine) and forgets its locks;
	// for the owner it forgets all state of the sandbox, the files go with
	// the sandbox.
	Release(ctx context.Context, sandboxRunID, workflowRunID string) error
}

// AgentSession is an open agent session.
type AgentSession interface {
	ID() string
	// Prompt sends one prompt turn. When the agent is limited (usage or rate
	// limit) the error wraps a *RateLimitError.
	Prompt(ctx context.Context, text string, sink ProgressSink) error
	// Snapshot forks the session as it is now (no prompt) and returns the
	// fork's ID: a frozen copy later chats fork from. "" without error when
	// the agent cannot fork sessions.
	Snapshot(ctx context.Context) (string, error)
	Close() error
}

// Agents opens agent sessions (new or resumed).
type Agents interface {
	Open(ctx context.Context, spec AgentSpec) (AgentSession, error)
}

// ResultCollector collects submit_result calls of agent jobs.
type ResultCollector interface {
	// Expect registers the contract of a job: until Forget, the job's
	// submit_result is served on ToolServer to commands granted the job.
	Expect(ctx context.Context, jobID string, c ResultContract) error
	Take(jobID string) (AgentResult, bool)
	Forget(jobID string)
}

// Source is an external event source (GitHub, Jira).
type Source interface {
	Changed(ctx context.Context, since PollCursor) ([]EntityRef, PollCursor, error)
	// Webhook verifies a webhook delivery and returns the referenced entities.
	Webhook(ctx context.Context, headers map[string][]string, body []byte) ([]EntityRef, error)
	Fetch(ctx context.Context, ref EntityRef) (EntitySnapshot, error)
	// Subscribed returns the entities that the stored subscriptions of waiting
	// workflow runs name, for the poller to refetch on every pass without
	// search; a source that has none returns nil.
	Subscribed(subs []Subscription) []EntityRef
}

// Differ computes domain events from a pair of snapshots.
type Differ interface {
	Diff(prev *EntitySnapshot, cur EntitySnapshot) ([]Event, error)
}
