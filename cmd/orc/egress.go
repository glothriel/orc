package main

import (
	"context"
	"fmt"
	"net/url"
	"sort"

	"orc/internal/cp"
)

// egressConfig is one outside service of orc.yaml's egress section.
type egressConfig struct {
	// Kind is http (an API with one credential header, the default) or
	// git (git over smart HTTP with the github section's token) or
	// github-actions (job lists and job logs of GitHub workflow runs).
	Kind string `yaml:"kind"`
	URL  string `yaml:"url"`
	// http: the credential header, a prefix before the value ("Bearer ")
	// and the environment variable holding the value.
	Header   string `yaml:"header"`
	Prefix   string `yaml:"prefix"`
	ValueEnv string `yaml:"value_env"`
	// Headers are added to every request (http).
	Headers map[string]string `yaml:"headers"`
	// Repos are the repositories git may reach (default: github.repos).
	Repos []string `yaml:"repos"`
	// PushBranches are the only branches a push may update (git): names
	// or prefix/*; none: git is read only. Keep default branches out.
	PushBranches []string `yaml:"push_branches"`
}

// defaultGitURL is the git host of kind git without url;
// defaultActionsURL the API of kind github-actions.
const (
	defaultGitURL     = "https://github.com"
	defaultActionsURL = "https://api.github.com"
)

// egressUpstreams builds the upstreams of the egress section; nil when
// the section is empty.
func egressUpstreams(cfg cpConfig, ints *integrations) (map[string]cp.Upstream, error) {
	if len(cfg.Egress) == 0 {
		return nil, nil //nolint:nilnil // no egress configured
	}
	names := make([]string, 0, len(cfg.Egress))
	for n := range cfg.Egress {
		names = append(names, n)
	}
	sort.Strings(names)
	ups := map[string]cp.Upstream{}
	for _, name := range names {
		e := cfg.Egress[name]
		section := "egress." + name
		raw := e.URL
		if raw == "" && e.Kind == "git" {
			raw = defaultGitURL
		}
		if raw == "" && e.Kind == "github-actions" {
			raw = defaultActionsURL
		}
		base, err := url.Parse(raw)
		if err != nil || base.Scheme == "" || base.Host == "" {
			return nil, fmt.Errorf("config: %s.url: %q is not an absolute URL", section, raw)
		}
		switch e.Kind {
		case "", "http":
			if e.Header == "" || e.ValueEnv == "" || len(e.Repos) > 0 || len(e.PushBranches) > 0 {
				return nil, fmt.Errorf("config: %s: kind http needs header and value_env (and no repos, push_branches)", section)
			}
			v, err := env(section, "value_env", e.ValueEnv)
			if err != nil {
				return nil, err
			}
			ups[name] = cp.HTTPUpstream{Base: base, Header: e.Header, Prefix: e.Prefix, Headers: e.Headers,
				Credential: func(context.Context) (string, error) { return v, nil }}
		case "git", "github-actions":
			if e.Header != "" || e.Prefix != "" || e.ValueEnv != "" || len(e.Headers) > 0 {
				return nil, fmt.Errorf("config: %s: kind %s takes its credentials from the github section (no header, prefix, value_env, headers)", section, e.Kind)
			}
			if ints.githubToken == nil {
				return nil, fmt.Errorf("config: %s: kind %s needs the github section", section, e.Kind)
			}
			repos := e.Repos
			if len(repos) == 0 {
				repos = cfg.GitHub.Repos
			}
			if len(repos) == 0 {
				return nil, fmt.Errorf("config: %s: no repositories (repos, or github.repos)", section)
			}
			if err := checkRepoPatterns(repos); err != nil {
				return nil, fmt.Errorf("config: %s.repos: %w", section, err)
			}
			if e.Kind == "github-actions" {
				if len(e.PushBranches) > 0 {
					return nil, fmt.Errorf("config: %s: kind github-actions takes no push_branches", section)
				}
				ups[name] = cp.ActionsUpstream{Base: base, Token: ints.githubToken, Repos: repos}
				continue
			}
			if err := cp.CheckPushBranches(e.PushBranches); err != nil {
				return nil, fmt.Errorf("config: %s.push_branches: %w", section, err)
			}
			ups[name] = cp.GitUpstream{Base: base, Token: ints.githubToken, Repos: repos, PushBranches: e.PushBranches}
		default:
			return nil, fmt.Errorf("config: %s.kind: %q is not http, git or github-actions", section, e.Kind)
		}
	}
	return ups, nil
}

// pushGuard decides which branches the CP may delete: those a git entry
// of the egress section allows to push (its repos, else github.repos, and
// its push_branches). A branch is allowed if any entry allows it.
func pushGuard(cfg cpConfig) func(repo, branch string) bool {
	return func(repo, branch string) bool {
		for _, e := range cfg.Egress {
			if e.Kind != "git" {
				continue
			}
			repos := e.Repos
			if len(repos) == 0 && cfg.GitHub != nil {
				repos = cfg.GitHub.Repos
			}
			if cp.PushAllowed(repos, e.PushBranches, repo, branch) {
				return true
			}
		}
		return false
	}
}
