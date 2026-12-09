package nodes

import (
	"context"

	"orc/internal/core"
)

// End ends the workflow run with status success (default) or failed.
type End struct{}

// NewEnd returns the end node type.
func NewEnd() End { return End{} }

// Ports returns no ports.
func (End) Ports(core.NodeSpec) []string { return nil }

// Validate checks the status attribute.
func (End) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	probs := checkAttrs(spec, []attr{{name: "status", kind: kindString}})
	if s, ok := spec.Attrs["status"].(string); ok && s != string(core.WorkflowRunSuccess) && s != string(core.WorkflowRunFailed) {
		probs = append(probs, problem(spec, "status", "status must be success or failed, got %q", s))
	}
	return append(append(probs, noWorkspace(spec)...), noSandbox(spec)...)
}

// Execute requests the end of the workflow run.
func (End) Execute(_ context.Context, _ core.ExecContext, spec core.NodeSpec) (core.Outcome, error) {
	status := core.WorkflowRunSuccess
	if s, _ := spec.Attrs["status"].(string); s == string(core.WorkflowRunFailed) {
		status = core.WorkflowRunFailed
	}
	return core.Outcome{Output: map[string]any{"status": string(status)}, Final: &core.Final{Status: status}}, nil
}
