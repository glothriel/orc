package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/goccy/go-yaml"

	"orc/internal/core"
	durabledbos "orc/internal/durable/dbos"
	"orc/internal/integrations/github"
	"orc/internal/sandbox/firecracker"
)

// cpConfig is orc.yaml.
type cpConfig struct {
	Listen struct {
		HTTP string `yaml:"http"`
		GRPC string `yaml:"grpc"`
	} `yaml:"listen"`
	DataDir      string `yaml:"data_dir"`
	WorkflowsDir string `yaml:"workflows_dir"`
	// ManifestsDir is the central repository manifests directory, under
	// workflows_dir (default manifests). Resolved to an absolute path.
	ManifestsDir string `yaml:"manifests_dir"`
	Auth         struct {
		Username    string `yaml:"username"`
		PasswordEnv string `yaml:"password_env"`
		// Proxy trusts the identity headers of an OAuth proxy in front of orc.
		Proxy *proxyConfig `yaml:"proxy"`
	} `yaml:"auth"`
	Edges []struct {
		ID       string `yaml:"id"`
		TokenEnv string `yaml:"token_env"`
	} `yaml:"edges"`
	GitHub *githubConfig `yaml:"github"`
	// Egress are the outside services edges reach through the CP, by
	// service name.
	Egress map[string]egressConfig `yaml:"egress"`
	Jira   *jiraConfig             `yaml:"jira"`
	Slack  *slackConfig            `yaml:"slack"`
	DBOS   struct {
		// PollInterval is a Go duration (default durabledbos.DefaultPollInterval):
		// how often DBOS checks for messages written by another process.
		PollInterval string `yaml:"poll_interval"`
	} `yaml:"dbos"`
}

// githubConfig is the optional github section of orc.yaml.
type githubConfig struct {
	APIURL   string `yaml:"api_url"`
	TokenEnv string `yaml:"token_env"`
	// AppIDEnv and PrivateKeyEnv name the variables of the GitHub App
	// credential (numeric ID, PEM private key), instead of token_env.
	AppIDEnv      string `yaml:"app_id_env"`
	PrivateKeyEnv string `yaml:"private_key_env"`
	// AppDir is the removed app_dir key, kept only to reject old configs.
	AppDir           string   `yaml:"app_dir"`
	BotLogin         string   `yaml:"bot_login"`
	WebhookSecretEnv string   `yaml:"webhook_secret_env"`
	Repos            []string `yaml:"repos"`
	// PollInterval is a Go duration (default events.GitHubPollInterval).
	PollInterval string `yaml:"poll_interval"`
	// Trusted decides whose comments and reviews reach workflows.
	Trusted githubTrusted `yaml:"trusted"`
}

// githubTrusted is github.trusted: listed logins, and anyone with at
// least the given repository permission (default write).
type githubTrusted struct {
	Logins     []string `yaml:"logins"`
	Permission string   `yaml:"permission"`
}

// jiraConfig is the optional jira section of orc.yaml.
type jiraConfig struct {
	BaseURL         string `yaml:"base_url"`
	EmailEnv        string `yaml:"email_env"`
	TokenEnv        string `yaml:"token_env"`
	BotAccountID    string `yaml:"bot_account_id"`
	WebhookTokenEnv string `yaml:"webhook_token_env"`
	JQL             string `yaml:"jql"`
	// PollInterval is a Go duration (default events.JiraPollInterval).
	PollInterval string `yaml:"poll_interval"`
}

// slackConfig is the optional slack section of orc.yaml. The Slack source
// has no poll interval: threads are read when a webhook names them.
type slackConfig struct {
	APIURL           string   `yaml:"api_url"`
	BotTokenEnv      string   `yaml:"bot_token_env"`
	SigningSecretEnv string   `yaml:"signing_secret_env"`
	Channels         []string `yaml:"channels"`
	Users            []string `yaml:"users"`
}

// agentConfig is one agent of edge.yaml.
type agentConfig struct {
	Command string            `yaml:"command"`
	Args    []string          `yaml:"args"`
	Env     map[string]string `yaml:"env"`
}

