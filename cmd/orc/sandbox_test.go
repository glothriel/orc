package main

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/plugin"
	"orc/internal/sandbox/host"
	"orc/internal/worker"
)

func TestSandboxDriverConfig(t *testing.T) {
	d, err := sandboxDriver(context.Background(), workerConfig{Root: "/r"}, slog.Default())
	require.NoError(t, err)
	require.Equal(t, host.Driver{Root: "/r/sandboxes"}, d)
	_, err = sandboxDriver(context.Background(), workerConfig{Sandbox: sandboxConfig{Driver: "chroot"}}, slog.Default())
	require.ErrorContains(t, err, `sandbox.driver: "chroot" is not host or firecracker`)
}

func TestFirecrackerDefaults(t *testing.T) {
	r := firecrackerConfig{}.withDefaults("1.2.3")
	require.Equal(t, "ghcr.io/glothriel/orc/sandbox-rootfs:1.2.3", r.Rootfs)
	require.Equal(t, "ghcr.io/glothriel/orc/sandbox-boot:1.2.3", r.Boot)
	require.Equal(t, "ghcr.io/glothriel/orc/sandbox-runner:1.2.3", r.Runner)
	require.Contains(t, r.Cache, ".orc/artifacts")
	d := firecrackerConfig{Runner: "mine"}.withDefaults("dev")
	require.Equal(t, "local:sandbox-rootfs", d.Rootfs)
	require.Equal(t, "local:sandbox-boot", d.Boot)
	require.Equal(t, "mine", d.Runner)
}

func TestHostDriverWarnsOnImageKeys(t *testing.T) {
	var buf bytes.Buffer
	l := slog.New(slog.NewTextHandler(&buf, nil))
	cfg := workerConfig{Sandbox: sandboxConfig{Firecracker: firecrackerConfig{Rootfs: "x"}}}
	_, err := sandboxDriver(context.Background(), cfg, l)
	require.NoError(t, err)
	require.Contains(t, buf.String(), "ignored by the host driver")
	buf.Reset()
	_, err = sandboxDriver(context.Background(), workerConfig{Sandbox: sandboxConfig{SleepMode: "hibernate"}}, l)
	require.NoError(t, err)
	require.Contains(t, buf.String(), "sandbox.sleep_mode is ignored by the host driver")
	buf.Reset()
	_, err = sandboxDriver(context.Background(), workerConfig{Sandbox: sandboxConfig{MinFreeDisk: "5GiB"}}, l)
	require.NoError(t, err)
	require.Contains(t, buf.String(), "sandbox.min_free_disk is ignored by the host driver")
	buf.Reset()
	_, err = sandboxDriver(context.Background(), workerConfig{}, l)
	require.NoError(t, err)
	require.Empty(t, buf.String())
}

func TestSleepModeConfig(t *testing.T) {
	load := func(mode string) (workerConfig, error) {
		p := filepath.Join(t.TempDir(), "worker.yaml")
		y := "id: e\n"
		if mode != "" {
			y += "sandbox: { sleep_mode: " + mode + " }\n"
		}
		require.NoError(t, os.WriteFile(p, []byte(y), 0o600))
		return loadWorkerConfig(p)
	}
	c, err := load("")
	require.NoError(t, err)
	require.Empty(t, c.Sandbox.SleepMode, "empty is stop")
	for _, m := range []string{"stop", "hibernate"} {
		c, err = load(m)
		require.NoError(t, err)
		require.Equal(t, m, c.Sandbox.SleepMode)
	}
	_, err = load("freeze")
	require.ErrorContains(t, err, `sandbox.sleep_mode: "freeze" is not stop or hibernate`)
}

func TestPluginSetupTimeoutConfig(t *testing.T) {
	load := func(v string) (workerConfig, error) {
		p := filepath.Join(t.TempDir(), "worker.yaml")
		require.NoError(t, os.WriteFile(p, []byte("id: e\nsandbox: { plugin_setup_timeout: "+v+" }\n"), 0o600))
		return loadWorkerConfig(p)
	}
	c, err := load("30s")
	require.NoError(t, err)
	require.Equal(t, 30*time.Second, c.Sandbox.PluginSetupTimeout)
	_, err = load("-1s")
	require.ErrorContains(t, err, "sandbox.plugin_setup_timeout")
}

