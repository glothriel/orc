package plugin

import (
	"testing"
)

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
		if c.Source != nil || c.Differ != nil || len(c.ScriptFunctions) > 0 || c.GitHost != nil || c.SecretStore != nil {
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
		if _, err := Check(name, c); err != nil {
			t.Errorf("built contribution %d: %v", i, err)
		}
	}
}
