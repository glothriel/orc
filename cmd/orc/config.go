package main

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/goccy/go-yaml"

	"orc/internal/core"
	durabledbos "orc/internal/durable/dbos"
	"orc/internal/plugin"
	"orc/internal/sandbox/firecracker"
	"orc/internal/skill"
)

// cpConfig is orc.yaml.
type cpConfig struct {
	Listen struct {
		HTTP string `yaml:"http" doc:"Address of the HTTP API, the UI, /hooks/ and /healthz. No default."`
		GRPC string `yaml:"grpc" doc:"gRPC address workers connect to (orc cp; orc dev runs the worker in-process). Default :9090."`
	} `yaml:"listen" doc:"Listen addresses of the control plane."`
	DataDir      string `yaml:"data_dir" doc:"SQLite database and DBOS state. Default data."`
	WorkflowsDir string `yaml:"workflows_dir" doc:"Workflows, lib/ and central manifests; usually a checkout of the config repository. Required."`
	// SkillPool is the skills by name: a directory each, relative to the file.
	SkillPool map[string]string `yaml:"skill_pool" doc:"Skills by name: name to path, a directory with a SKILL.md, relative to the config file, ~/ allowed. A malformed skill or an invalid name fails the config load. Default none."`
	// Skills are the names of pool skills every agent loads.
	Skills []string `yaml:"skills" doc:"Names of pool skills that agents load. An invalid name fails the config load. Default none."`
	// skills are the loaded skills of SkillPool.
	skills map[string]core.Skill
	// ManifestsDir is the central repository manifests directory, under
	// workflows_dir (default manifests). Resolved to an absolute path.
	ManifestsDir string `yaml:"manifests_dir" doc:"Central manifests, relative to workflows_dir, no '..'. Default manifests."`
	Auth         struct {
		Username string `yaml:"username" doc:"HTTP Basic user for the API and UI. No default."`
		// Password is a secret ref resolved when a request authenticates.
		Password string `yaml:"password" doc:"Ref to the password, resolved on each login. Without it, Basic is off. Required unless auth.proxy is set."`
		// Proxy trusts the identity headers of an OAuth proxy in front of orc.
		Proxy *authProxyConfig `yaml:"proxy" doc:"Trust an authenticating proxy in front of orc. A request carrying the email header is allowed when its email or a group is listed; both lists empty allows any email. orc trusts these headers, so run it only behind the proxy and pass /hooks/ through unauthenticated (webhooks carry their own secrets). Default none."`
	} `yaml:"auth" doc:"Authentication of the API and UI."`
	Workers []workerEntry `yaml:"workers" doc:"One entry per worker that may connect (orc cp). Default none."`
	// Proxies are the outside systems sandboxes reach through the CP, by
	// proxy name.
	Proxies map[string]proxyConfig `yaml:"proxies" doc:"Outside services workers reach through the control plane, by proxy name. A plugin can provide a proxy of its own, which needs no entry. Default none."`
	// PluginsDir is the directory of the script plugins, resolved to an
	// absolute path.
	PluginsDir string `yaml:"plugins_dir" doc:"Script plugins: <name>.js is the control plane file of a plugin and <name>.worker.js its worker file, relative to the config file, ~/ allowed. A missing directory means none; a name of a bundled plugin fails the load. Read once at start. Default plugins."`
	// script are the loaded script plugins of PluginsDir.
	script []plugin.Plugin
	// Plugins are the configs of the plugins, by plugin name.
	Plugins map[string]any `yaml:"plugins" doc:"Configs of the plugins, bundled and script, by plugin name; a plugin's section is documented on its plugin page, a script plugin's is checked against its configSchema. A section is absent unless the plugin is used."`
	// UI is the whitelabel of the web UI.
	UI struct {
		// Title replaces "orc" in the UI (trimmed, at most 64 characters).
		Title string `yaml:"title" doc:"Title of the web UI, instead of orc. Trimmed and cut to 64 characters (with a warning). Default orc."`
		// Icon is the path of an SVG or PNG file, relative to the config file.
		Icon string `yaml:"icon" doc:"SVG or PNG file (up to 256 KB) shown beside the title and as the favicon, relative to the config file, ~/ allowed. A missing, unreadable, too large or other file logs a warning and the UI keeps its default icon. Default none."`
	} `yaml:"ui" doc:"Whitelabel of the web UI."`
	DBOS struct {
		// PollInterval is a Go duration (default durabledbos.DefaultPollInterval):
		// how often DBOS checks for messages written by another process.
		PollInterval string `yaml:"poll_interval" doc:"How often DBOS looks for messages written by another process, a Go duration. Default 1s."`
	} `yaml:"dbos" doc:"Settings of the durable execution engine."`
}

