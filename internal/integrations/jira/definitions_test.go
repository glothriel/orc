package jira

import (
	"encoding/json"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

// TestEventDataIsDeclared diffs snapshots that raise every event type and
// compares the data of each event with the fields its definition declares.
func TestEventDataIsDeclared(t *testing.T) {
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	ref := core.EntityRef{Source: SourceName, Kind: "issue", ID: "ABC-1"}
	snap := func(s issueState) core.EntitySnapshot {
		b, err := json.Marshal(s)
		require.NoError(t, err)
		var data map[string]any
		require.NoError(t, json.Unmarshal(b, &data))
		return core.EntitySnapshot{Ref: ref, Data: data, TakenAt: at}
	}
	base := snap(issueState{Issue: "ABC-1", Summary: "s", Description: "d", Labels: []string{"a"}, Status: "Open", Comments: []comment{}})
	cur := snap(issueState{Issue: "ABC-1", Summary: "s", Description: "d", Labels: []string{"b"}, Status: "Done",
		Comments: []comment{{ID: "1", Author: actor{Login: "u"}, Body: "hi"}}})
	events, err := NewDiffer("bot").Diff(&base, cur)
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
	require.Equal(t, []string{"base_url", "api_url", "email", "token", "bot_account_id", "webhook_token", "jql", "poll_interval"}, paths)
}

// TestCapabilityParamsAreTheDefined checks that the parameter check reads the
// keys the definitions declare.
func TestCapabilityParamsAreTheDefined(t *testing.T) {
	byName := map[string][]core.Key{}
	for _, c := range definitions().Capabilities {
		byName[c.Name] = c.Params
	}
	require.Equal(t, readParamKeys(), byName[ReadCapability])
	require.Equal(t, writeParamKeys(), byName[WriteCapability])

	require.NoError(t, checkParams(WriteCapability, writeParamKeys(), json.RawMessage(`{"issues":["A-1"],"comment":true,"fields":["x"]}`)))
	for _, bad := range []string{``, `{}`, `{"issues":"A-1"}`, `{"issues":["A-1"],"comment":"yes"}`, `{"issues":["A-1"],"other":1}`} {
		require.Error(t, checkParams(WriteCapability, writeParamKeys(), json.RawMessage(bad)), bad)
	}
	require.ErrorContains(t, checkParams(ReadCapability, readParamKeys(), json.RawMessage(`{"jql":1}`)), "jql must be a string")
}
