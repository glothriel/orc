package feed

import (
	"strings"
	"testing"

	"github.com/goccy/go-yaml"

	"orc/internal/plugin"
	"orc/internal/secret"
	"orc/internal/sys"
)

type yamlDec struct{ src string }

func (d yamlDec) Decode(v any) error {
	return yaml.UnmarshalWithOptions([]byte(d.src), v, yaml.Strict())
}

type nopDecoder struct{}

func (nopDecoder) Decode(any) error { return nil }

func TestPluginContract(t *testing.T) {
	built, err := Plugin().Build(plugin.PluginDeps{}, nopDecoder{})
	if err != nil {
		t.Fatal(err)
	}
	plugin.TestPlugin(t, Plugin(), built)
}

func TestPluginContractWithFeeds(t *testing.T) {
	cfg := yamlDec{"feeds:\n  a:\n    url: https://example.com/a.xml\npoll_interval: 30s\n"}
	built, err := Plugin().Build(plugin.PluginDeps{Secrets: secret.NewResolver(sys.NewClock())}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	plugin.TestPluginWith(t, Plugin(), cfg, built)
}

func TestCheck(t *testing.T) {
	refs := secret.NewChecker([]string{"env"}, nil)
	for _, tc := range []struct{ name, src, want string }{
		{"ok", "feeds:\n  a-b:\n    url: https://x.test/f\n    headers:\n      Authorization: env:T\npoll_interval: 5s\n", ""},
		{"empty", "{}", ""},
		{"unknown key", "feeds:\n  a:\n    url: https://x.test/f\n    watch: []\n", "watch"},
		{"bad name", "feeds:\n  A_b:\n    url: https://x.test/f\n", "plugins.feed.feeds.A_b"},
		{"no url", "feeds:\n  a: {}\n", "plugins.feed.feeds.a.url"},
		{"bad scheme", "feeds:\n  a:\n    url: ftp://x.test/f\n", "plugins.feed.feeds.a.url"},
		{"bad duration", "poll_interval: soon\n", "plugins.feed.poll_interval"},
		{"zero duration", "poll_interval: 0s\n", "plugins.feed.poll_interval"},
		{"bad header ref", "feeds:\n  a:\n    url: https://x.test/f\n    headers:\n      X-Key: nope:1\n", "plugins.feed.feeds.a.headers.X-Key"},
		{"bad header name", "feeds:\n  a:\n    url: https://x.test/f\n    headers:\n      \"bad name\": env:T\n", "plugins.feed.feeds.a.headers"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Plugin().Check(yamlDec{tc.src}, refs)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to name %q", err, tc.want)
			}
		})
	}
}

func TestPollIntervalDefault(t *testing.T) {
	d, err := PluginConfig{}.pollInterval()
	if err != nil || d != DefaultPollInterval || d.Seconds() != 60 {
		t.Fatalf("got %v, %v", d, err)
	}
}
