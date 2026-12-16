package core

import (
	"context"
	"slices"
	"sync"
	"time"
)

//go:generate go tool mockgen -source=boundaries.go -destination=mocks/boundaries.go -package=mocks
//go:generate go tool mockgen -source=stores.go -destination=mocks/stores.go -package=mocks
//go:generate go tool mockgen -source=worker.go -destination=mocks/worker.go -package=mocks
//go:generate go tool mockgen -source=egress.go -destination=mocks/egress.go -package=mocks
//go:generate go tool mockgen -source=sandbox.go -destination=mocks/sandbox.go -package=mocks

// NodeType is one node type of the DSL: its ports, the validation of its
// attributes and its execution. One type = one implementation.
type NodeType interface {
	// Ports lists the ports the node exposes, excluding "exhausted", which
	// the engine adds for nodes with a budget.
	Ports(spec NodeSpec) []string
	// Validate checks type-specific attributes.
	Validate(spec NodeSpec, vc ValidationContext) []Problem
	// Execute runs one node run of the node.
	Execute(ctx context.Context, x ExecContext, spec NodeSpec) (Outcome, error)
}

// Hermetic is optionally implemented by node types whose Execute touches
// only the engine's own boundaries (stores, clock, events, child workflow
// runs). The workflow test runner executes a Hermetic node type for real and
// guards every other type: without a fake, a node of it fails the test.
type Hermetic interface {
	// Hermetic reports whether Execute has no effect outside the engine.
	Hermetic() bool
}

// Link points to an external system: a pull request, an issue.
type Link struct {
	Label  string `json:"label"`
	URL    string `json:"url"`
	System string `json:"system"`
	// Kind says what the link points to: one of the LinkKind constants.
	Kind string `json:"kind"`
}

// Kinds of Link.
const (
	LinkKindIssue       = "issue"
	LinkKindPullRequest = "pull_request"
	LinkKindComment     = "comment"
	LinkKindThread      = "thread"
)

// OutputLinker is optionally implemented by node types whose output holds
// a link.
type OutputLinker interface {
	// OutputLink names the output key holding the URL, its label and system.
	OutputLink(spec NodeSpec) (key string, link Link, ok bool)
}

// Effect is a side effect of a node run: a commit or a branch pushed or
// deleted.
type Effect struct {
	// Kind is one of the EffectKind constants.
	Kind  string `json:"kind"`
	Label string `json:"label"`
}

// Kinds of Effect.
const (
	EffectKindCommit = "commit"
	EffectKindBranch = "branch"
	EffectKindIssue  = "issue"
)

// EffectLog collects the effects the tools of one job report.
type EffectLog struct {
	mu      sync.Mutex
	effects []Effect
}

// Record adds an effect.
func (l *EffectLog) Record(e Effect) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.effects = append(l.effects, e)
}

// Effects returns a copy of the recorded effects, in order.
func (l *EffectLog) Effects() []Effect {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.effects)
}

type effectLogKey struct{}

// WithEffectLog returns a context whose RecordEffect adds to log.
func WithEffectLog(ctx context.Context, log *EffectLog) context.Context {
	return context.WithValue(ctx, effectLogKey{}, log)
}

// RecordEffect adds an effect to the job of a tool call; without a log in
// the context it does nothing.
func RecordEffect(ctx context.Context, e Effect) {
	if log, ok := ctx.Value(effectLogKey{}).(*EffectLog); ok {
		log.Record(e)
	}
}

// OutputEffector is optionally implemented by node types whose output
// describes side effects.
type OutputEffector interface {
	// OutputEffects returns the effects the output of a node run holds.
	OutputEffects(output map[string]any) []Effect
}

// SubjectLinker is implemented by the integration owning a kind of
// subjects.
type SubjectLinker interface {
	// SubjectLink returns the link of a subject; ok is false for subjects
	// the integration does not own.
	SubjectLink(subject string) (Link, bool)
}

// EventDescription says in words what an event filter waits for: What (a
// review), the Target it is about (glothriel/orc#334) and a Link to it.
type EventDescription struct {
	What   string
	Target string
	Link   *Link
}

// EventDescriber is implemented by the integration owning event types.
type EventDescriber interface {
	// DescribeEvent describes a filter; ok is false for event types the
	// integration does not own.
	DescribeEvent(f EventFilter) (EventDescription, bool)
}

// WorkflowCatalog answers questions about the other workflows of the
// workflows dir.
type WorkflowCatalog interface {
	// WorkflowExists reports whether a workflow with this name exists.
	WorkflowExists(name string) bool
	// WorkflowNamesImage reports whether the workflow with this name sets
	// sandbox.image in itself or in any of its nodes.
	WorkflowNamesImage(name string) bool
}

// ValidationContext gives node types access to the workflow being
// validated and its surroundings.
type ValidationContext interface {
	// File returns a file of the workflows dir (path relative to it).
	File(path string) (string, bool)
	WorkflowCatalog
	// Node returns another node of the same workflow.
	Node(id string) (NodeSpec, bool)
	// Script compiles a script attribute and checks its node references.
	Script(spec NodeSpec, attr, code string) []Problem
}

