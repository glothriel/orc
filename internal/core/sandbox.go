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
// the gateways the worker serves them. Drivers are interchangeable: a
// process on the host, a microVM, a system container.
type SandboxDriver interface {
	Create(ctx context.Context, spec SandboxSpec) (Sandbox, error)
	// Recover cleans up after a worker's previous process: it stops what
	// still runs, destroys the sandboxes that cannot be attached again and
	// returns the IDs of the ones it keeps (sleeping, see Attach). Call it
	// before creating any.
	Recover(ctx context.Context) ([]string, error)
	// Attach returns the sleeping sandbox of spec.ID that Recover kept, or
	// ErrSandboxGone when the driver has none (spec.Gateways as in Create).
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

// ImageSwitcher is a sandbox that boots on a named image and can change it.
// Not every sandbox is one (the host driver's is not).
type ImageSwitcher interface {
	// Image returns the name of the sandbox's current image.
	Image() string
	// SwitchImage stops the sandbox without a snapshot, drops a snapshot and
	// records the image; the sandbox sleeps until Wake, which boots it cold
	// on the new image. Files in the home and Docker data survive.
	SwitchImage(ctx context.Context, image string) error
}

// CacheMount is one cache of a sandbox: the cache name and the path the job
// named for it ("" when only the name is known).
type CacheMount struct {
	Name string
	Path string
}

// CacheSwitcher is a sandbox that has caches and can add some. Not every
// sandbox is one (the host driver's is not).
type CacheSwitcher interface {
	// Caches returns the caches attached to the sandbox, sorted by name.
	Caches() []CacheMount
	// SwitchCaches stops the sandbox without a snapshot and attaches the
	// caches it lacks; the sandbox sleeps until Wake, which boots it cold.
	// Files stay. A name attached with another absolute path, or more than
	// MaxCaches names in all, is an error.
	SwitchCaches(ctx context.Context, caches []CacheMount) error
}

// CacheReleaser is a sandbox that returns its cache disks at release.
type CacheReleaser interface {
	// ReleaseCaches ends the sandbox's leases: with succeeded it cleans up
	// and returns the disks, otherwise (or on any failing step) it discards
	// them. The sandbox is stopped.
	ReleaseCaches(ctx context.Context, succeeded bool) error
}

// SandboxSpec describes a sandbox to create.
type SandboxSpec struct {
	// ID names the sandbox (unique on the worker; letters, digits, -).
	ID string
	// Image names the image the sandbox boots on ("" is "default"); drivers
	// without images ignore it. Attach uses the image the sandbox recorded.
	Image string
	// Gateways are the names of the gateways (proxies and the tool server) reachable inside the
	// sandbox, each at its own address (see Sandbox.Listen).
	Gateways []string
	// Ports fixes the sandbox port of some gateways (by name, 1024-65535);
	// the others get automatic ports. The host driver ignores it.
	Ports map[string]int
	// DaemonToken is the token of the daemon of the sandbox (dockerd), made
	// by the worker with the sandbox; a driver that stores it returns it on
	// Attach (see DaemonTokener). Empty: none.
	DaemonToken string
	// Caches are the caches the sandbox starts with; drivers without caches
	// ignore them.
	Caches []CacheMount
}

// DaemonTokener is a sandbox that keeps the daemon token it was created
// with, so that Attach after a worker restart returns the same one.
type DaemonTokener interface {
	DaemonToken() string
}

// Sandbox is a created sandbox. Its methods may be called concurrently.
type Sandbox interface {
	// Listen returns the host side of a gateway of the spec: connections
	// made inside the sandbox to the returned address ("127.0.0.1:port"
	// as seen inside) arrive on the listener.
	Listen(gateway string) (net.Listener, string, error)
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

// ToolServer is the name of the tool server, the worker's own server in every sandbox: an MCP server
// (streamable HTTP) with the tools of the job a grant is for
// (submit_result, send_to_workflow).
const ToolServer = "orc"

// Entrance is the name of the gateway that serves the HTTP CONNECT entrance
// of a sandbox; no proxy may take it.
const Entrance = "entrance"

// EntrancePort is the fixed port of the entrance inside a sandbox.
const EntrancePort = 3128

// GatewaySandboxes creates sandboxes with the access gateways and the tool server:
// the access gateways (tunnelled to the control plane) and the tool server
// (core.ToolServer). Commands reach them only with a grant's token.
type GatewaySandboxes interface {
	Create(ctx context.Context, spec SandboxSpec) (GatewaySandbox, error)
}

// GatewaySandbox is a sandbox whose gateways take the tokens it grants.
type GatewaySandbox interface {
	Sandbox
	// Grant issues a token for commands that work with access; the
	// gateways take it until Revoke. Pass the grant's Env to those
	// commands' Exec.
	Grant(access JobGrant) (SandboxGrant, error)
	Revoke(token string)
}

// WorkflowRunSandboxes keeps one sandbox per sandbox owner on a worker: the
// jobs of the workflow runs with that owner (WorkflowRun.SandboxOwner) share
// it until it is released.
type WorkflowRunSandboxes interface { //nolint:interfacebloat // the whole worker side of a workflow run's sandbox: sandbox, grants, execs, lease and release
	// Sandbox returns the owner's sandbox, created on first use.
	Sandbox(ctx context.Context, sandboxRunID string) (GatewaySandbox, error)
	// Exec runs the worker's own commands (git, checks) in the owner's
	// sandbox with a grant of access (after the plugins' plugin setups), in the sandbox's default directory
	// unless ExecSpec.Dir says otherwise. Call done when the commands are
	// over: it revokes the grant.
	Exec(ctx context.Context, sandboxRunID string, access JobGrant) (exec Exec, done func(), err error)
	// ExecWithoutPluginSetup is Exec without the plugins' plugin setups.
	ExecWithoutPluginSetup(ctx context.Context, sandboxRunID string, access JobGrant) (exec Exec, done func(), err error)
	// Grant returns the owner's sandbox and a grant of access, after the
	// plugins' plugin setups ran with the grant's environment (in
	// alphabetical order of the plugins). When one fails Grant revokes the
	// grant and returns the error. Revoke the grant when the job ends.
	Grant(ctx context.Context, sandboxRunID string, access JobGrant) (GatewaySandbox, SandboxGrant, error)
	// Release ends the owner's sandbox (nothing when it has none); later
	// calls for the owner fail with ErrReleased. The cache disks of a sandbox
	// return to the pool only when succeeded (the workflow run ended in
	// success) and the cleanup passes; else they are discarded. A sleeping
	// sandbox with caches waits for a slot first, at most 5 minutes, and
	// discards its disks on timeout or when ctx ends.
	Release(ctx context.Context, sandboxRunID string, succeeded bool) error
	// BeginJob marks the use of the owner's sandbox by a job: the
	// returned context carries a lease that the first Sandbox or Exec call
	// with it takes (waking the sandbox, waiting for a slot when the worker
	// runs too many), and the sandbox stays awake until end is called.
	// A sandbox sleeps only some time after its last lease ended.
	// image is the image the job needs: a job whose image differs from the
	// sandbox's waits until no lease is held, switches the sandbox and runs;
	// "" keeps the current image, and so does a ctx marked SharedSandbox,
	// which fails instead when the image differs.
	// caches are the caches the job names (name -> path): the owner's job
	// that names one the sandbox lacks waits like an image switch and adds
	// it; a shared job fails instead.
	BeginJob(ctx context.Context, sandboxRunID, image string, caches map[string]string) (jobCtx context.Context, end func())
}

type sharedImageKey struct{}

// WithSharedSandboxImage marks the jobs begun with ctx as sharing the sandbox
// of a parent workflow run: they never switch its image.
func WithSharedSandboxImage(ctx context.Context) context.Context {
	return context.WithValue(ctx, sharedImageKey{}, true)
}

// SharedSandboxImage reports whether ctx was marked by WithSharedSandboxImage.
func SharedSandboxImage(ctx context.Context) bool {
	v, _ := ctx.Value(sharedImageKey{}).(bool)
	return v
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

// JobGrant is what the commands of a grant may do through the
// sandbox's gateways. A gateway enforces Grants; the rest travels with
// the access requests to the CP.
type JobGrant struct {
	// Job is the job the commands work for: ToolServer serves its tools
	// (none without a job); it labels access requests.
	Job string
	// Tool is the tool a tool call comes from (empty: a sandbox request).
	// Access then holds the proxy with the tool's parameters.
	Tool string
	// Push are the branches and tags the commands may push to through the git
	// gateway; none: git is read only.
	Push []PushRef
	// Access are the proxies the grant may use, each with the settings of
	// its sandbox.access entry (nil: none). The other proxies answer 403.
	Access map[string]map[string]any
	// Tools grants the tool server.
	Tools bool
	// Repos are the repositories (owner/name) of the workspace.
	Repos []string
}

// Grants reports whether the grant includes the gateway: a proxy in Access,
// or the tool server with Tools.
func (a JobGrant) Grants(gateway string) bool {
	if gateway == ToolServer {
		return a.Tools
	}
	_, ok := a.Access[gateway]
	return ok
}

// PushRef is a branch or a tag of a repository (owner/name): exactly one of
// Branch and Tag is set.
type PushRef struct {
	Repo   string
	Branch string
	Tag    string
}

// Valid reports whether the entry names a repository and exactly one of a
// branch and a tag. An invalid entry matches no push.
func (r PushRef) Valid() bool {
	return r.Repo != "" && (r.Branch == "") != (r.Tag == "")
}

// SandboxGrant is a token and how commands use it.
type SandboxGrant struct {
	Token string
	// ToolServerURL is the base URL of the tool server as seen inside the
	// sandbox; empty when the grant does not include it.
	ToolServerURL string
	// Env holds the variables the env scripts of the proxies returned for this
	// grant, merged, and, when the grant includes a proxy with hosts and the
	// sandbox has the entrance, the variables of HTTPSProxy and CABundle.
	Env map[string]string
	// HTTPSProxy is the address of the entrance with the grant's token as
	// proxy password (the value of HTTPS_PROXY); empty without the entrance.
	HTTPSProxy string
	// CABundle is the path in the sandbox of the CA bundle (public CAs plus
	// the sandbox CA); empty without the entrance.
	CABundle string
}

// LocalGateway is a gateway the worker itself serves in its sandboxes;
// each request comes with the access of the token it carried.
type LocalGateway interface {
	ServeSandbox(w http.ResponseWriter, r *http.Request, access JobGrant)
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
