package plugin

import (
	"strings"
	"testing"

	"orc/internal/core"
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

type setupPlugin struct{ defPlugin }

func (setupPlugin) PluginSetup(Decoder, map[string]map[string]any) (PluginSetup, error) {
	return PluginSetup{}, nil
}

func TestDefinitionProblemsPluginSetup(t *testing.T) {
	prose := func() string { return "Runs a login." }
	base := defPlugin{fakePlugin{name: "acme"}, &cfgA{}}

	hook := setupPlugin{base}
	if got := problemsOf(hook, Contribution{}); !strings.Contains(got, "defines no Definitions.PluginSetup") {
		t.Errorf("hook without prose not found: %q", got)
	}
	if got := problemsOf(hook, Contribution{Definitions: core.Definitions{PluginSetup: prose}}); got != "" {
		t.Errorf("unexpected problems: %q", got)
	}
	if got := problemsOf(base, Contribution{Definitions: core.Definitions{PluginSetup: prose}}); !strings.Contains(got, "does not implement PluginSetupPlugin") {
		t.Errorf("prose without hook not found: %q", got)
	}
}
