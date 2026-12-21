package core

import (
	"context"
	"net/http"
)

// Boundaries of the CP <-> worker protocol, the worker and the agent.

// WorkerMessage is a message from a worker to the CP.
type WorkerMessage struct {
	Register  *WorkerInfo
	Accepted  string
	Event     *JobEvent
	Result    *JobMessageResult
	Heartbeat *Heartbeat
	Feedback  *Feedback
}

// JobMessageResult is a job result reported by a worker.
type JobMessageResult struct {
	JobID  string
	Result JobResult
}

// Heartbeat reports worker liveness.
type Heartbeat struct {
	ActiveJobs int
}

// CPMessage is a message from the CP to a worker.
type CPMessage struct {
	Job           *Job
	Cancel        string
	FeedbackReply *FeedbackReply
	// DestroySandboxes are IDs of kept sandboxes whose workflow run is not
	// running: the worker destroys them.
	DestroySandboxes []string
}

// WorkerHandler receives worker connections on the CP side.
type WorkerHandler interface {
	// Connected is called after a worker registered; the handler may send
	// to the worker right away.
	Connected(ctx context.Context, info WorkerInfo) error
	Message(ctx context.Context, workerID string, msg WorkerMessage) error
	Disconnected(ctx context.Context, workerID string)
}

// WorkerServer accepts worker connections (CP side of the transport).
type WorkerServer interface {
	// Serve accepts workers until ctx is done.
	Serve(ctx context.Context, h WorkerHandler) error
	// SendTo returns ErrNotConnected when the worker is not connected.
	SendTo(ctx context.Context, workerID string, msg CPMessage) error
}

// CPClient is the worker side of the transport. Connect may be called again
// after an error to reconnect.
type CPClient interface { //nolint:interfacebloat // the whole worker side of one transport
	Connect(ctx context.Context, reg WorkerInfo) error
	// Recv returns ErrNotConnected once the connection is gone.
	Recv(ctx context.Context) (CPMessage, error)
	Send(ctx context.Context, msg WorkerMessage) error
	Close() error
	// PluginBundles asks the control plane for the worker files of script
	// plugins: have maps each plugin name the worker wants to the sha256 of
	// the bundle it holds ("" for none). It needs no connection and comes
	// before Connect.
	PluginBundles(ctx context.Context, have map[string]string) ([]PluginBundle, error)
}

// PluginBundle is the answer for one plugin name of PluginBundles: the
// worker file with its sha256, or Error (a name with no worker file).
type PluginBundle struct {
	Name   string
	Source string
	SHA256 string
	Error  string
}

// PluginBundleHandler is the control plane side of PluginBundles: it
// answers with the bundles that differ from the hashes in have, and an error
// for a name without a worker file. A name it does not know script plugins
// for is an error too.
type PluginBundleHandler interface {
	PluginBundles(ctx context.Context, have map[string]string) ([]PluginBundle, error)
}

// PluginBundleServer is the transport's control plane side for
// PluginBundles. Call before the transport serves.
type PluginBundleServer interface {
	HandlePluginBundles(h PluginBundleHandler)
}

// ProgressSink receives job progress events.
type ProgressSink interface {
	Emit(ctx context.Context, kind string, data any) error
}

// JobHandler executes one kind of job in a workspace.
type JobHandler interface {
	Handle(ctx context.Context, job Job, ws WorkspaceDir, sink ProgressSink) (JobResult, error)
}

// JobAccessSource is a JobHandler that knows the access of its jobs (the
// proxies with settings its grant holds); the worker passes it to
// Workspaces.Acquire so that the manifest's setup runs with it.
type JobAccessSource interface {
	Access(job Job) (map[string]map[string]any, error)
}

// Workspaces allocates worktrees on a worker.
type Workspaces interface {
	// Acquire prepares the workspace and locks it until release is called.
	// access is the job's access (nil for none): the manifest's setup of a
	// new worktree runs with it and the plugin setups.
	Acquire(ctx context.Context, sandboxRunID, workflowRunID string, ref WorkspaceRef, access map[string]map[string]any) (ws WorkspaceDir, release func(), err error)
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

// HookResult is what an EventHook answers: the events to publish and the
// status the webhook handler writes.
type HookResult struct {
	// Events are published only when Status is 0, and only those that
	// something takes.
	Events []Event
	// Status 0 publishes Events and answers 202; 204 answers with no body;
	// 400 or more answers with Message and publishes nothing.
	Status  int
	Message string
}

// EventHook serves /hooks/<name>[/<rest>] of a plugin whose webhook carries
// the event itself. It may set headers on w and read r (any method, its own
// body limit) but never writes the status or the body: the handler does.
type EventHook interface {
	ServeHook(w http.ResponseWriter, r *http.Request, rest string) HookResult
}

// Differ computes domain events from a pair of snapshots.
type Differ interface {
	Diff(prev *EntitySnapshot, cur EntitySnapshot) ([]Event, error)
}
