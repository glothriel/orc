// Package nodes implements the DSL node types, one file per type. Each
// type is registered in the composition root with one line.
package nodes

// Common port names.
const (
	PortDone    = "done"
	PortFailed  = "failed"
	PortInvalid = "invalid"
	PortTimeout = "timeout"
	PortEvent   = "event"
)
