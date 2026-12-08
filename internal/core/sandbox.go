package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net"
	"net/http"
)

// SandboxDriver makes sandboxes: isolated places to run work (an agent
// and its tools, Docker included) that reach the outside only through
// the services the edge serves them. Drivers are interchangeable: a
// process on the host, a microVM, a system container.
type SandboxDriver interface {
	Create(ctx context.Context, spec SandboxSpec) (Sandbox, error)
	// Recover cleans up after an edge's previous process: it stops what
	// still runs, destroys the sandboxes that cannot be attached again and
	// returns the IDs of the ones it keeps (sleeping, see Attach). Call it
	// before creating any.
	Recover(ctx context.Context) ([]string, error)
	// Attach returns the sleeping sandbox of spec.ID that Recover kept, or
	// ErrSandboxGone when the driver has none (spec.Services as in Create).
	Attach(ctx context.Context, spec SandboxSpec) (Sandbox, error)
}

// Sleeper is a sandbox that can sleep: it uses no CPU or memory while it
// sleeps and keeps its files. Not every sandbox is one (the host driver's
// is not).
type Sleeper interface {
	// Sleep stops what runs in the sandbox, keeping its disk. A sandbox
	// that sleeps cannot Exec until Wake.
	Sleep(ctx context.Context) error
	// Wake starts a sleeping sandbox again and returns once it serves
	// commands.
	Wake(ctx context.Context) error
}

// SandboxSpec describes a sandbox to create.
type SandboxSpec struct {
	// ID names the sandbox (unique on the edge; letters, digits, -).
	ID string
	// Services are the names of the services (proxies and the tool server) reachable inside the
	// sandbox, each at its own address (see Sandbox.Listen).
	Services []string
	// Ports fixes the sandbox port of some services (by name, 1024-65535);
	// the others get automatic ports. The host driver ignores it.
	Ports map[string]int
}

// Sandbox is a created sandbox. Its methods may be called concurrently.
type Sandbox interface {
	// Listen returns the host side of a service of the spec: connections
	// made inside the sandbox to the returned address ("127.0.0.1:port"
	// as seen inside) arrive on the listener.
	Listen(service string) (net.Listener, string, error)
	// Exec runs a command inside the sandbox and returns its exit code
	// once the command has exited: it does not wait for Stdin to end (a
	// read of Stdin may still be pending; the caller closes its reader).
	// Cancelling ctx kills the command and what it started. An error means
	// the command could not be run or waited for.
	Exec(ctx context.Context, spec SandboxExec) (int, error)
	// Destroy stops the sandbox and removes everything it wrote.
	Destroy(ctx context.Context) error
}

// SandboxExec is a command to run in a sandbox. Nil streams are empty input
// or discarded output.
type SandboxExec struct {
	Args   []string
	Env    map[string]string
	Dir    string
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
}

// ToolServer is the name of the tool server, the edge's own server in every sandbox: an MCP server
// (streamable HTTP) with the tools of the job a grant is for
// (submit_result, send_to_workflow).
const ToolServer = "orc"

// ServiceSandboxes creates sandboxes with the egress services and the tool server:
// the egress services (tunnelled to the control plane) and the tool server
// (core.ToolServer). Commands reach them only with a grant's token.
type ServiceSandboxes interface {
	Create(ctx context.Context, spec SandboxSpec) (ServiceSandbox, error)
}

// ServiceSandbox is a sandbox whose services take the tokens it grants.
type ServiceSandbox interface {
	Sandbox
	// Grant issues a token for commands that work with access; the
	// services take it until Revoke. Pass the grant's Env to those
	// commands' Exec.
	Grant(access SandboxAccess) (SandboxGrant, error)
	Revoke(token string)
}

