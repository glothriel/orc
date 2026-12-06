package main

import (
	"testing"

	"orc/internal/sys"
)

func TestSlackConfigWiring(t *testing.T) {
	clock := sys.NewClock()
	t.Run("without the section nothing is registered", func(t *testing.T) {
		ints, err := newIntegrations(cpConfig{}, clock)
		if err != nil {
			t.Fatal(err)
		}
		if ints.slack != nil || len(ints.sources.Names()) != 0 || len(ints.linkers) != 0 {
			t.Fatalf("slack registered without a section: %+v", ints)
		}
		d := newDeps()
		d.slack = ints.slack
		types, err := newNodeTypes(d)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := types.Get("slack.reply"); ok {
			t.Fatal("slack.reply registered without a section")
		}
	})
	t.Run("missing env", func(t *testing.T) {
		t.Setenv("SLACK_TOK", "")
		t.Setenv("SLACK_SECRET", "s")
		cfg := cpConfig{Slack: &slackConfig{BotTokenEnv: "SLACK_TOK", SigningSecretEnv: "SLACK_SECRET"}}
		if _, err := newIntegrations(cfg, clock); err == nil {
			t.Fatal("want an error for an unset bot token variable")
		}
		cfg.Slack.BotTokenEnv = ""
		if _, err := newIntegrations(cfg, clock); err == nil {
			t.Fatal("want an error for a missing bot_token_env")
		}
	})
	t.Run("with the section", func(t *testing.T) {
		t.Setenv("SLACK_TOK", "xoxb-1")
		t.Setenv("SLACK_SECRET", "s")
		cfg := cpConfig{Slack: &slackConfig{BotTokenEnv: "SLACK_TOK", SigningSecretEnv: "SLACK_SECRET"}}
		ints, err := newIntegrations(cfg, clock)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := ints.sources.Get("slack"); !ok {
			t.Fatal("source not registered")
		}
		if _, ok := ints.differs.Get("slack"); !ok {
			t.Fatal("differ not registered")
		}
		if len(ints.linkers) != 1 || ints.slack == nil {
			t.Fatal("linker or deps missing")
		}
		d := newDeps()
		d.slack = ints.slack
		types, err := newNodeTypes(d)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := types.Get("slack.reply"); !ok {
			t.Fatal("slack.reply not registered")
		}
		rt := newEventsRuntime(nil, nil, nil, ints, nil, nil, clock, nil)
		if len(rt.pollers) != 0 {
			t.Fatalf("pollers = %d, want none for Slack", len(rt.pollers))
		}
	})
}