// agentConfig is one agent of worker.yaml.
type agentConfig struct {
	Command string            `yaml:"command" doc:"Agent command, speaking ACP; a bare name is looked up on PATH, a path is relative to the file. Required."`
	Default bool              `yaml:"default" doc:"Whether nodes without agent use this agent; true for at most one. Without it the first agent of the file is the default. Default false."`
	Args    []string          `yaml:"args" doc:"Arguments of the command. Default none."`
	Env     map[string]string `yaml:"env" doc:"Extra environment of the command. Default none."`
	Sandbox struct {
		// Access is the proxies the agent's jobs may reach, with settings.
		Access map[string]map[string]any `yaml:"access" doc:"Mapping of proxy name to settings (for example anthropic: {}) the agent's jobs may reach; an agent without it gets no model proxy. The git host proxy and the tool server are always granted. Default none."`
	} `yaml:"sandbox" doc:"What the agent's sandbox may reach."`
}

// workerConfig is worker.yaml.
type workerConfig struct {
	ID string `yaml:"id" doc:"Worker id; matches a workers[].id of the control plane. Required."`
	CP struct {
		Addr string `yaml:"addr" doc:"gRPC address of the control plane. Required for orc worker and orc sandbox run."`
		// Token is an env: ref; the worker has no stores.
		Token string `yaml:"token" doc:"An env: ref to this worker's token (the value of the control plane's workers[].token); other stores are an error, since the worker has no stores. Required for orc worker and orc sandbox run."`
	} `yaml:"cp" doc:"The control plane the worker connects to."`
	Root string `yaml:"root" doc:"Working directory: clones, worktrees, sandboxes/. Default ~/.orc."`
	// ConcurrencyPools are the sizes of the pools of jobs run at once.
	ConcurrencyPools map[string]int `yaml:"concurrency_pools" doc:"Mapping of concurrency pool name to the number of jobs that run at once in it; a name matches ^[a-z][a-z0-9_]{0,30}$. The pools heavy and light always exist; one that is missing, or has a size of 0 or less, gets its default: heavy max(CPUs/2, 2), light 10. Shell and agent nodes pick a pool with concurrency_pool, git nodes use light. Default heavy and light with their defaults."`
	// MaxJobs is read only to warn that it is ignored.
	MaxJobs int `yaml:"max_jobs" doc:"-"`
	// SkillPool is the skills by name: a directory each, relative to the file.
	SkillPool map[string]string `yaml:"skill_pool" doc:"Skills by name, as in orc.yaml: name to path, relative to the config file. Default none."`
	// Skills are the names of pool skills every agent loads.
	Skills []string `yaml:"skills" doc:"Names of pool skills that agents load. Default none."`
	// skills are the loaded skills of SkillPool.
	skills map[string]core.Skill
	// GitURL is the clone URL template with {repo}, as the workflow runs'
	// sandboxes see it (default https://github.com/{repo}.git, which the
	// sandbox's git gateway carries to the CP; a file:// or local path is
	// only for the host driver).
	GitURL string `yaml:"git_url" doc:"Clone URL template with {repo}, as the sandboxes of workflow runs see it. A local path (./remotes/{repo}.git) only works with the host driver. Default https://github.com/{repo}.git."`
	// GitIdentity is the author and committer of every commit made in a
	// workspace (default orc <orc@localhost>); name and email are both
	// required when it is present.
	GitIdentity struct {
		Name  string `yaml:"name" doc:"Author and committer name. Required when git_identity is present. Default orc."`
		Email string `yaml:"email" doc:"Author and committer email. Required when git_identity is present. Default orc@localhost."`
	} `yaml:"git_identity" doc:"Author and committer of every commit made in a workspace. Written into the config of each repository's bare clone on every sync, so it does not depend on the host's or sandbox's gitconfig; GIT_AUTHOR_* and GIT_COMMITTER_* environment variables override it. When present, name and email are both required."`
	Repos  []string               `yaml:"repos" doc:"Repositories the worker serves (org/name or org/*). Default none."`
	Agents map[string]agentConfig `yaml:"agents" doc:"The agents of the worker, by name. An agent node without agent uses the one with default: true, else the first. Default none."`
	// defaultAgent is the agent of jobs that name none: the one with default,
	// else the first of the file; "" without agents.
	defaultAgent string
	Sandbox      sandboxConfig `yaml:"sandbox" doc:"Where sandboxed work runs and which proxies it reaches."`
	// Plugins are the worker configs of the bundled plugins, by plugin name.
	Plugins map[string]any `yaml:"plugins" doc:"Config of the worker side of the bundled plugins, by plugin name; for example plugins.github: {} offers the github.workflow-run-logs tool and plugins.jira: {} offers jira.read and jira.write. Default none."`
}

