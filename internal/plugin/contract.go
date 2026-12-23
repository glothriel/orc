package plugin

import (
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/secret"
)

func sortedCopy(s []string) []string {
	c := slices.Clone(s)
	slices.Sort(c)
	return c
}

// TestPlugin is the contract test every plugin runs: the name is allowed
// and everything the plugin contributes carries it (R2). The offline
// contribution is always checked; pass the contributions of Build (with a
// test config) as built to check those too, with the source and differ
// wrappers that fail at run time on a foreign source or subject.
func TestPlugin(t *testing.T, p Plugin, built ...Contribution) {
	t.Helper()
	TestPluginWith(t, p, nil, built...)
}

// TestPluginWith is TestPlugin for a plugin with a config node: cfg is the
// node Offline and SandboxProxies are called with (nil for none), and the
// one the built contributions come from.
func TestPluginWith(t *testing.T, p Plugin, cfg Decoder, built ...Contribution) {
	t.Helper()
	name := p.Name()
	if err := NewRegistry().Add(p); err != nil {
		t.Fatalf("add plugin: %v", err)
	}
	off := p.Offline(cfg)
	t.Run("offline", func(t *testing.T) {
		c := off
		if c.Source != nil || c.Differ != nil || len(c.ScriptFunctions) > 0 || len(c.Proxies) > 0 || c.GitHost != nil || c.SecretStore != nil || c.Hook != nil || len(c.ScriptClients) > 0 || len(c.Extensions) > 0 || c.HookSecret != "" {
			t.Errorf("plugin %q: Offline must contribute node types and UI only", name)
		}
		if _, err := Check(name, c); err != nil {
			t.Error(err)
		}
	})
	t.Run("definitions", func(t *testing.T) {
		for _, err := range definitionProblems(p, cfg, off, built) {
			t.Error(err)
		}
	})
	t.Run("sandbox", func(t *testing.T) {
		for _, err := range sandboxProblems(p, cfg) {
			t.Error(err)
		}
	})
	for i, c := range built {
		if off.NotBuilt != "" && c.SecretStore == nil {
			continue
		}
		if c.SecretStore != nil && !off.HasSecretStore {
			t.Errorf("plugin %q: Build contributes a secret store but Offline does not set HasSecretStore", name)
		}
		if c.HasScriptClients {
			t.Errorf("plugin %q: Build must not set HasScriptClients", name)
		}
		if off.HasScriptClients != (len(c.ScriptClients) > 0) {
			t.Errorf("plugin %q: Offline HasScriptClients is %v but Build contributes %d script clients", name, off.HasScriptClients, len(c.ScriptClients))
		}
		if !slices.Equal(sortedCopy(c.EventTypes), sortedCopy(off.EventTypes)) {
			t.Errorf("plugin %q: Offline and Build declare different event types", name)
		}
		built := make([]string, 0, len(c.Proxies))
		for n := range c.Proxies {
			built = append(built, n)
		}
		if !slices.Equal(sortedCopy(built), sortedCopy(off.ProxyNames)) {
			t.Errorf("plugin %q: Offline ProxyNames and the proxies of Build differ", name)
		}
		for pn, px := range c.Proxies {
			rp, ok := px.(cp.RetryProxy)
			if !ok {
				continue
			}
			req, _ := http.NewRequest(http.MethodPost, "http://upstream.invalid/"+name+"-no-such-path", nil)
			if rp.Repeatable(req) {
				t.Errorf("plugin %q: proxy %q: Repeatable accepts a request that does not match", name, pn)
			}
			if rp.RateLimited(&http.Response{StatusCode: http.StatusOK, Header: http.Header{}}) {
				t.Errorf("plugin %q: proxy %q: RateLimited accepts a 200 response", name, pn)
			}
		}
		if c.Differ != nil && len(c.EventTypes) == 0 {
			t.Errorf("plugin %q: Build contributes a differ but declares no event types", name)
		}
		if _, err := Check(name, c); err != nil {
			t.Errorf("built contribution %d: %v", i, err)
		}
	}
}

