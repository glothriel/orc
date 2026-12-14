package nodes

import (
	"context"

	"orc/internal/core"
)

// End ends the workflow run with status success (default) or failed.
type End struct{}

// NewEnd returns the end node type.
func NewEnd() End { return End{} }

func endDef() core.NodeDef {
	return core.NodeDef{
		Type:    "end",
		Summary: "Ends the workflow run with a status.",
		Where:   whereControlPlane,
		Keys: []core.Key{
			{Name: "status", Kind: core.KindString, Default: "success", Meaning: "the workflow run's final status, `success` or `failed`"},
		},
		Outputs: []core.Field{
			{Name: "status", Type: "string", Meaning: "the final status of the workflow run"},
		},
		Prose: func() string { return endProse },
	}
}

// Definition returns the definition of the end node type: no ports.
func (End) Definition() core.NodeDef { return endDef() }

// Ports returns the declared ports: none.
func (End) Ports(core.NodeSpec) []string { return portNames(endDef()) }

// Validate checks the status attribute.
func (End) Validate(spec core.NodeSpec, _ core.ValidationContext) []core.Problem {
	probs := checkAttrs(spec, endDef().Keys)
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

// Hermetic reports that Execute of the end node type touches only the engine's own boundaries.
func (End) Hermetic() bool { return true }