func loadYAML(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	if err := yaml.UnmarshalWithOptions(b, v, yaml.DisallowUnknownField()); err != nil {
		return fmt.Errorf("config %s: %s", path, yaml.FormatError(err, false, true))
	}
	return nil
}

// resolvePath expands ~ and makes a path relative to the config file.
func resolvePath(base, p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, rest)
		}
	}
	if p == "" || filepath.IsAbs(p) {
		return p
	}
	joined := filepath.Join(filepath.Dir(base), p)
	// absolute, so the worker's git commands (run in other directories) and
	// agents see the same path
	if abs, err := filepath.Abs(joined); err == nil {
		return abs
	}
	return joined
}

// resolveCommand resolves a command like a path, except a bare name
// (no path separator), which is looked up on PATH when it runs.
func resolveCommand(base, cmd string) string {
	if !strings.ContainsRune(cmd, filepath.Separator) {
		return cmd
	}
	return resolvePath(base, cmd)
}

// checkRepoPatterns checks repository lists of the configs: org/name or
// org/* (every repository of the organization).
func checkRepoPatterns(repos []string) error {
	for _, r := range repos {
		if err := core.CheckRepoPattern(r); err != nil {
			return err
		}
	}
	return nil
}

// loadSkillPool loads the skills of skill_pool (paths resolved against the
// config file at path) and checks the names in skills.
func loadSkillPool(path string, pool map[string]string, selected []string) (map[string]core.Skill, error) {
	skills := make(map[string]core.Skill, len(pool))
	for name, dir := range pool {
		if !core.ValidSkillName(name) {
			return nil, fmt.Errorf("skill_pool: invalid skill name %q", name)
		}
		sk, err := skill.LoadDir(name, resolvePath(path, dir))
		if err != nil {
			return nil, fmt.Errorf("skill_pool %s: %w", name, err)
		}
		skills[name] = sk
	}
	for _, name := range selected {
		if !core.ValidSkillName(name) {
			return nil, fmt.Errorf("skills: invalid skill name %q", name)
		}
	}
	return skills, nil
}