// edgeConfig is edge.yaml.
type edgeConfig struct {
	ID string `yaml:"id"`
	CP struct {
		Addr     string `yaml:"addr"`
		TokenEnv string `yaml:"token_env"`
	} `yaml:"cp"`
	Root    string `yaml:"root"`
	MaxJobs int    `yaml:"max_jobs"`
	// GitURL is the clone URL template with {repo}, as the workflow runs'
	// sandboxes see it (default https://github.com/{repo}.git, which the
	// sandbox's git service carries to the CP; a file:// or local path is
	// only for the host driver).
	GitURL string `yaml:"git_url"`
	// GitIdentity is the author and committer of every commit made in a
	// workspace (default orc <orc@localhost>); name and email are both
	// required when it is present.
	GitIdentity struct {
		Name  string `yaml:"name"`
		Email string `yaml:"email"`
	} `yaml:"git_identity"`
	Repos   []string               `yaml:"repos"`
	Agents  map[string]agentConfig `yaml:"agents"`
	Sandbox sandboxConfig          `yaml:"sandbox"`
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
	// absolute, so the edge's git commands (run in other directories) and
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
	if c.GitHub != nil {
		if c.GitHub.AppDir != "" {
			return c, fmt.Errorf("config %s: github.app_dir is removed: use github.app_id_env and github.private_key_env (variables holding the App ID and the PEM private key)", path)
		}
		if err := checkRepoPatterns(c.GitHub.Repos); err != nil {
			return c, fmt.Errorf("config %s: github.repos: %w", path, err)
		}
		if p := c.GitHub.Trusted.Permission; p != "" {
			if _, ok := github.PermissionRank(p); !ok {
				return c, fmt.Errorf("config %s: github.trusted.permission: %q is not one of read, triage, write, maintain, admin", path, p)
			}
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
	if _, err := c.dbosPollInterval(); err != nil {
		return c, fmt.Errorf("config %s: %w", path, err)
	}
	return c, nil
}

func loadEdgeConfig(path string) (edgeConfig, error) {
	var c edgeConfig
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
	switch c.Sandbox.SleepMode {
	case "": // stop; empty keeps the host driver's warning on what was set
	case firecracker.SleepStop, firecracker.SleepHibernate:
	default:
		return c, fmt.Errorf("config %s: sandbox.sleep_mode: %q is not stop or hibernate", path, c.Sandbox.SleepMode)
	}
	if _, err := parseMinFreeDisk(c.Sandbox.MinFreeDisk); err != nil {
		return c, fmt.Errorf("config %s: %w", path, err)
	}
	switch {
	case c.GitIdentity.Name == "" && c.GitIdentity.Email == "":
		c.GitIdentity.Name, c.GitIdentity.Email = "orc", "orc@localhost"
	case c.GitIdentity.Name == "" || c.GitIdentity.Email == "":
		return c, fmt.Errorf("config %s: git_identity: name and email are both required", path)
	}
	if c.GitURL == "" {
		c.GitURL = "https://github.com/{repo}.git"
	}
	if strings.HasPrefix(c.GitURL, "./") || strings.HasPrefix(c.GitURL, "../") {
		// a local path template ("./remotes/{repo}.git", examples/)
		c.GitURL = resolvePath(path, c.GitURL)
	}
	for name, r := range c.Agents {
		r.Command = resolveCommand(path, r.Command)
		c.Agents[name] = r
	}
	return c, nil
}

// dbosPollInterval is dbos.poll_interval (durabledbos.DefaultPollInterval
// when empty).
func (c cpConfig) dbosPollInterval() (time.Duration, error) {
	return pollInterval("dbos", c.DBOS.PollInterval, durabledbos.DefaultPollInterval)
}

// proxyConfig is auth.proxy; empty header names take the defaults of cp.ProxyAuth.
type proxyConfig struct {
	EmailHeader  string   `yaml:"email_header"`
	GroupsHeader string   `yaml:"groups_header"`
	Emails       []string `yaml:"emails"`
	Groups       []string `yaml:"groups"`
}
