package core

import (
	"errors"
	"time"
)

// Domain error sentinels. Wrap them with fmt.Errorf("...: %w", err).
var (
	// ErrSandboxGone means the driver has no sandbox of that ID (to attach).
	ErrSandboxGone = errors.New("sandbox gone")
	// ErrNoDiskSpace means an operation was declined because it would leave
	// less free disk than sandbox.min_free_disk.
	ErrNoDiskSpace = errors.New("not enough free disk space")
	// ErrBudgetExhausted means a node budget reached its maximum.
	ErrBudgetExhausted = errors.New("budget exhausted")
	// ErrNondeterminism means a replay diverged from the recorded journal.
	ErrNondeterminism = errors.New("nondeterminism detected during replay")
	// ErrAffinityLost means a session or worker required for continuation is gone.
	ErrAffinityLost = errors.New("affinity lost")
	// ErrNoResult means an agent finished without a valid submit_result.
	ErrNoResult = errors.New("no submit_result")
	// ErrInvalidTools means the tools of an agent job's capabilities cannot be served.
	ErrInvalidTools = errors.New("invalid tools")
	// ErrStepLimit means a workflow run exceeded the node transition fuse.
	ErrStepLimit = errors.New("step limit exceeded")
	// ErrNotFound means a requested entity does not exist.
	ErrNotFound = errors.New("not found")
	// ErrNotArchivable means the workflow run cannot be archived or unarchived:
	// it is still running or it is not a root.
	ErrNotArchivable = errors.New("not archivable")
	// ErrAlreadyExists means an entity with the same identity is already registered.
	ErrAlreadyExists = errors.New("already exists")
	// ErrWorkflowRunEnded means the workflow run already ended (terminate,
	// interrupt).
	ErrWorkflowRunEnded = errors.New("workflow run already ended")
	// ErrInterrupted means the workflow run was interrupted while a node was
	// about to wait (Recv): the wait is cut short.
	ErrInterrupted = errors.New("workflow run interrupted")
	// ErrNotImplemented marks functionality scheduled for a later milestone.
	ErrNotImplemented = errors.New("not implemented")
	// ErrInvalidWorkflow means a workflow failed static validation.
	ErrInvalidWorkflow = errors.New("invalid workflow")
	// ErrNotConnected means the peer (worker or control plane) is not connected.
	ErrNotConnected = errors.New("not connected")
	// ErrUnauthorized means a request failed authentication (webhook
	// signature or token, API credentials).
	ErrUnauthorized = errors.New("unauthorized")
	// ErrInvalidInput means a workflow run input does not match the workflow
	// input schema or a request is malformed.
	ErrInvalidInput = errors.New("invalid input")
	// ErrPortNotConnected means a node exited through a port with no target.
	ErrPortNotConnected = errors.New("port not connected")
	// ErrUndeclaredPort means a node exited through a port its type does
	// not declare for it.
	ErrUndeclaredPort = errors.New("undeclared port")
	// ErrReleased means a workflow run's sandbox was released (its
	// workflow run ended).
	ErrReleased = errors.New("the workflow run's sandbox was released")
)

// RateLimitError means an agent hit a usage or rate limit. A
// core.AgentSession whose agent is limited returns Prompt errors wrapping it
// (errors.As), whatever the agent or protocol.
type RateLimitError struct {
	// ResetsAt is when the limit resets; zero when unknown.
	ResetsAt time.Time
	// Type names the limit (for example "five_hour"); empty when unknown.
	Type string
	// Err is the underlying error.
	Err error
}

func (e *RateLimitError) Error() string {
	s := "agent limit reached"
	if e.Type != "" {
		s += " (" + e.Type + ")"
	}
	if !e.ResetsAt.IsZero() {
		s += ", resets at " + e.ResetsAt.UTC().Format(time.RFC3339)
	}
	if e.Err != nil {
		s += ": " + e.Err.Error()
	}
	return s
}

// Unwrap returns the cause.
func (e *RateLimitError) Unwrap() error { return e.Err }
