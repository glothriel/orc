package main

import (
	"context"
	"net/http"
	"testing"
	"time"

	"orc/internal/core"
	"orc/internal/plugin"
)

type extSource struct{}

func (extSource) Changed(context.Context, core.PollCursor) ([]core.EntityRef, core.PollCursor, error) {
	return nil, core.PollCursor{}, nil
}
func (extSource) Webhook(context.Context, map[string][]string, []byte) ([]core.EntityRef, error) {
	return nil, nil
}
func (extSource) Subscribed([]core.Subscription) []core.EntityRef { return nil }
func (extSource) Fetch(context.Context, core.EntityRef) (core.EntitySnapshot, error) {
	return core.EntitySnapshot{}, nil
}

type extDiffer struct{}

func (extDiffer) Diff(*core.EntitySnapshot, core.EntitySnapshot) ([]core.Event, error) {
	return nil, nil
}

type extHook struct{}

func (extHook) ServeHook(http.ResponseWriter, *http.Request, string) core.HookResult {
	return core.HookResult{}
}

func TestAddExtensionRegistersUnderPluginAndKey(t *testing.T) {
	ints := &integrations{sources: core.NewRegistry[core.Source](), hooks: core.NewRegistry[core.EventHook](), differs: core.NewRegistry[core.Differ](), polls: map[string]time.Duration{}}
	if err := ints.addExtension("acme", plugin.Extension{Key: "poll", Source: extSource{}, Differ: extDiffer{}, PollInterval: time.Minute}); err != nil {
		t.Fatal(err)
	}
	if err := ints.addExtension("acme", plugin.Extension{Key: "hook", Hook: extHook{}}); err != nil {
		t.Fatal(err)
	}
	if _, ok := ints.sources.Get("acme.poll"); !ok {
		t.Error("source not registered")
	}
	if _, ok := ints.differs.Get("acme.poll"); !ok {
		t.Error("differ not registered")
	}
	if ints.polls["acme.poll"] != time.Minute {
		t.Errorf("polls: %v", ints.polls)
	}
	if _, ok := ints.hooks.Get("acme.hook"); !ok {
		t.Error("hook not registered")
	}
	if err := ints.addExtension("acme", plugin.Extension{Key: "hook", Hook: extHook{}}); err == nil {
		t.Error("duplicate hook accepted")
	}
}