type fakeSetupPlugin struct{ plugin.Plugin }

func (fakeSetupPlugin) PluginSetup(_ plugin.Decoder, granted map[string]map[string]any) (plugin.PluginSetup, error) {
	return plugin.PluginSetup{Commands: []string{"login " + fmt.Sprint(granted["fake"]["org"])}}, nil
}

func TestWorkerPluginSetupConversion(t *testing.T) {
	ps := workerPluginSetup("fake", fakeSetupPlugin{}, nil, []string{"fake"})
	require.Equal(t, "fake", ps.Plugin)
	require.Equal(t, []string{"fake"}, ps.Proxies)
	cmds, err := ps.Run(map[string]map[string]any{"fake": {"org": "acme"}})
	require.NoError(t, err)
	require.Equal(t, []string{"login acme"}, cmds)
}

func TestMinFreeDiskConfig(t *testing.T) {
	n, err := parseMinFreeDisk("")
	require.NoError(t, err)
	require.Zero(t, n, "empty is the default")
	n, err = parseMinFreeDisk("5GiB")
	require.NoError(t, err)
	require.EqualValues(t, 5<<30, n)
	p := filepath.Join(t.TempDir(), "worker.yaml")
	require.NoError(t, os.WriteFile(p, []byte("id: e\nsandbox: { min_free_disk: lots }\n"), 0o600))
	_, err = loadWorkerConfig(p)
	require.ErrorContains(t, err, "sandbox.min_free_disk")
}

func writeWorkerYAML(t *testing.T, sandbox string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "worker.yaml")
	require.NoError(t, os.WriteFile(path, []byte("id: e\nsandbox:\n"+sandbox), 0o600))
	return path
}

