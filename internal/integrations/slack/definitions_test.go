package slack

import (
	"encoding/json"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

// TestEventDataIsDeclared diffs a snapshot that raises every event type and
// compares the data of each event with the fields its definition declares.
func TestEventDataIsDeclared(t *testing.T) {
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	b, err := json.Marshal(threadState{Channel: "C1", ThreadTS: "1.1", BotUserID: "B1", Messages: []threadMessage{
		{TS: "1.1", User: "U1", Email: "a@acme.com", Text: "hi"},
		{TS: "1.2", User: "U2", Email: "b@acme.com", Text: "<@B1> help"},
	}})
	require.NoError(t, err)
	var data map[string]any
	require.NoError(t, json.Unmarshal(b, &data))
	cur := core.EntitySnapshot{Ref: core.EntityRef{Source: SourceName, Kind: "thread", ID: "C1:1.1"}, Data: data, TakenAt: at}
	// the first read only takes messages of the last 10 minutes
	for i := range cur.Data["messages"].([]any) {
		cur.Data["messages"].([]any)[i].(map[string]any)["ts"] = []string{"1767268800.1", "1767268800.2"}[i]
	}
	events, err := NewDiffer(Config{}).Diff(nil, cur)
	require.NoError(t, err)

	defs := map[string]core.EventDef{}
	for _, e := range eventDefs() {
		defs[e.Type] = e
	}
	seen := map[string]bool{}
	for _, ev := range events {
		def, ok := defs[ev.Type]
		require.True(t, ok, "event %s is not defined", ev.Type)
		seen[ev.Type] = true
		var declared, got []string
		for _, f := range def.Data {
			declared = append(declared, f.Name)
		}
		for k := range ev.Data {
			got = append(got, k)
		}
		sort.Strings(declared)
		sort.Strings(got)
		require.Equal(t, declared, got, "data of %s", ev.Type)
	}
	var types []string
	for typ := range defs {
		require.True(t, seen[typ], "the test raises no %s", typ)
		types = append(types, typ)
	}
	require.ElementsMatch(t, eventTypes(), types)
}

func TestPluginConfigKeysAreDocumented(t *testing.T) {
	keys, err := core.KeysOf(PluginConfig{})
	require.NoError(t, err)
	var paths []string
	for _, k := range keys {
		paths = append(paths, k.Path)
	}
	require.Equal(t, []string{"api_url", "bot_token", "signing_secret", "channels", "users"}, paths)
}
