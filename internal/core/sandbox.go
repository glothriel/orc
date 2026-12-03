package core

import (
	"context"
	"io"
	"net"
)

// SandboxDriver makes sandboxes: isolated places to run work (an agent
// and its tools, Docker included) that reach the outside only through
// the services the edge serves them. Drivers are interchangeable: a
// process on the host, a microVM, a system container.
type SandboxDriver interface {
	Create(ctx context.Context, spec SandboxSpec) (Sandbox, error)
}

// SandboxSpec describes a sandbox to create.
type SandboxSpec struct {
	// ID names the sandbox (unique on the edge; letters, digits, -).
	ID string
	// Services are the names of the services reachable inside the
	// sandbox, each at its own address (see Sandbox.Listen).
	Services []string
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
