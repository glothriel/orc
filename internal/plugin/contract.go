package plugin

import (
	"slices"
	"testing"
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
	name := p.Name()
	if err := NewRegistry().Add(p); err != nil {
		t.Fatalf("add plugin: %v", err)
	}
	t.Run("offline", func(t *testing.T) {
		c := p.Offline()
		if c.Source != nil || c.Differ != nil || len(c.ScriptFunctions) > 0 || len(c.Proxies) > 0 || c.GitHost != nil || c.SecretStore != nil {
			t.Errorf("plugin %q: Offline must contribute node types and UI only", name)
		}
		if _, err := Check(name, c); err != nil {
			t.Error(err)
		}
	})
	for i, c := range built {
		if p.Offline().NotBuilt != "" && c.SecretStore == nil {
			continue
		}
		if c.SecretStore != nil && !p.Offline().HasSecretStore {
			t.Errorf("plugin %q: Build contributes a secret store but Offline does not set HasSecretStore", name)
		}
		if !slices.Equal(sortedCopy(c.EventTypes), sortedCopy(p.Offline().EventTypes)) {
			t.Errorf("plugin %q: Offline and Build declare different event types", name)
		}
		built := make([]string, 0, len(c.Proxies))
		for n := range c.Proxies {
			built = append(built, n)
		}
		if !slices.Equal(sortedCopy(built), sortedCopy(p.Offline().ProxyNames)) {
			t.Errorf("plugin %q: Offline ProxyNames and the proxies of Build differ", name)
		}
		if c.Differ != nil && len(c.EventTypes) == 0 {
			t.Errorf("plugin %q: Build contributes a differ but declares no event types", name)
		}
		if _, err := Check(name, c); err != nil {
			t.Errorf("built contribution %d: %v", i, err)
		}
	}
}
