package jira_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/integrations/jira"
	"orc/internal/integrations/jira/fake"
	"orc/internal/plugin"
)

func writeTools(t *testing.T, e *env, params string) map[string]core.CapabilityTool {
	t.Helper()
	ep := jira.Plugin().(plugin.WorkerPlugin)
	c, err := ep.Capabilities(&fakeTunnel{base: e.fj.Server().URL}, yamlDecoder("{}"))
	require.NoError(t, err)
	require.Len(t, c.Capabilities, 2)
	require.Equal(t, "jira.write", c.Capabilities[1].Name())
	tools, err := c.Capabilities[1].Tools(json.RawMessage(params))
	require.NoError(t, err)
	out := map[string]core.CapabilityTool{}
	for _, tl := range tools {
		out[tl.Name] = tl
	}
	return out
}

func toolEnv(t *testing.T) *env {
	e := newEnv(t)
	e.fj.AddIssue("ABC-1", "To Do", "keep")
	e.fj.AddIssue("ABC-2", "To Do")
	e.fj.AddEditField(fake.EditField{ID: "summary", Name: "Summary", Type: "string"})
	e.fj.AddEditField(fake.EditField{ID: "customfield_1", Name: "Notes", Type: "doc"})
	e.fj.AddEditField(fake.EditField{ID: "priority", Name: "Priority", Type: "priority"})
	return e
}

func TestWriteCapabilityParams(t *testing.T) {
	ep := jira.Plugin().(plugin.WorkerPlugin)
	c, err := ep.Capabilities(nil, yamlDecoder("{}"))
	require.NoError(t, err)
	w := c.Capabilities[1]
	for _, p := range []string{``, `{}`, `{"comment":true}`, `{"issues":["bad"]}`, `{"issues":["ABC-1"],"x":1}`} {
		_, err := w.Tools(json.RawMessage(p))
		require.Error(t, err, p)
	}
	names := func(p string) []string {
		tools, err := w.Tools(json.RawMessage(p))
		require.NoError(t, err)
		var n []string
		for _, tl := range tools {
			n = append(n, tl.Name)
		}
		return n
	}
	require.Empty(t, names(`{"issues":["ABC-1"]}`))
	require.Equal(t, []string{"jira_add_comment"}, names(`{"issues":["ABC-1"],"comment":true}`))
	require.Equal(t, []string{"jira_update_labels"}, names(`{"issues":["ABC-1"],"labels":true}`))
	require.Equal(t, []string{"jira_editable_fields", "jira_edit_fields"}, names(`{"issues":["ABC-1"],"fields":["Notes"]}`))
}

func TestWriteComment(t *testing.T) {
	e := toolEnv(t)
	tools := writeTools(t, e, `{"issues":["ABC-1"],"comment":true}`)
	log := &core.EffectLog{}
	ctx := core.WithEffectLog(context.Background(), log)

	_, err := tools["jira_add_comment"].Call(ctx, json.RawMessage(`{"key":"ABC-2","text":"hi"}`))
	require.Error(t, err)
	require.Empty(t, log.Effects())
	is, _ := e.fj.Issue("ABC-2")
	require.Empty(t, is.Comments)

	_, err = tools["jira_add_comment"].Call(ctx, json.RawMessage(`{"key":"ABC-1","text":"hi"}`))
	require.NoError(t, err)
	is, _ = e.fj.Issue("ABC-1")
	require.Len(t, is.Comments, 1)
	comments, _, err := e.c.Comments(ctx, "", "ABC-1", 0, 10)
	require.NoError(t, err)
	require.True(t, comments[0].Orc)
	require.Equal(t, []core.Effect{{Kind: core.EffectKindIssue, Label: "Comment added to jira:ABC-1"}}, log.Effects())
}

func TestWriteLabels(t *testing.T) {
	e := toolEnv(t)
	tools := writeTools(t, e, `{"issues":["ABC-1"],"labels":true}`)
	log := &core.EffectLog{}
	ctx := core.WithEffectLog(context.Background(), log)
	call := tools["jira_update_labels"].Call

	for _, a := range []string{
		`{"key":"ABC-1","add":["orc:x"]}`, `{"key":"ABC-1","remove":["ORC:x"]}`, `{"key":"ABC-2","add":["a"]}`, `{"key":"ABC-1"}`,
	} {
		_, err := call(ctx, json.RawMessage(a))
		require.Error(t, err, a)
	}
	require.Zero(t, e.fj.Updates())
	_, err := call(ctx, json.RawMessage(`{"key":"ABC-1","add":["new"],"remove":["keep"]}`))
	require.NoError(t, err)
	is, _ := e.fj.Issue("ABC-1")
	require.Equal(t, []string{"new"}, is.Labels)
	require.Len(t, log.Effects(), 1)
}

func TestWriteFields(t *testing.T) {
	e := toolEnv(t)
	tools := writeTools(t, e, `{"issues":["ABC-1"],"fields":["Notes","summary"]}`)
	log := &core.EffectLog{}
	ctx := core.WithEffectLog(context.Background(), log)

	out, err := tools["jira_editable_fields"].Call(ctx, json.RawMessage(`{"key":"ABC-1"}`))
	require.NoError(t, err)
	var listed []jira.EditableField
	require.NoError(t, json.Unmarshal([]byte(out), &listed))
	require.Len(t, listed, 2)
	require.Equal(t, "customfield_1", listed[0].ID)
	require.Equal(t, "summary", listed[1].ID)
	_, err = tools["jira_editable_fields"].Call(ctx, json.RawMessage(`{"key":"ABC-2"}`))
	require.Error(t, err)

	edit := tools["jira_edit_fields"].Call
	_, err = edit(ctx, json.RawMessage(`{"key":"ABC-1","fields":{"priority":{"name":"High"}}}`))
	require.Error(t, err)
	_, err = edit(ctx, json.RawMessage(`{"key":"ABC-2","fields":{"summary":"x"}}`))
	require.Error(t, err)
	require.Zero(t, e.fj.Updates())
	require.Empty(t, log.Effects())

	_, err = edit(ctx, json.RawMessage(`{"key":"ABC-1","fields":{"Notes":"text","summary":"S"}}`))
	require.NoError(t, err)
	require.Equal(t, 1, e.fj.Updates())
	require.Equal(t, []core.Effect{{Kind: core.EffectKindIssue, Label: "Fields edited on jira:ABC-1"}}, log.Effects())
}

func TestWriteFieldsNoneEditable(t *testing.T) {
	e := toolEnv(t)
	tools := writeTools(t, e, `{"issues":["ABC-1"],"fields":["Nope"]}`)
	_, err := tools["jira_edit_fields"].Call(context.Background(), json.RawMessage(`{"key":"ABC-1","fields":{"summary":"x"}}`))
	require.Error(t, err)
	require.Zero(t, e.fj.Updates())
}
