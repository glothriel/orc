package main

import (
	"fmt"
	"strings"

	"orc/internal/dsl"
	"orc/internal/plugin"
)

// egressChecks returns the checks of sandbox.egress and of capabilities
// against the control plane's configuration: an egress name must be the
// proxy of a configured plugin or a hand-written proxy, a plugin that
// checks settings must accept them, and a capability must belong to a
// configured plugin. With worker, a hand-written proxy named in egress must
// also have an entry in the worker's sandbox.proxies.
func egressChecks(cfg cpConfig, worker *workerConfig) dsl.Checks {
	reg := newPluginRegistry(cfg.script)
	provided := pluginProxyNames(cfg.script, cfg.Plugins)
	onWorker := map[string]bool{}
	if worker != nil {
		for _, p := range worker.Sandbox.Proxies {
			onWorker[p.Name] = true
		}
	}
	return dsl.Checks{
		Egress: func(name string, settings map[string]any) error {
			if owner, ok := provided[name]; ok {
				p, _ := reg.Get(owner)
				if ep, ok := p.(plugin.EgressPlugin); ok {
					return ep.CheckEgress(nodeDecoder(owner, cfg.Plugins[owner]), name, settings)
				}
				return nil
			}
			if _, ok := cfg.Proxies[name]; !ok {
				return fmt.Errorf("unknown proxy (proxies: %s)", listOrNone(append(sortedKeys(provided), sortedKeys(cfg.Proxies)...)))
			}
			if worker != nil && !onWorker[name] {
				return fmt.Errorf("proxy is not in sandbox.proxies of worker %s", worker.ID)
			}
			return nil
		},
		Capability: func(name string) error {
			owner, _, _ := strings.Cut(name, ".")
			if _, bundled := reg.Get(owner); !bundled {
				return fmt.Errorf("unknown capability")
			}
			if _, on := cfg.Plugins[owner]; !on {
				return fmt.Errorf("plugin %q is not configured (add plugins.%s to orc.yaml)", owner, owner)
			}
			return nil
		},
	}
}
