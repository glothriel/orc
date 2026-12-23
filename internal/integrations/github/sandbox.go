package github

import (
	"fmt"

	"orc/internal/core"
	"orc/internal/plugin"
)

// gitProxy is the proxy through which the workspace's git reaches GitHub.
const gitProxy = "github"

// GitProxy names the plugin's proxy for the workspace's git.
func (githubPlugin) GitProxy() string { return gitProxy }

// SandboxProxies is the sandbox side of the github proxy: it claims the
// hosts of GitHub, which the sandbox reaches through HTTPS_PROXY; ssh remotes
// are rewritten to https.
func (githubPlugin) SandboxProxies(plugin.Decoder) ([]plugin.SandboxProxy, error) {
	return []plugin.SandboxProxy{{
		Name:  gitProxy,
		Hosts: []string{gitHost, apiHost, rawHost},
		Env:   gitEnv,
	}}, nil // github/actions has no sandbox side
}

func gitEnv(string, string) (map[string]string, error) {
	return map[string]string{
		"GIT_CONFIG_COUNT":             "2",
		"GIT_CONFIG_KEY_0":             "url.https://github.com/.insteadOf",
		"GIT_CONFIG_VALUE_0":           "git@github.com:",
		"GIT_CONFIG_KEY_1":             "url.https://github.com/.insteadOf",
		"GIT_CONFIG_VALUE_1":           "ssh://git@github.com/",
		"CARGO_NET_GIT_FETCH_WITH_CLI": "true",
	}, nil
}

// CheckAccess checks the settings of a proxy of the plugin: github takes
// read (owner/name or owner/*), push and permissions, github/actions takes
// repo. A push repository and the repo of github/actions must be inside
// plugins.github.repos (a template is checked when the job starts); a fetch
// is not limited by it.
func (githubPlugin) CheckAccess(cfg plugin.Decoder, proxy string, settings map[string]any) error {
	switch proxy {
	case gitProxy:
		set, err := readSettings(settings)
		if err != nil {
			return err
		}
		var repos []string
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
