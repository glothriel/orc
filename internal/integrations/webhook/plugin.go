// Package webhook is the plugin for a generic webhook: any HTTP caller posts a
// JSON body to /hooks/webhook/<endpoint> and it is published as the event
// webhook.received, which a wait, an interrupt or a trigger can take.
package webhook

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"sort"

	"orc/internal/plugin"
	"orc/internal/secret"
)

// Name is the plugin's name and the name of its event hook.
const Name = "webhook"

// EventReceived is the event of a body posted to an endpoint.
const EventReceived = "webhook.received"

// defaultMaxBody is the body limit when max_body is not set.
const defaultMaxBody = "256KiB"

var endpointName = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// PluginConfig is the plugins.webhook section of orc.yaml.
type PluginConfig struct {
	Endpoints   []string          `yaml:"endpoints" doc:"the names served under /hooks/webhook/<name>; URL-safe (letters, digits, -, _ and .) and unique. Required."`
	MaxBody     string            `yaml:"max_body" doc:"the largest body: plain bytes, KiB or MiB; default 256KiB. A larger body gets 413."`
	CORSOrigins []string          `yaml:"cors_origins" doc:"origins allowed to call from a browser, as scheme://host[:port]. Unset: no CORS headers."`
	Secrets     map[string]string `yaml:"secrets" doc:"endpoint name to the ref of its signing secret, resolved on each request. An endpoint without an entry is open."`
}

type webhookPlugin struct{}

// Plugin returns the webhook plugin.
func Plugin() plugin.Plugin { return webhookPlugin{} }

func (webhookPlugin) Name() string { return Name }

// Offline contributes the event type and the definitions.
func (webhookPlugin) Offline(plugin.Decoder) plugin.Contribution {
	return plugin.Contribution{EventTypes: []string{EventReceived}, Definitions: definitions()}
}

// Check decodes the config strictly and checks every key.
func (webhookPlugin) Check(cfg plugin.Decoder, refs *secret.Checker) error {
	var c PluginConfig
	if err := cfg.Decode(&c); err != nil {
		return err
	}
	_, err := c.check(refs)
	return err
}

// check validates the config and returns the body limit in bytes; nil refs
// skips the secret refs.
func (c PluginConfig) check(refs *secret.Checker) (int64, error) {
	seen := map[string]bool{}
	for _, e := range c.Endpoints {
		switch {
		case e == "":
			return 0, fmt.Errorf("config: plugins.webhook.endpoints: an endpoint name is empty")
		case !endpointName.MatchString(e):
			return 0, fmt.Errorf("config: plugins.webhook.endpoints: %q is not URL-safe (letters, digits, -, _ and .)", e)
		case seen[e]:
			return 0, fmt.Errorf("config: plugins.webhook.endpoints: %q is listed twice", e)
		}
		seen[e] = true
	}
	max := c.MaxBody
	if max == "" {
		max = defaultMaxBody
	}
	limit, err := parseSize(max)
	if err != nil {
		return 0, fmt.Errorf("config: plugins.webhook.max_body: %w", err)
	}
	for _, o := range c.CORSOrigins {
		if err := checkOrigin(o); err != nil {
			return 0, fmt.Errorf("config: plugins.webhook.cors_origins: %q: %w", o, err)
		}
	}
	names := make([]string, 0, len(c.Secrets))
	for k := range c.Secrets {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		if !seen[k] {
			return 0, fmt.Errorf("config: plugins.webhook.secrets: %q is not in endpoints", k)
		}
		if refs == nil {
			continue
		}
		if err := refs.Check(c.Secrets[k]); err != nil {
			return 0, fmt.Errorf("config: plugins.webhook.secrets.%s: %w", k, err)
		}
	}
	return limit, nil
}

// checkOrigin requires scheme://host[:port] with nothing else.
func checkOrigin(o string) error {
	u, err := url.Parse(o)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil ||
		u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("not an origin (want scheme://host[:port], for example https://example.com)")
	}
	return nil
}

func (webhookPlugin) Build(deps plugin.PluginDeps, cfg plugin.Decoder) (plugin.Contribution, error) {
	var c PluginConfig
	if err := cfg.Decode(&c); err != nil {
		return plugin.Contribution{}, err
	}
	// Refs were checked by Check; they are resolved at use, never here.
	limit, err := c.check(nil)
	if err != nil {
		return plugin.Contribution{}, err
	}
	h := &hook{
		endpoints: map[string]bool{},
		max:       limit,
		origins:   slices.Clone(c.CORSOrigins),
		secrets:   c.Secrets,
		clock:     deps.Clock,
		resolve:   deps.Secrets,
	}
	for _, e := range c.Endpoints {
		h.endpoints[e] = true
	}
	return plugin.Contribution{Hook: h, EventTypes: []string{EventReceived}}, nil
}