// WorkflowRunSandboxes keeps one sandbox per sandbox owner on an edge: the
// jobs of the workflow runs with that owner (WorkflowRun.SandboxOwner) share
// it until it is released.
type WorkflowRunSandboxes interface {
	// Sandbox returns the owner's sandbox, created on first use.
	Sandbox(ctx context.Context, sandboxRunID string) (ServiceSandbox, error)
	// Exec runs the edge's own commands (git, checks) in the owner's
	// sandbox with a grant of access, in the sandbox's default directory
	// unless ExecSpec.Dir says otherwise. Call done when the commands are
	// over: it revokes the grant.
	Exec(ctx context.Context, sandboxRunID string, access SandboxAccess) (exec Exec, done func(), err error)
	// Release destroys the owner's sandbox (nothing when it has none);
	// later calls for the owner fail with ErrReleased.
	Release(ctx context.Context, sandboxRunID string) error
	// BeginJob marks the use of the owner's sandbox by a job: the
	// returned context carries a lease that the first Sandbox or Exec call
	// with it takes (waking the sandbox, waiting for a slot when the edge
	// runs too many), and the sandbox stays awake until end is called.
	// A sandbox sleeps only some time after its last lease ended.
	BeginJob(ctx context.Context, sandboxRunID string) (jobCtx context.Context, end func())
}

// SandboxStateWaiting and SandboxStateWaking are the states a job's sandbox
// state hook gets: the job waits for a slot, or wakes a sleeping sandbox.
const (
	SandboxStateWaiting = "waiting"
	SandboxStateWaking  = "waking"
)

type sandboxStateKey struct{}

// WithSandboxState returns a context whose jobs report what they wait for
// (SandboxStateWaiting, SandboxStateWaking) to fn, with a reason when the
// wait has one (a declined wake: ErrNoDiskSpace).
func WithSandboxState(ctx context.Context, fn func(state, reason string)) context.Context {
	return context.WithValue(ctx, sandboxStateKey{}, fn)
}

// SandboxState reports state and its reason (may be empty) to the hook of
// ctx (WithSandboxState), if any.
func SandboxState(ctx context.Context, state, reason string) {
	if fn, ok := ctx.Value(sandboxStateKey{}).(func(string, string)); ok && fn != nil {
		fn(state, reason)
	}
}

// WorkflowRunSandboxID names the sandbox of a workflow run: workflow run IDs are
// long and carry characters drivers do not take.
func WorkflowRunSandboxID(workflowRunID string) string {
	sum := sha256.Sum256([]byte(workflowRunID))
	return "inst-" + hex.EncodeToString(sum[:8])
}

// SandboxAccess is what the commands of a grant may do through the
// sandbox's services. It travels with their egress requests to the CP,
// which enforces it.
type SandboxAccess struct {
	// Job is the job the commands work for: ToolServer serves its tools
	// (none without a job); it labels egress requests.
	Job string
	// Push are the branches the commands may push to through the git
	// service; none: git is read only.
	Push []PushRef
}

// PushRef is a branch of a repository (owner/name).
type PushRef struct {
	Repo   string
	Branch string
}

// SandboxGrant is a token and how commands use it.
type SandboxGrant struct {
	Token string
	// URLs is the base URL of each service as seen inside the sandbox.
	URLs map[string]string
	// Env holds the variables the env scripts of the proxies returned for this
	// grant, merged.
	Env map[string]string
}

// SandboxService is a service the edge itself serves in its sandboxes;
// each request comes with the access of the token it carried.
type SandboxService interface {
	ServeSandbox(w http.ResponseWriter, r *http.Request, access SandboxAccess)
}

type withoutCreateKey struct{}

// WithoutCreate returns a context for which WorkflowRunSandboxes.Sandbox and
// Exec never create a sandbox: when the owner has none they fail with
// ErrSandboxGone (cleanup must not bring a sandbox back to life).
func WithoutCreate(ctx context.Context) context.Context {
	return context.WithValue(ctx, withoutCreateKey{}, true)
}

// CreateForbidden reports whether ctx came from WithoutCreate.
func CreateForbidden(ctx context.Context) bool {
	v, _ := ctx.Value(withoutCreateKey{}).(bool)
	return v
}
