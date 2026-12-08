package main

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/goccy/go-yaml"

	"orc/internal/cp"
	"orc/internal/plugin"
)

// egressConfig is one outside service of orc.yaml's egress section.
type egressConfig struct {
	// Kind is http (an API with one credential header, the default), git
	// (git over smart HTTP with the token of a git host) or a kind of a
	// plugin (github:actions: job lists and job logs of GitHub workflow runs).
	Kind string `yaml:"kind,omitempty"`
	URL  string `yaml:"url,omitempty"`
	// http: the credential header, a prefix before the value ("Bearer ")
	// and the environment variable holding the value.
	Header   string `yaml:"header,omitempty"`
	Prefix   string `yaml:"prefix,omitempty"`
	ValueEnv string `yaml:"value_env,omitempty"`
	// Headers are added to every request (http).
	Headers map[string]string `yaml:"headers,omitempty"`
	// GitHost is the plugin whose git host git uses (default: the only
	// plugin with a git host).
	GitHost string `yaml:"git_host,omitempty"`
	// Repos are the repositories git may reach (default: the repos of the
	// git host).
	Repos []string `yaml:"repos,omitempty"`
	// PushBranches are the only branches a push may update (git): names
	// or prefix/*; none: git is read only. Keep default branches out.
	PushBranches []string `yaml:"push_branches,omitempty"`
}

// pluginOptions decodes the keys of an entry of a plugin's kind (all but
// kind); a key the kind does not know is an error.
func (e egressConfig) pluginOptions(section string) (plugin.Decoder, error) {
	b, err := yaml.Marshal(e)
	if err != nil {
		return nil, fmt.Errorf("config: %s: %w", section, err)
	}
	var m map[string]any
	if err := yaml.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("config: %s: %w", section, err)
	}
	delete(m, "kind")
	return yamlDecoder{label: section, node: m}, nil
}

// gitEntry is a resolved egress entry of kind git: what a push may update.
type gitEntry struct {
	repos        []string
	pushBranches []string
}

// pluginsWithGitHost returns the names of the plugins with a git host.
func pluginsWithGitHost(built map[string]plugin.Contribution) []string {
	var names []string
	for n, c := range built {
		if c.GitHost != nil {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	return names
}

// selectGitHost returns the git host an entry of kind git uses: git_host,
// or the only one.
func selectGitHost(built map[string]plugin.Contribution, name string) (*plugin.GitHost, error) {
	hosts := pluginsWithGitHost(built)
	if name != "" {
		c, ok := built[name]
		if !ok || c.GitHost == nil {
			return nil, fmt.Errorf("git_host: %q is not a plugin with a git host (git hosts: %s)", name, listOrNone(hosts))
		}
		return c.GitHost, nil
	}
	switch len(hosts) {
	case 1:
		return built[hosts[0]].GitHost, nil
	case 0:
		return nil, fmt.Errorf("kind git needs a plugin with a git host under plugins")
	default:
		return nil, fmt.Errorf("several plugins have a git host: set git_host to one of %s", strings.Join(hosts, ", "))
	}
}

func listOrNone(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

// egressUpstreams builds the upstreams of the egress section; nil when
// the section is empty. It records the resolved git entries in ints for
// the push guard.
func egressUpstreams(cfg cpConfig, ints *integrations) (map[string]cp.Upstream, error) {
	if len(cfg.Egress) == 0 {
		return nil, nil //nolint:nilnil // no egress configured
	}
	kinds := map[string]plugin.EgressKind{}
	for _, c := range ints.built {
		for k, b := range c.EgressKinds {
			kinds[k] = b
		}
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
		switch e.Kind {
		case "", "http":
			base, err := parseEgressURL(section, e.URL)
			if err != nil {
				return nil, err
			}
			if e.Header == "" || e.ValueEnv == "" || len(e.Repos) > 0 || len(e.PushBranches) > 0 || e.GitHost != "" {
				return nil, fmt.Errorf("config: %s: kind http needs header and value_env (and no repos, push_branches, git_host)", section)
			}
			v, err := env(section, "value_env", e.ValueEnv)
			if err != nil {
				return nil, err
			}
			ups[name] = cp.HTTPUpstream{Base: base, Header: e.Header, Prefix: e.Prefix, Headers: e.Headers,
				Credential: func(context.Context) (string, error) { return v, nil }}
		case "git":
			up, entry, err := gitUpstream(section, e, ints.built)
			if err != nil {
				return nil, err
			}
			ups[name] = up
			ints.gitEntries = append(ints.gitEntries, entry)
		default:
			build, ok := kinds[e.Kind]
			if !ok {
				valid := append([]string{"http", "git"}, sortedKeys(kinds)...)
				return nil, fmt.Errorf("config: %s.kind: %q is not %s", section, e.Kind, joinOr(valid))
			}
			opts, err := e.pluginOptions(section)
			if err != nil {
				return nil, err
			}
			up, err := build(opts)
			if err != nil {
				return nil, fmt.Errorf("config: %s: kind %s: %w", section, e.Kind, err)
			}
			ups[name] = up
		}
	}
	return ups, nil
}

func gitUpstream(section string, e egressConfig, built map[string]plugin.Contribution) (cp.Upstream, gitEntry, error) {
	if e.Header != "" || e.Prefix != "" || e.ValueEnv != "" || len(e.Headers) > 0 {
		return nil, gitEntry{}, fmt.Errorf("config: %s: kind git takes its credentials from the git host (no header, prefix, value_env, headers)", section)
	}
	host, err := selectGitHost(built, e.GitHost)
	if err != nil {
		return nil, gitEntry{}, fmt.Errorf("config: %s: %w", section, err)
	}
	raw := e.URL
	if raw == "" {
		raw = host.CloneURL
	}
	base, err := parseEgressURL(section, raw)
	if err != nil {
		return nil, gitEntry{}, err
	}
	repos := e.Repos
	if len(repos) == 0 {
		repos = host.Repos
	}
	if len(repos) == 0 {
		return nil, gitEntry{}, fmt.Errorf("config: %s: no repositories (repos, or the repos of the git host)", section)
	}
	if err := checkRepoPatterns(repos); err != nil {
		return nil, gitEntry{}, fmt.Errorf("config: %s.repos: %w", section, err)
	}
	if err := cp.CheckPushBranches(e.PushBranches); err != nil {
		return nil, gitEntry{}, fmt.Errorf("config: %s.push_branches: %w", section, err)
	}
	return cp.GitUpstream{Base: base, Token: host.Token, Repos: repos, PushBranches: e.PushBranches},
		gitEntry{repos: repos, pushBranches: e.PushBranches}, nil
}

func parseEgressURL(section, raw string) (*url.URL, error) {
	base, err := url.Parse(raw)
	if err != nil || base.Scheme == "" || base.Host == "" {
		return nil, fmt.Errorf("config: %s.url: %q is not an absolute URL", section, raw)
	}
	return base, nil
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// joinOr formats "a, b or c".
func joinOr(l []string) string {
	if len(l) < 2 {
		return strings.Join(l, "")
	}
	return strings.Join(l[:len(l)-1], ", ") + " or " + l[len(l)-1]
}

// pushGuard decides which branches the CP may delete: those a resolved git
// entry of the egress section allows to push (its repos and push_branches).
// A branch is allowed if any entry allows it.
func (i *integrations) pushGuard(repo, branch string) bool {
	for _, e := range i.gitEntries {
		if cp.PushAllowed(e.repos, e.pushBranches, repo, branch) {
			return true
		}
	}
	return false
}