// sandboxProblems lists what is wrong with the sandbox proxies and access
// settings of p.
func sandboxProblems(p Plugin, cfg Decoder) []error {
	name := p.Name()
	var probs []error
	var proxies []SandboxProxy
	if sp, ok := p.(SandboxPlugin); ok {
		var err error
		if proxies, err = sp.SandboxProxies(cfg); err != nil {
			return []error{fmt.Errorf("plugin %q: SandboxProxies: %w", name, err)}
		}
	}
	seen := map[string]bool{}
	for _, sp := range proxies {
		if err := checkProxyName(name, sp.Name); err != nil {
			probs = append(probs, err)
		}
		if seen[sp.Name] {
			probs = append(probs, fmt.Errorf("plugin %q: sandbox proxy %q listed twice", name, sp.Name))
		}
		seen[sp.Name] = true
		for _, h := range sp.Hosts {
			if err := CheckHost(h); err != nil {
				probs = append(probs, fmt.Errorf("plugin %q: sandbox proxy %q: %w", name, sp.Name, err))
			}
		}
	}
	if gp, ok := p.(GitHostPlugin); ok {
		if g := gp.GitProxy(); !seen[g] {
			probs = append(probs, fmt.Errorf("plugin %q: the git proxy %q is not among its sandbox proxies", name, g))
		}
	}
	if ep, ok := p.(AccessPlugin); ok {
		if err := ep.CheckAccess(cfg, name+"-no-such-proxy", nil); err == nil {
			probs = append(probs, fmt.Errorf("plugin %q: CheckAccess accepts settings for a proxy it does not provide", name))
		}
	}
	return probs
}

type recordingDecoder struct {
	inner Decoder
	types []reflect.Type
}

func (r *recordingDecoder) Decode(v any) error {
	r.types = append(r.types, reflect.TypeOf(v))
	if r.inner == nil {
		return nil
	}
	return r.inner.Decode(v)
}