func loadCPConfig(path string) (cpConfig, error) {
	var c cpConfig
	if err := loadYAML(path, &c); err != nil {
		return c, err
	}
	if c.DataDir == "" {
		c.DataDir = "data"
	}
	c.DataDir = resolvePath(path, c.DataDir)
	c.WorkflowsDir = resolvePath(path, c.WorkflowsDir)
	if c.UI.Icon != "" {
		c.UI.Icon = resolvePath(path, c.UI.Icon)
	}
	var err error
	if c.skills, err = loadSkillPool(path, c.SkillPool, c.Skills); err != nil {
		return c, fmt.Errorf("config %s: %w", path, err)
	}
	if c.PluginsDir == "" {
		c.PluginsDir = "plugins"
	}
	c.PluginsDir = resolvePath(path, c.PluginsDir)
	if c.script, err = loadScriptPlugins(c.PluginsDir); err != nil {
		return c, fmt.Errorf("config %s: %w", path, err)
	}
	if err := checkPlugins(newPluginRegistry(c.script), c.Plugins); err != nil {
		return c, fmt.Errorf("config %s: %w", path, err)
	}
	if err := checkSkillCollisions(c); err != nil {
		return c, fmt.Errorf("config %s: %w", path, err)
	}
	if c.Auth.Password != "" {
		if err := newSecretChecker(newPluginRegistry(c.script), c.Plugins).Check(c.Auth.Password); err != nil {
			return c, fmt.Errorf("config %s: auth.password: %w", path, err)
		}
	}
	for _, e := range c.Workers {
		if e.Token == "" {
			continue
		}
		if err := newSecretChecker(newPluginRegistry(c.script), c.Plugins).Check(e.Token); err != nil {
			return c, fmt.Errorf("config %s: workers %s: token: %w", path, e.ID, err)
		}
	}
	if c.WorkflowsDir == "" {
		return c, fmt.Errorf("config %s: workflows_dir is required", path)
	}
	if c.ManifestsDir == "" {
		c.ManifestsDir = "manifests"
	}
	if filepath.IsAbs(c.ManifestsDir) || !filepath.IsLocal(c.ManifestsDir) {
		return c, fmt.Errorf("config %s: manifests_dir %q must be a relative path under workflows_dir, without \"..\"", path, c.ManifestsDir)
	}
	c.ManifestsDir = filepath.Join(c.WorkflowsDir, c.ManifestsDir)
	if _, err := compileProxies(c.Proxies); err != nil {
		return c, fmt.Errorf("config %s: %w", path, err)
	}
	if err := checkProxyClashes(c); err != nil {
		return c, fmt.Errorf("config %s: %w", path, err)
	}
	if _, err := c.dbosPollInterval(); err != nil {
		return c, fmt.Errorf("config %s: %w", path, err)
	}
	return c, nil
}

