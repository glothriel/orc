package plugin

import (
	"context"
	"strings"
	"testing"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/secret"
)

type cfgA struct {
	Key string `yaml:"key" doc:"A key."`
}
type cfgB struct {
	Other string `yaml:"other" doc:"Other."`
}

type defPlugin struct {
	fakePlugin
	decodeInto any
}

func (d defPlugin) Check(dec Decoder, _ *secret.Checker) error { return dec.Decode(d.decodeInto) }

func problemsOf(p Plugin, off Contribution) string {
	var b []string
	for _, e := range definitionProblems(p, nil, off, nil) {
		b = append(b, e.Error())
	}
	return strings.Join(b, "\n")
}

func TestDefinitionProblemsScriptPluginFunctions(t *testing.T) {
	fn := func(context.Context, []any) (any, error) { return nil, nil }
	p := defPlugin{fakePlugin{name: "acme"}, &cfgA{}}
	defs := core.Definitions{Functions: []core.FunctionDef{{Name: "acme.token", ForScriptPlugins: true}, {Name: "acme.other"}}}
	built := func(offered ...string) []Contribution {
		return []Contribution{{ScriptFunctions: map[string]cp.ScriptFunc{"acme.token": fn, "acme.other": fn}, ScriptPluginFunctions: offered}}
	}
	var got []string
	for _, e := range definitionProblems(p, nil, Contribution{Definitions: defs}, built("acme.token")) {
		got = append(got, e.Error())
	}
	if s := strings.Join(got, "\n"); strings.Contains(s, "for script plugins") {
		t.Errorf("matching sets reported: %s", s)
	}
	got = nil
	for _, e := range definitionProblems(p, nil, Contribution{Definitions: defs}, built()) {
		got = append(got, e.Error())
	}
	if s := strings.Join(got, "\n"); !strings.Contains(s, "for script plugins") {
		t.Errorf("difference not found: %s", s)
	}
}

func TestDefinitionProblems(t *testing.T) {
	good := Contribution{
		EventTypes: []string{"acme.changed"},
		Definitions: core.Definitions{
			Events:  []core.EventDef{{Type: "acme.changed"}},
			Configs: []core.ConfigDef{{File: "orc.yaml", Path: "plugins.acme", Struct: cfgA{}}},
		},
	}
	p := defPlugin{fakePlugin{name: "acme"}, &cfgA{}}
	if got := problemsOf(p, good); got != "" {
		t.Fatalf("unexpected problems: %s", got)
	}

	if got := problemsOf(defPlugin{fakePlugin{name: "acme"}, &cfgB{}}, good); !strings.Contains(got, "does not decode into the config struct") {
		t.Errorf("config mismatch not found: %q", got)
	}

	bad := good
	bad.Definitions = core.Definitions{Events: []core.EventDef{{Type: "other.changed"}}}
	got := problemsOf(p, bad)
	if !strings.Contains(got, `must start with acme.`) || !strings.Contains(got, "differ from") {
		t.Errorf("event mismatch not found: %q", got)
	}

	bad.Definitions = core.Definitions{Events: []core.EventDef{{Type: "acme.changed"}}, Proxies: []core.ProxyDef{{Name: "x"}}}
	if got := problemsOf(p, bad); !strings.Contains(got, `proxy "x"`) {
		t.Errorf("proxy mismatch not found: %q", got)
	}

	if got := problemsOf(p, Contribution{EventTypes: []string{"acme.a"}}); got != "" {
		t.Errorf("empty definitions must not be checked: %q", got)
	}
}
