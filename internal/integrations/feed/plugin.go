// Package feed is the feed plugin: RSS 2.0 and Atom 1.0 feeds read by name.
package feed

import (
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"orc/internal/core"
	"orc/internal/nodes"
	"orc/internal/plugin"
	"orc/internal/secret"
)

// Name is the plugin's name.
const Name = "feed"

// DefaultPollInterval is how often the feeds are polled when poll_interval is
// empty.
const DefaultPollInterval = 60 * time.Second

// namePattern is what a feed name may be.
var namePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// headerName is a valid HTTP header field name (RFC 9110 token).
var headerName = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")

// Feed is one entry of plugins.feed.feeds.
type Feed struct {
	URL     string            `yaml:"url" doc:"the address of the feed, http or https. Required."`
	Headers map[string]string `yaml:"headers" doc:"headers sent with each request: header name to ref of its value, resolved at each request. Optional."`
}

// PluginConfig is the plugins.feed section.
type PluginConfig struct {
	Feeds        map[string]Feed `yaml:"feeds" doc:"mapping of feed name to its url and headers. A name is lowercase letters, digits and -."`
	PollInterval string          `yaml:"poll_interval" doc:"how often the feeds are polled, a Go duration. Default 60s."`
}

type feedPlugin struct{}

// Plugin returns the feed plugin.
func Plugin() plugin.Plugin { return feedPlugin{} }

func (feedPlugin) Name() string { return Name }

func decode(cfg plugin.Decoder) (PluginConfig, error) {
	var c PluginConfig
	if cfg == nil {
		return c, nil
	}
	err := cfg.Decode(&c)
	return c, err
}

func (c PluginConfig) pollInterval() (time.Duration, error) {
	if c.PollInterval == "" {
		return DefaultPollInterval, nil
	}
	d, err := time.ParseDuration(c.PollInterval)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("config: plugins.feed.poll_interval: %q is not a positive duration", c.PollInterval)
	}
	return d, nil
}

func sortedNames(m map[string]Feed) []string {
	out := make([]string, 0, len(m))
	for n := range m {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func checkURL(s string) error {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("%q is not an absolute http or https URL", s)
	}
	return nil
}

// Offline contributes the definitions only.
func (feedPlugin) Offline(plugin.Decoder) plugin.Contribution {
	return plugin.Contribution{EventTypes: eventTypes(), NodeTypes: nodeTypes(nil), Definitions: definitions()}
}

// Check decodes the config strictly and checks names, URLs, durations and refs.
func (feedPlugin) Check(cfg plugin.Decoder, refs *secret.Checker) error {
	c, err := decode(cfg)
	if err != nil {
		return err
	}
	if _, err := c.pollInterval(); err != nil {
		return err
	}
	for _, n := range sortedNames(c.Feeds) {
		if !namePattern.MatchString(n) {
			return fmt.Errorf("config: plugins.feed.feeds.%s: a name is lowercase letters, digits and '-'", n)
		}
		f := c.Feeds[n]
		if f.URL == "" {
			return fmt.Errorf("config: plugins.feed.feeds.%s.url is required", n)
		}
		if err := checkURL(f.URL); err != nil {
			return fmt.Errorf("config: plugins.feed.feeds.%s.url: %w", n, err)
		}
		hs := make([]string, 0, len(f.Headers))
		for h := range f.Headers {
			hs = append(hs, h)
		}
		sort.Strings(hs)
		for _, h := range hs {
			if !headerName.MatchString(h) {
				return fmt.Errorf("config: plugins.feed.feeds.%s.headers: %q is not a header name", n, h)
			}
			if err := refs.Check(f.Headers[h]); err != nil {
				return fmt.Errorf("config: plugins.feed.feeds.%s.headers.%s: %w", n, h, err)
			}
		}
	}
	return nil
}

// Build creates the client of the configured feeds, the reader of the node
// and the source and differ that poll them.
func (feedPlugin) Build(deps plugin.PluginDeps, cfg plugin.Decoder) (plugin.Contribution, error) {
	c, err := decode(cfg)
	if err != nil {
		return plugin.Contribution{}, err
	}
	poll, err := c.pollInterval()
	if err != nil {
		return plugin.Contribution{}, err
	}
	for n, f := range c.Feeds {
		if !namePattern.MatchString(n) {
			return plugin.Contribution{}, fmt.Errorf("config: plugins.feed.feeds.%s: a name is lowercase letters, digits and '-'", n)
		}
		if err := checkURL(f.URL); err != nil {
			return plugin.Contribution{}, fmt.Errorf("config: plugins.feed.feeds.%s.url: %s", n, strings.TrimSpace(err.Error()))
		}
	}
	cl := newClient(c.Feeds, deps.Secrets)
	out := plugin.Contribution{EventTypes: eventTypes(), NodeTypes: nodeTypes(newReader(cl)), Definitions: definitions()}
	if len(c.Feeds) > 0 {
		out.Source = NewSource(cl, deps.Clock)
		out.Differ = NewDiffer()
		out.PollInterval = poll
	}
	return out, nil
}

// nodeTypes are the node types over the reader; it is nil offline.
func nodeTypes(r nodes.FeedReader) map[string]core.NodeType {
	return map[string]core.NodeType{"feed.items": nodes.NewFeedItems(nodeDefList()[0], r)}
}