func loadWorkerConfig(path string) (workerConfig, error) {
	var c workerConfig
	if err := loadYAML(path, &c); err != nil {
		return c, err
	}
	if c.ID == "" {
		return c, fmt.Errorf("config %s: id is required", path)
	}
	if err := checkRepoPatterns(c.Repos); err != nil {
		return c, fmt.Errorf("config %s: repos: %w", path, err)
	}
	if c.Root == "" {
		c.Root = "~/.orc"
	}
	c.Root = resolvePath(path, c.Root)
	// empty stays empty: the defaults depend on the version and the host
	// driver warning on what was set (sandboxDriver)
	c.Sandbox.Firecracker.Cache = resolvePath(path, c.Sandbox.Firecracker.Cache)
	if c.Sandbox.PluginSetupTimeout < 0 {
		return c, fmt.Errorf("config %s: sandbox.plugin_setup_timeout: %s is negative", path, c.Sandbox.PluginSetupTimeout)
	}
	switch c.Sandbox.SleepMode {
	case "": // stop; empty keeps the host driver's warning on what was set
	case firecracker.SleepStop, firecracker.SleepHibernate:
	default:
		return c, fmt.Errorf("config %s: sandbox.sleep_mode: %q is not stop or hibernate", path, c.Sandbox.SleepMode)
	}
	for name := range c.ConcurrencyPools {
		if !core.ValidPoolName(name) {
			return c, fmt.Errorf("config %s: concurrency_pools: invalid pool name %q", path, name)
		}
	}
	if err := c.Sandbox.Cache.check(); err != nil {
		return c, fmt.Errorf("config %s: %w", path, err)
	}
	if err := c.Sandbox.Firecracker.checkImages(); err != nil {
		return c, fmt.Errorf("config %s: %w", path, err)
	}
	if _, _, err := workerProxies(c, slog.New(slog.DiscardHandler)); err != nil {
		return c, fmt.Errorf("config %s: %w", path, err)
	}
	if _, _, err := workerPlugins(c.Plugins, nil); err != nil {
		return c, fmt.Errorf("config %s: %w", path, err)
	}
	if _, err := parseMinFreeDisk(c.Sandbox.MinFreeDisk); err != nil {
		return c, fmt.Errorf("config %s: %w", path, err)
	}
	if _, _, err := c.Sandbox.blockedCIDRs(); err != nil {
		return c, fmt.Errorf("config %s: %w", path, err)
	}
	switch {
	case c.GitIdentity.Name == "" && c.GitIdentity.Email == "":
		c.GitIdentity.Name, c.GitIdentity.Email = "orc", "orc@localhost"
	case c.GitIdentity.Name == "" || c.GitIdentity.Email == "":
		return c, fmt.Errorf("config %s: git_identity: name and email are both required", path)
	}
	var err error
	if c.skills, err = loadSkillPool(path, c.SkillPool, c.Skills); err != nil {
		return c, fmt.Errorf("config %s: %w", path, err)
	}
	if c.GitURL == "" {
		c.GitURL = "https://github.com/{repo}.git"
	}
	if strings.HasPrefix(c.GitURL, "./") || strings.HasPrefix(c.GitURL, "../") {
		// a local path template ("./remotes/{repo}.git", examples/)
		c.GitURL = resolvePath(path, c.GitURL)
	}
	if c.defaultAgent, err = defaultAgent(path, c.Agents); err != nil {
		return c, fmt.Errorf("config %s: agents: %w", path, err)
	}
	for name, r := range c.Agents {
		r.Command = resolveCommand(path, r.Command)
		c.Agents[name] = r
	}
	return c, nil
}

// defaultAgent returns the agent with default: true, else the first one in the
// order of the file at path, which the decoded map does not keep.
func defaultAgent(path string, agents map[string]agentConfig) (string, error) {
	var marked []string
	for name, a := range agents {
		if a.Default {
			marked = append(marked, name)
		}
	}
	slices.Sort(marked)
	switch {
	case len(marked) > 1:
		return "", fmt.Errorf("default: true on more than one agent: %s", strings.Join(marked, ", "))
	case len(marked) == 1:
		return marked[0], nil
	case len(agents) == 0:
		return "", nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read: %w", err)
	}
	var ordered struct {
		Agents yaml.MapSlice `yaml:"agents"`
	}
	if err := yaml.Unmarshal(b, &ordered); err != nil {
		return "", fmt.Errorf("order: %w", err)
	}
	return fmt.Sprint(ordered.Agents[0].Key), nil
}

// dbosPollInterval is dbos.poll_interval (durabledbos.DefaultPollInterval
// when empty).
func (c cpConfig) dbosPollInterval() (time.Duration, error) {
	return pollInterval("dbos", c.DBOS.PollInterval, durabledbos.DefaultPollInterval)
}

// authProxyConfig is auth.proxy; empty header names take the defaults of cp.ProxyAuth.
type authProxyConfig struct {
	EmailHeader  string   `yaml:"email_header" doc:"Header carrying the email, for example X-Forwarded-Email."`
	GroupsHeader string   `yaml:"groups_header" doc:"Header carrying the groups."`
	Emails       []string `yaml:"emails" doc:"Emails that are allowed."`
	Groups       []string `yaml:"groups" doc:"Groups that are allowed."`
}

// workerEntry is one entry of workers.
type workerEntry struct {
	ID string `yaml:"id" doc:"Id of a worker that may connect (orc cp). Required."`
	// Token is a secret ref resolved when the worker connects.
	Token string `yaml:"token" doc:"Ref to the worker's bearer token, resolved when the worker connects or sends a request. Required."`
}
