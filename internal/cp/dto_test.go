package cp

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

func TestStateViewInterruptedBy(t *testing.T) {
	v := stateView(core.WorkflowRunState{Interrupted: true,
		InterruptedBy: &core.InterruptCause{Type: "github.issue_closed", Subject: "o/r#1", DedupeKey: "k", Actor: "alice"}})
	b, err := json.Marshal(v)
	require.NoError(t, err)
	require.Contains(t, string(b), `"interrupted_by":{"type":"github.issue_closed","subject":"o/r#1","dedupe_key":"k","actor":"alice"}`)

	b, err = json.Marshal(stateView(core.WorkflowRunState{Interrupted: true}))
	require.NoError(t, err)
	require.NotContains(t, string(b), "interrupted_by")
}

func TestWorkflowViewDefaults(t *testing.T) {
	d := core.Workflow{Name: "w", Nodes: []core.NodeSpec{{ID: "a", Type: "shell", On: map[string]string{"fail": "x"}}}}
	require.Nil(t, workflowView(d).Defaults)
	b, err := json.Marshal(workflowView(d))
	require.NoError(t, err)
	require.NotContains(t, string(b), "defaults")

	d.Defaults.On = map[string]string{"fail": "x"}
	b, err = json.Marshal(workflowView(d))
	require.NoError(t, err)
	require.Contains(t, string(b), `"defaults":{"on":{"fail":"x"}}`)
}
