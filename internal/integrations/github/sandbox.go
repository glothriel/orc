package github

import (
	"fmt"
	"net/url"

	"orc/internal/plugin"
)

// gitProxy is the proxy through which the workspace's git reaches GitHub.
const gitProxy = "github"

// GitProxy names the plugin's proxy for the workspace's git.
func (githubPlugin) GitProxy() string { return gitProxy }

// SandboxProxies is the sandbox side of the github proxy: git remotes of
// github.com go through the gateway with the job's token.
func (githubPlugin) SandboxProxies(plugin.Decoder) ([]plugin.SandboxProxy, error) {
	return []plugin.SandboxProxy{{Name: gitProxy, Env: gitEnv}}, nil
}

func gitEnv(gateway, token string) (map[string]string, error) {
	u, err := url.Parse(gateway)
	if err != nil {
		return nil, fmt.Errorf("github: gateway url: %w", err)
	}
	u.User = url.UserPassword("x-access-token", token)
	base := u.String() + "/"
	return map[string]string{
		"GIT_CONFIG_COUNT":             "2",
		"GIT_CONFIG_KEY_0":             "url." + base + ".insteadOf",
		"GIT_CONFIG_VALUE_0":           "https://github.com/",
		"GIT_CONFIG_KEY_1":             "url." + base + ".insteadOf",
		"GIT_CONFIG_VALUE_1":           "git@github.com:",
		"CARGO_NET_GIT_FETCH_WITH_CLI": "true",
	}, nil
}

// CheckEgress rejects settings for a proxy the plugin does not provide.
func (githubPlugin) CheckEgress(_ plugin.Decoder, proxy string, _ map[string]any) error {
	if proxy != gitProxy {
		return fmt.Errorf("github: no proxy %q", proxy)
	}
	return nil
}
