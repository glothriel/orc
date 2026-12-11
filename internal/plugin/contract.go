package plugin

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"orc/internal/cp"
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
		if c.Source != nil || c.Differ != nil || len(c.ScriptFunctions) > 0 || len(c.Proxies) > 0 || c.GitHost != nil || c.SecretStore != nil {
			t.Errorf("plugin %q: Offline must contribute node types and UI only", name)
		}
		if _, err := Check(name, c); err != nil {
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

// sandboxProblems lists what is wrong with the sandbox proxies and egress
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
	}
	if gp, ok := p.(GitHostPlugin); ok {
		if g := gp.GitProxy(); !seen[g] {
			probs = append(probs, fmt.Errorf("plugin %q: the git proxy %q is not among its sandbox proxies", name, g))
		}
	}
	if ep, ok := p.(EgressPlugin); ok {
		if err := ep.CheckEgress(cfg, name+"-no-such-proxy", nil); err == nil {
			probs = append(probs, fmt.Errorf("plugin %q: CheckEgress accepts settings for a proxy it does not provide", name))
		}
	}
	return probs
}
