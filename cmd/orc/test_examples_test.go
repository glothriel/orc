package main

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestWorkflowTestExamples runs the shipped example tests, so the docs stay
// true.
func TestWorkflowTestExamples(t *testing.T) {
	var out, errOut bytes.Buffer
	code := run([]string{"orc", "test", "../../examples/workflow-tests"}, &out, &errOut)
	require.Equal(t, 0, code, out.String()+errOut.String())
	require.Contains(t, out.String(), "10 passed, 0 failed")
}
