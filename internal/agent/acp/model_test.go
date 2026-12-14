//go:build integration

package acp

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

type modelState struct {
	Models []struct{ Session, Value string } `json:"models"`
}

func readModels(t *testing.T, scenario string) []struct{ Session, Value string } {
	t.Helper()
	b, err := os.ReadFile(scenario + ".state.json")
	require.NoError(t, err)
	var st modelState
	require.NoError(t, json.Unmarshal(b, &st))
	return st.Models
}

func TestOpenSetsModel(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	bin := filepath.Join(dir, "fakeagent")
	out, err := exec.Command("go", "build", "-o", bin, "orc/cmd/fakeagent").CombinedOutput()
	require.NoError(t, err, string(out))

	run := func(t *testing.T, scenarioJSON string, spec core.AgentSpec) (core.AgentSession, string, error) {
		t.Helper()
		scenario := filepath.Join(t.TempDir(), "scenario.json")
		require.NoError(t, os.WriteFile(scenario, []byte(scenarioJSON), 0o600))
		spec.Agent, spec.Sandbox, spec.Cwd = "fake", newSandbox(t), t.TempDir()
		a := NewAgent(map[string]AgentConfig{"fake": {Command: bin, Args: []string{"--scenario", scenario}}}, nil)
		s, err := a.Open(ctx, spec)
		return s, scenario, err
	}
	const ungrouped = `{"load_session":true,"model_options":[{"value":"a"},{"value":"b"}],"rules":[]}`
	const grouped = `{"load_session":true,"model_options":[{"value":"a","group":"g"},{"value":"b","group":"h"}],"rules":[]}`

	t.Run("no model sends nothing", func(t *testing.T) {
		s, sc, err := run(t, ungrouped, core.AgentSpec{})
		require.NoError(t, err)
		t.Cleanup(func() { _ = s.Close() })
		require.Empty(t, readModels(t, sc))
	})
	t.Run("new", func(t *testing.T) {
		s, sc, err := run(t, ungrouped, core.AgentSpec{Model: "b"})
		require.NoError(t, err)
		t.Cleanup(func() { _ = s.Close() })
		require.Equal(t, "b", readModels(t, sc)[0].Value)
		require.Equal(t, s.ID(), readModels(t, sc)[0].Session)
	})
	t.Run("grouped", func(t *testing.T) {
		s, sc, err := run(t, grouped, core.AgentSpec{Model: "b"})
		require.NoError(t, err)
		t.Cleanup(func() { _ = s.Close() })
		require.Equal(t, "b", readModels(t, sc)[0].Value)
	})
	t.Run("load and fork", func(t *testing.T) {
		s, sc, err := run(t, ungrouped, core.AgentSpec{})
		require.NoError(t, err)
		id := s.ID()
		require.NoError(t, s.Close())
		a := NewAgent(map[string]AgentConfig{"fake": {Command: bin, Args: []string{"--scenario", sc}}}, nil)
		for _, spec := range []core.AgentSpec{{SessionID: id, Model: "a"}, {ForkFrom: id, Model: "b"}} {
			spec.Agent, spec.Sandbox, spec.Cwd = "fake", newSandbox(t), t.TempDir()
			s, err := a.Open(ctx, spec)
			require.NoError(t, err)
			require.NoError(t, s.Close())
			ms := readModels(t, sc)
			require.Equal(t, spec.Model, ms[len(ms)-1].Value)
			require.Equal(t, s.ID(), ms[len(ms)-1].Session)
		}
	})
	t.Run("invalid value", func(t *testing.T) {
		_, sc, err := run(t, grouped, core.AgentSpec{Model: "zzz"})
		require.ErrorContains(t, err, `agent "fake"`)
		require.ErrorContains(t, err, `"zzz"`)
		require.ErrorContains(t, err, "a, b")
		require.NotErrorIs(t, err, core.ErrAffinityLost)
		require.Empty(t, readModels(t, sc))
	})
	t.Run("no model option", func(t *testing.T) {
		_, _, err := run(t, `{"rules":[]}`, core.AgentSpec{Model: "a"})
		require.ErrorContains(t, err, `agent "fake"`)
		require.ErrorContains(t, err, `"a"`)
		require.ErrorContains(t, err, "no config option")
	})
}
