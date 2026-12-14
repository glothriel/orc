package github

import (
	"fmt"
	"net/url"

	"orc/internal/core"
	"orc/internal/plugin"
)

// gitProxy is the proxy through which the workspace's git reaches GitHub.
const gitProxy = "github"

// GitProxy names the plugin's proxy for the workspace's git.
func (githubPlugin) GitProxy() string { return gitProxy }

// SandboxProxies is the sandbox side of the github proxy: git remotes of
// github.com go through the gateway with the job's token.
func (githubPlugin) SandboxProxies(plugin.Decoder) ([]plugin.SandboxProxy, error) {
	return []plugin.SandboxProxy{{Name: gitProxy, Env: gitEnv}}, nil // github-actions has no sandbox side
}

func gitEnv(gateway, token string) (map[string]string, error) {
	u, err := url.Parse(gateway)
	if err != nil {
		return nil, fmt.Errorf("github: gateway url: %w", err)
	}
	u.User = url.UserPassword("x-access-token", token)
	base := u.String() + "/"
	return map[string]string{
		"GIT_CONFIG_COUNT":             "3",
		"GIT_CONFIG_KEY_0":             "url." + base + ".insteadOf",
		"GIT_CONFIG_VALUE_0":           "https://github.com/",
		"GIT_CONFIG_KEY_1":             "url." + base + ".insteadOf",
		"GIT_CONFIG_VALUE_1":           "git@github.com:",
		"GIT_CONFIG_KEY_2":             "url." + base + ".insteadOf",
		"GIT_CONFIG_VALUE_2":           "ssh://git@github.com/",
		"CARGO_NET_GIT_FETCH_WITH_CLI": "true",
	}, nil
}

// CheckEgress checks the settings of a proxy of the plugin: github takes
// read and push, github-actions takes repo (a literal repository must be
// inside plugins.github.repos; a template is checked when the job starts).
func (githubPlugin) CheckEgress(cfg plugin.Decoder, proxy string, settings map[string]any) error {
	switch proxy {
	case gitProxy:
		set, err := readSettings(settings)
		if err != nil {
			return err
		}
		repos := set.read
		for _, p := range set.push {
			repos = append(repos, p.Repo)
		}
		return checkInRepos(cfg, repos)
	case ActionsProxy:
		repo, ok := settings["repo"].(string)
		if len(settings) != 1 || !ok || !validRepo(repo) {
			return fmt.Errorf("github: %s takes exactly the setting repo (owner/name)", ActionsProxy)
		}
		return checkInRepos(cfg, []string{repo})
	}
	return fmt.Errorf("github: no proxy %q", proxy)
}

// checkInRepos rejects a repository outside plugins.github.repos; without
// the config nothing is known and nothing is rejected.
func checkInRepos(cfg plugin.Decoder, repos []string) error {
	if cfg == nil || len(repos) == 0 {
		return nil
	}
	var g PluginConfig
	if err := cfg.Decode(&g); err != nil {
		return err
	}
	for _, r := range repos {
		if !core.MatchAnyRepo(g.Repos, r) {
			return fmt.Errorf("github: repository %s is not in plugins.github.repos", r)
		}
	}
	return nil
}