// StepFunc is the body of a durable step. Its result is JSON-encoded in
// the journal.
type StepFunc func(ctx context.Context) (any, error)

// WorkflowFunc is the single durable workflow function (engine.RunWorkflowRun).
type WorkflowFunc func(ctx context.Context, d Durable, in RunInput) error

// Durable is the set of durable operations available inside a workflow.
// Implementations detect step name divergence on replay and return
// ErrNondeterminism.
type Durable interface {
	// Step runs fn once and records its result; on replay it returns the
	// recorded result. The result is JSON-decoded into out (may be nil).
	Step(ctx context.Context, name string, fn StepFunc, out any) error
	// Recv waits for a message on topic. ok is false on timeout; a zero
	// timeout waits forever, a negative one does not wait (ok is false
	// when no message is pending).
	Recv(ctx context.Context, topic string, timeout time.Duration, out any) (ok bool, err error)
	// Send delivers msg to another workflow run on topic.
	Send(ctx context.Context, workflowRunID, topic string, msg any) error
	// StartChild starts a child workflow run; it is idempotent by WorkflowRunID.
	StartChild(ctx context.Context, in RunInput) error
}

// WorkflowControl operates workflow runs' workflows from the outside.
type WorkflowControl interface {
	// Start starts a workflow run; idempotent by WorkflowRunID.
	Start(ctx context.Context, in RunInput) error
	// Send delivers a message to a workflow run.
	Send(ctx context.Context, workflowRunID, topic string, msg any) error
	// Cancel stops a workflow run's workflow for good: an execution in
	// progress is interrupted (Cancel returns once it stopped) and the
	// workflow never runs again, not even after a restart. Cancelling a
	// cancelled workflow does nothing. ErrNotFound for an unknown
	// workflow run, ErrWorkflowRunEnded when its workflow already returned.
	Cancel(ctx context.Context, workflowRunID string) error
}

// WorkflowHost runs workflows: their operations and the host's lifecycle.
type WorkflowHost interface {
	WorkflowControl
	// Launch resumes interrupted workflow runs after a restart.
	Launch(ctx context.Context) error
	// Close stops the host.
	Close(ctx context.Context) error
}

// Evaluator renders {{...}} templates and runs scripts in a sandbox.
type Evaluator interface {
	// Render renders templates in a string, list or map, recursively.
	Render(ctx context.Context, env EvalEnv, tmpl any) (any, error)
	// Script runs the body of a JS function and returns its result.
	Script(ctx context.Context, env EvalEnv, code string) (any, error)
}

// ExprAnalyzer compiles expressions statically (validation).
type ExprAnalyzer interface {
	// CheckTemplate compiles every {{...}} expression in src.
	CheckTemplate(src string) (ExprInfo, error)
	// CheckScript compiles a script body.
	CheckScript(src string) (ExprInfo, error)
	// CheckLibrary compiles a lib/*.js source.
	CheckLibrary(src string) error
}

// JobDispatcher executes a job on a worker from the workflow's perspective:
// durable dispatch and waiting for the result.
type JobDispatcher interface {
	Run(ctx context.Context, d Durable, req JobRequest) (JobResult, error)
	// Cancel finishes an unfinished job from the outside (its workflow run is
	// terminated or interrupted) with an error result, delivered to the
	// workflow run like any result (a Run waiting for it returns): it is not
	// sent to a worker again, a later result is ignored and its worker is
	// asked to stop it. Unknown and finished jobs are left alone.
	Cancel(ctx context.Context, jobID string) error
}

// SkillCatalog is the control plane's skill pool (orc.yaml and plugins) and
// its own selection.
type SkillCatalog interface {
	// Select returns the sorted union of the control plane's selection and
	// requested, and the skills of those names the pool has.
	Select(requested []string) (names []string, skills []Skill)
}

// EventWaiter subscribes to domain events, receives one and unsubscribes,
// including events that arrived before the subscription.
type EventWaiter interface {
	Wait(ctx context.Context, d Durable, req WaitRequest) (WaitResult, error)
	// Cancel removes a subscription of a workflow run from the outside (the
	// workflow run is terminated or interrupted), so no event is delivered to
	// it any more, and a Wait blocked on it returns Interrupted.
	Cancel(ctx context.Context, workflowRunID, subscriptionID string) error
}

// EventPublisher adds an event raised inside orc to the inbox and routes it;
// an event with a known dedupe key is not published twice.
type EventPublisher interface {
	Publish(ctx context.Context, ev Event) error
}

// Clock is the only source of time.
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

// IDGen is the only source of random identifiers.
type IDGen interface {
	NewID() string
}

// Exec is the only way to run external processes.
type Exec interface {
	Run(ctx context.Context, spec ExecSpec) (ExecResult, error)
}

// CentralManifests holds repository manifests kept in the central config
// (for repositories that do not carry .orc/repo.yaml).
type CentralManifests interface {
	// Read returns the manifest text of repo (org/name); found is false
	// when there is none. A repo that is not org/name is an error.
	Read(ctx context.Context, repo string) (src []byte, found bool, err error)
}