func TestWorkerSandboxProxiesConfig(t *testing.T) {
	cfg, err := loadWorkerConfig(writeWorkerYAML(t, "  driver: firecracker\n  proxies:\n    - { name: a, env: 'return { A: url }' }\n    - { name: b }\n"))
	require.NoError(t, err)
	proxies, err := cfg.Sandbox.compileProxies()
	require.NoError(t, err)
	require.Equal(t, []string{"a", "b"}, proxyNames(proxies))

	for name, tc := range map[string]struct{ yaml, want string }{
		"duplicate":    {"  driver: firecracker\n  proxies:\n    - { name: a }\n    - { name: a }\n", "proxy a is listed twice"},
		"no name":      {"  driver: firecracker\n  proxies:\n    - { env: 'return {}' }\n", "sandbox.proxies[0]: name is required"},
		"tool server":  {"  driver: firecracker\n  proxies:\n    - { name: orc }\n", "tool server"},
		"bad script":   {"  driver: firecracker\n  proxies:\n    - { name: a, env: 'return {' }\n", "sandbox.proxies.a.env"},
		"old services": {"  services: [git]\n", "services"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := loadWorkerConfig(writeWorkerYAML(t, tc.yaml))
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestWorkerSandboxProxyPortConfig(t *testing.T) {
	fc := "  driver: firecracker\n  proxies:\n"
	cfg, err := loadWorkerConfig(writeWorkerYAML(t, fc+"    - { name: a, port: 12000 }\n    - { name: b }\n"))
	require.NoError(t, err)
	proxies, err := cfg.Sandbox.compileProxies()
	require.NoError(t, err)
	require.Equal(t, 12000, proxies[0].Port)
	require.Zero(t, proxies[1].Port)

	for name, tc := range map[string]struct{ yaml, want string }{
		"low":       {fc + "    - { name: a, port: 1000 }\n", "proxy a: port 1000 is not in 1024-65535"},
		"high":      {fc + "    - { name: a, port: 70000 }\n", "proxy a: port 70000"},
		"duplicate": {fc + "    - { name: a, port: 12000 }\n    - { name: b, port: 12000 }\n", "proxy b: port 12000 is also the port of a"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := loadWorkerConfig(writeWorkerYAML(t, tc.yaml))
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestWorkerSandboxProxyTokenConfig(t *testing.T) {
	fc := "  driver: firecracker\n  proxies:\n"
	cfg, err := loadWorkerConfig(writeWorkerYAML(t, fc+"    - { name: a, token: none }\n    - { name: b }\n"))
	require.NoError(t, err)
	proxies, err := cfg.Sandbox.compileProxies()
	require.NoError(t, err)
	require.True(t, proxies[0].NoToken)
	require.False(t, proxies[1].NoToken)

	for name, tc := range map[string]struct{ yaml, want string }{
		"unknown": {fc + "    - { name: a, token: any }\n", `proxy a: token "any" is not none`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := loadWorkerConfig(writeWorkerYAML(t, tc.yaml))
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestSandboxImagesConfig(t *testing.T) {
	for name, tc := range map[string]struct{ yaml, err string }{
		"default":  {"  firecracker:\n    images: { default: 'local:x' }\n", "sandbox.firecracker.images: default is the reserved"},
		"bad name": {"  firecracker:\n    images: { Big_One: 'local:x' }\n", `sandbox.firecracker.images: "Big_One" is not an image name`},
		"no ref":   {"  firecracker:\n    images: { big: '' }\n", "sandbox.firecracker.images.big"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := loadWorkerConfig(writeWorkerYAML(t, tc.yaml))
			require.ErrorContains(t, err, tc.err)
		})
	}
	cfg, err := loadWorkerConfig(writeWorkerYAML(t, "  driver: firecracker\n  firecracker:\n    images: { big: 'local:big', gpu: 'local:gpu' }\n"))
	require.NoError(t, err)
	require.Equal(t, []string{"default", "big", "gpu"}, cfg.Sandbox.imageNames())
	cfg.Sandbox.Driver = "host"
	require.Empty(t, cfg.Sandbox.imageNames())
}

func TestHostDriverWarnsOnImages(t *testing.T) {
	var buf bytes.Buffer
	l := slog.New(slog.NewTextHandler(&buf, nil))
	cfg := workerConfig{Sandbox: sandboxConfig{Firecracker: firecrackerConfig{Images: map[string]string{"big": "local:big"}}}}
	_, err := sandboxDriver(context.Background(), cfg, l)
	require.NoError(t, err)
	require.Contains(t, buf.String(), "sandbox.firecracker.images is ignored by the host driver")
}

func TestGrantedProxies(t *testing.T) {
	proxies := []worker.Proxy{{Name: "a"}, {Name: "b"}}
	all, err := grantedProxies(proxies, nil)
	require.NoError(t, err)
	require.Equal(t, []string{"a", "b"}, all)
	one, err := grantedProxies(proxies, []string{"b"})
	require.NoError(t, err)
	require.Equal(t, []string{"b"}, one)
	_, err = grantedProxies(proxies, []string{"c"})
	require.ErrorContains(t, err, "--access c")
}

func TestWorkerSandboxProxiesHostDriver(t *testing.T) {
	_, err := loadWorkerConfig(writeWorkerYAML(t, "  proxies:\n    - { name: mine, hosts: [mine.example.com] }\n"))
	require.ErrorContains(t, err, "proxy mine needs sandbox.driver firecracker")
}

func TestWorkerSandboxProxyHostsConfig(t *testing.T) {
	fc := "  driver: firecracker\n  proxies:\n"
	cfg, err := loadWorkerConfig(writeWorkerYAML(t, fc+"    - { name: a, hosts: [a.example.com, b.example.com] }\n"))
	require.NoError(t, err)
	proxies, err := cfg.Sandbox.compileProxies()
	require.NoError(t, err)
	require.Equal(t, []string{"a.example.com", "b.example.com"}, proxies[0].Hosts)
	for name, tc := range map[string]struct{ yaml, want string }{
		"wildcard": {fc + "    - { name: a, hosts: ['*.example.com'] }\n", "proxy a: host \"*.example.com\" has a wildcard"},
		"port":     {fc + "    - { name: a, hosts: ['x.example.com:443'] }\n", "proxy a: host"},
		"twice":    {fc + "    - { name: a, hosts: [x.example.com] }\n    - { name: b, hosts: [x.example.com] }\n", `claimed by proxy "a" and by proxy "b"`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := loadWorkerConfig(writeWorkerYAML(t, tc.yaml))
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestWorkerProxiesHostDriver(t *testing.T) {
	var buf bytes.Buffer
	proxies, gitProxy, err := workerProxies(workerConfig{}, slog.New(slog.NewTextHandler(&buf, nil)))
	require.NoError(t, err)
	require.Empty(t, proxies, "no plugin gateways")
	require.Equal(t, "github", gitProxy)
	require.Equal(t, 1, strings.Count(buf.String(), "not enforced by the host driver"))
}

func TestWorkerProxiesFirecracker(t *testing.T) {
	cfg, err := loadWorkerConfig(writeWorkerYAML(t, "  driver: firecracker\n  proxies:\n    - { name: mine, port: 12000 }\n"))
	require.NoError(t, err)
	proxies, _, err := workerProxies(cfg, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	require.Equal(t, []string{"anthropic", "github", "openai", "mine"}, proxyNames(proxies))
	var gh worker.Proxy
	for _, p := range proxies {
		if p.Name == "github" {
			gh = p
		}
	}
	require.NotNil(t, gh.Env)
}

func TestWorkerProxiesClash(t *testing.T) {
	_, err := loadWorkerConfig(writeWorkerYAML(t, "  driver: firecracker\n  proxies:\n    - { name: anthropic }\n"))
	require.ErrorContains(t, err, `proxy "anthropic" of plugin "anthropic" clashes with a hand-written proxy`)
}

func TestWorkerSandboxPluginsConfigured(t *testing.T) {
	pl, err := workerSandboxPlugins(map[string]any{"github": map[string]any{}})
	require.NoError(t, err)
	require.Empty(t, pl.configured, "config-free proxies are not listed")
	require.Equal(t, "github", pl.gitProxy)
}

func TestGrantAccessRepos(t *testing.T) {
	a := grantAccess([]string{"github", core.ToolServer}, []string{"acme/api"})
	require.Equal(t, []string{"acme/api"}, a.Repos)
	require.True(t, a.Tools)
	require.True(t, a.Grants("github"))
}

func TestBlockedCIDRsConfig(t *testing.T) {
	load := func(v string) (workerConfig, error) {
		p := filepath.Join(t.TempDir(), "worker.yaml")
		y := "id: e\n"
		if v != "" {
			y += "sandbox: { blocked_cidrs: " + v + " }\n"
		}
		require.NoError(t, os.WriteFile(p, []byte(y), 0o600))
		return loadWorkerConfig(p)
	}
	c, err := load("")
	require.NoError(t, err)
	list, prefixes, err := c.Sandbox.blockedCIDRs()
	require.NoError(t, err)
	require.Equal(t, defaultBlockedCIDRs(), list)
	require.Contains(t, list, "169.254.0.0/16")
	require.Contains(t, list, "fe80::/10")
	require.Len(t, prefixes, len(list))

	c, err = load("[]")
	require.NoError(t, err)
	list, prefixes, err = c.Sandbox.blockedCIDRs()
	require.NoError(t, err)
	require.Empty(t, list)
	require.Empty(t, prefixes)

	_, err = load("[10.0.0.0/8, nope]")
	require.ErrorContains(t, err, `sandbox.blocked_cidrs[1]: "nope"`)
}

func TestCheckProxyHostsNamesBothOwners(t *testing.T) {
	plugins := []plugin.SandboxProxy{{Name: "github", Hosts: []string{"github.com"}}}
	require.NoError(t, checkProxyHosts(plugins, []worker.Proxy{{Name: "corp", Hosts: []string{"git.corp.example"}}}))
	err := checkProxyHosts(plugins, []worker.Proxy{{Name: "corp", Hosts: []string{"github.com"}}})
	require.ErrorContains(t, err, `"github.com" is claimed by proxy "github" and by proxy "corp"`)
}