func structType(v any) reflect.Type {
	t := reflect.TypeOf(v)
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

// names compares the names of a definition kind with the others and checks
// the prefix.
func compareNames(plugin, what string, defined, actual []string, prefix func(string) bool, rule string) []error {
	var probs []error
	for _, n := range defined {
		if !prefix(n) {
			probs = append(probs, fmt.Errorf("plugin %q: defined %s %q must %s", plugin, what, n, rule))
		}
	}
	if actual != nil && !slices.Equal(sortedCopy(defined), sortedCopy(actual)) {
		probs = append(probs, fmt.Errorf("plugin %q: defined %ss %v differ from %v", plugin, what, sortedCopy(defined), sortedCopy(actual)))
	}
	return probs
}

// definitionProblems lists where the definitions of the offline contribution
// differ from what the plugin contributes. A plugin with empty definitions
// is not checked yet.
func definitionProblems(p Plugin, cfg Decoder, off Contribution, built []Contribution) []error {
	name := p.Name()
	defs := off.Definitions
	var probs []error
	_, hook := p.(PluginSetupPlugin)
	if hook && defs.PluginSetup == nil {
		probs = append(probs, fmt.Errorf("plugin %q: implements PluginSetupPlugin but defines no Definitions.PluginSetup prose", name))
	}
	if !hook && defs.PluginSetup != nil {
		probs = append(probs, fmt.Errorf("plugin %q: defines Definitions.PluginSetup prose but does not implement PluginSetupPlugin", name))
	}
	if defs.Empty() {
		return probs
	}
	dot := func(n string) bool { return strings.HasPrefix(n, name+".") }
	slashed := func(n string) bool { return slash(name, n) }
	var nodeTypes, events, proxies, funcs, caps, stores []string
	for _, d := range defs.Nodes {
		nodeTypes = append(nodeTypes, d.Type)
	}
	for _, d := range defs.Events {
		events = append(events, d.Type)
	}
	for _, d := range defs.Proxies {
		proxies = append(proxies, d.Name)
	}
	for _, d := range defs.Functions {
		funcs = append(funcs, d.Name)
	}
	for _, d := range defs.Tools {
		caps = append(caps, d.Name)
	}
	for _, d := range defs.Stores {
		stores = append(stores, d.Name)
	}
	offNodes := make([]string, 0, len(off.NodeTypes))
	for n := range off.NodeTypes {
		offNodes = append(offNodes, n)
	}
	probs = append(probs, compareNames(name, "node type", nodeTypes, offNodes, dot, "start with "+name+".")...)
	probs = append(probs, compareNames(name, "event type", events, nonNil(off.EventTypes), dot, "start with "+name+".")...)
	probs = append(probs, compareNames(name, "proxy", proxies, nonNil(off.ProxyNames), slashed, "equal "+name+" or start with "+name+"/")...)
	probs = append(probs, compareNames(name, "script function", funcs, nil, dot, "start with "+name+".")...)
	probs = append(probs, compareNames(name, "tool", caps, nil, dot, "start with "+name+".")...)
	storeNames := []string{}
	if off.HasSecretStore {
		storeNames = append(storeNames, name)
	}
	probs = append(probs, compareNames(name, "secret store", stores, storeNames, func(n string) bool { return n == name }, "equal "+name)...)
	if ep, ok := p.(WorkerPlugin); ok {
		workerCfg := cfg
		if workerCfg == nil {
			workerCfg = emptyConfig{}
		}
		if ec, err := ep.Tools(nil, workerCfg); err == nil {
			actual := make([]string, 0, len(ec.Tools))
			for _, c := range ec.Tools {
				actual = append(actual, c.Name())
			}
			if !slices.Equal(sortedCopy(caps), sortedCopy(actual)) {
				probs = append(probs, fmt.Errorf("plugin %q: defined tools %v differ from Tools %v", name, sortedCopy(caps), sortedCopy(actual)))
			}
		}
	} else if len(caps) > 0 {
		probs = append(probs, fmt.Errorf("plugin %q: defines tools but is no WorkerPlugin", name))
	}
	for _, c := range built {
		fn := make([]string, 0, len(c.ScriptFunctions))
		for n := range c.ScriptFunctions {
			fn = append(fn, n)
		}
		if !slices.Equal(sortedCopy(funcs), sortedCopy(fn)) {
			probs = append(probs, fmt.Errorf("plugin %q: defined script functions %v differ from those of Build %v", name, sortedCopy(funcs), sortedCopy(fn)))
		}
		nt := make([]string, 0, len(c.NodeTypes))
		for n := range c.NodeTypes {
			nt = append(nt, n)
		}
		if !slices.Equal(sortedCopy(nodeTypes), sortedCopy(nt)) {
			probs = append(probs, fmt.Errorf("plugin %q: defined node types %v differ from those of Build %v", name, sortedCopy(nodeTypes), sortedCopy(nt)))
		}
		if (c.SecretStore != nil) != (len(stores) > 0) {
			probs = append(probs, fmt.Errorf("plugin %q: defined secret stores differ from Build", name))
		}
	}
	probs = append(probs, configProblems(p, cfg, defs)...)
	return probs
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// configProblems checks that the struct of a ConfigDef is the one Check
// passes to Decode, and that its keys can be reflected.
func configProblems(p Plugin, cfg Decoder, defs core.Definitions) []error {
	name := p.Name()
	var probs []error
	rec := &recordingDecoder{inner: cfg}
	_ = p.Check(rec, secret.NewChecker(nil, nil))
	for _, d := range defs.Configs {
		if d.Struct == nil && d.Keys != nil {
			continue
		}
		if d.Struct == nil {
			probs = append(probs, fmt.Errorf("plugin %q: config %s %s has no struct", name, d.File, d.Path))
			continue
		}
		if _, err := core.KeysOf(d.Struct); err != nil {
			probs = append(probs, fmt.Errorf("plugin %q: config %s %s: %w", name, d.File, d.Path, err))
		}
		want := structType(d.Struct)
		found := false
		for _, t := range rec.types {
			for t != nil && t.Kind() == reflect.Pointer {
				t = t.Elem()
			}
			if t == want {
				found = true
			}
		}
		if !found {
			probs = append(probs, fmt.Errorf("plugin %q: Check does not decode into the config struct %s of %s %s", name, want, d.File, d.Path))
		}
	}
	return probs
}

// emptyConfig is the decoder of a plugin without a config node: it decodes
// nothing.
type emptyConfig struct{}

func (emptyConfig) Decode(any) error { return nil }
