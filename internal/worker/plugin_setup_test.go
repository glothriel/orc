package worker

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

type setupExec struct {
	ran   []string
	codes map[string]int
	block bool
}

func (e *setupExec) Run(ctx context.Context, spec core.ExecSpec) (core.ExecResult, error) {
	e.ran = append(e.ran, spec.Command)
	if e.block {
		<-ctx.Done()
		return core.ExecResult{}, ctx.Err()
	}
	return core.ExecResult{ExitCode: e.codes[spec.Command], Stdout: "out:" + spec.Command}, nil
}

func setupOf(name string, proxy string, cmds ...string) PluginSetup {
	return PluginSetup{Plugin: name, Proxies: []string{proxy}, Run: func(g map[string]map[string]any) ([]string, error) {
		if _, ok := g[proxy]; !ok || len(g) != 1 {
			return nil, errors.New("wrong granted")
		}
		return cmds, nil
	}}
}

func TestRunPluginSetups(t *testing.T) {
	access := core.SandboxAccess{Egress: map[string]map[string]any{"a": nil, "b": {"use": true}, "other": {}}}
	t.Run("order, filtering and report", func(t *testing.T) {
		ex := &setupExec{}
		var reported []string
		ctx := core.WithPluginSetupReport(context.Background(), func(p, o string, c int) { reported = append(reported, p+":"+o) })
		err := runPluginSetups(ctx, ex, []PluginSetup{setupOf("zed", "b", "z1"), setupOf("skip", "none", "no"), setupOf("alpha", "a", "a1", "a2")}, 0, access)
		require.NoError(t, err)
		require.Equal(t, []string{"a1", "a2", "z1"}, ex.ran)
		require.Equal(t, []string{"alpha:out:a1out:a2", "zed:out:z1"}, reported)
	})
	t.Run("failure stops later plugins", func(t *testing.T) {
		ex := &setupExec{codes: map[string]int{"a1": 3}}
		err := runPluginSetups(context.Background(), ex, []PluginSetup{setupOf("alpha", "a", "a1", "a2"), setupOf("zed", "b", "z1")}, 0, access)
		require.ErrorContains(t, err, "alpha")
		require.ErrorContains(t, err, "code 3")
		require.ErrorContains(t, err, "out:a1")
		require.Equal(t, []string{"a1"}, ex.ran)
	})
	t.Run("hook error", func(t *testing.T) {
		err := runPluginSetups(context.Background(), &setupExec{}, []PluginSetup{{Plugin: "p", Proxies: []string{"a"}, Run: func(map[string]map[string]any) ([]string, error) { return nil, errors.New("boom") }}}, 0, access)
		require.ErrorContains(t, err, "plugin setup of p: boom")
	})
	t.Run("timeout", func(t *testing.T) {
		err := runPluginSetups(context.Background(), &setupExec{block: true}, []PluginSetup{setupOf("alpha", "a", "a1")}, 20*time.Millisecond, access)
		require.ErrorContains(t, err, "timed out")
	})
}

type grantSandbox struct {
	core.Sandbox
	revoked []string
	env     map[string]string
}

func (g *grantSandbox) Grant(core.SandboxAccess) (core.SandboxGrant, error) {
	return core.SandboxGrant{Token: "tok", Env: g.env}, nil
}
func (g *grantSandbox) Revoke(t string) { g.revoked = append(g.revoked, t) }
func (g *grantSandbox) Exec(_ context.Context, spec core.SandboxExec) (int, error) {
	if spec.Env["T"] != "tok" || spec.Args[0] != "bash" {
		return 0, errors.New("bad exec")
	}
	return 1, nil
}

type grantDriver struct{ sb *grantSandbox }

func (d grantDriver) Create(context.Context, core.SandboxSpec) (core.GatewaySandbox, error) {
	return d.sb, nil
}
func (d grantDriver) Attach(context.Context, core.SandboxSpec) (core.GatewaySandbox, error) {
	return nil, core.ErrSandboxGone
}

func TestGrantRevokesOnPluginSetupFailure(t *testing.T) {
	sb := &grantSandbox{env: map[string]string{"T": "tok"}}
	pool := NewWorkflowRunSandboxes(grantDriver{sb}, PoolConfig{PluginSetups: []PluginSetup{setupOf("p", "a", "login")}})
	access := core.SandboxAccess{Egress: map[string]map[string]any{"a": {}}}
	_, _, err := pool.Grant(context.Background(), "run", access)
	require.ErrorContains(t, err, "plugin setup of p")
	require.Equal(t, []string{"tok"}, sb.revoked)
	_, _, err = pool.Exec(context.Background(), "run", access)
	require.ErrorContains(t, err, "plugin setup of p")
	require.Len(t, sb.revoked, 2)
	_, done, err := pool.ExecWithoutPluginSetup(context.Background(), "run", access)
	require.NoError(t, err)
	done()
	done()
	require.Len(t, sb.revoked, 3)
}

// okSandbox runs every command successfully and records it.
type okSandbox struct {
	grantSandbox
	ran []string
}

func (o *okSandbox) Exec(_ context.Context, spec core.SandboxExec) (int, error) {
	o.ran = append(o.ran, spec.Args[len(spec.Args)-1])
	return 0, nil
}

type okDriver struct{ sb core.GatewaySandbox }

func (d okDriver) Create(context.Context, core.SandboxSpec) (core.GatewaySandbox, error) {
	return d.sb, nil
}
func (d okDriver) Attach(context.Context, core.SandboxSpec) (core.GatewaySandbox, error) {
	return nil, core.ErrSandboxGone
}

func TestGrantRunsStaticAndDynamicPluginSetups(t *testing.T) {
	sb := &okSandbox{grantSandbox: grantSandbox{env: map[string]string{"T": "tok"}}}
	dynamic := []PluginSetup{setupOf("script", "s", "dyn1")}
	pool := NewWorkflowRunSandboxes(okDriver{sb}, PoolConfig{
		PluginSetups:        []PluginSetup{setupOf("bundled", "b", "static1")},
		DynamicPluginSetups: func() []PluginSetup { return dynamic },
	})
	access := core.SandboxAccess{Egress: map[string]map[string]any{"b": {}, "s": {}}}
	_, _, err := pool.Grant(context.Background(), "run", access)
	require.NoError(t, err)
	require.Equal(t, []string{"static1", "dyn1"}, sb.ran, "plugins run in alphabetical order: bundled, script")

	// the list is read again at each grant
	dynamic = []PluginSetup{setupOf("script", "s", "dyn2")}
	sb.ran = nil
	_, _, err = pool.Grant(context.Background(), "run", access)
	require.NoError(t, err)
	require.Equal(t, []string{"static1", "dyn2"}, sb.ran)

	// the static list is not changed by the dynamic one
	dynamic = nil
	sb.ran = nil
	_, _, err = pool.Grant(context.Background(), "run", access)
	require.NoError(t, err)
	require.Equal(t, []string{"static1"}, sb.ran)
}
