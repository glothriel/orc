package jira_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/integrations/jira"
	"orc/internal/plugin"
)

// fakeTunnel plays the egress: it records the proxy and whether the request
// carried credentials, adds the credentials itself and sends the request to
// the fake Jira.
type fakeTunnel struct {
	base string
	mu   sync.Mutex
	// proxies and auth are per request.
	proxies []string
	auth    []string
}

func (f *fakeTunnel) RoundTrip(ctx context.Context, proxy string, _ core.JobGrant, req *http.Request) (*http.Response, error) {
	f.mu.Lock()
	f.proxies = append(f.proxies, proxy)
	f.auth = append(f.auth, req.Header.Get("Authorization"))
	f.mu.Unlock()
	out := req.Clone(ctx)
	u := *req.URL
	u.Scheme, u.Host = "http", strings.TrimPrefix(f.base, "http://")
	out.URL = &u
	out.RequestURI = ""
	out.Header.Del("Authorization")
	out.SetBasicAuth("me@x", "tok")
	return http.DefaultClient.Do(out)
}

func (f *fakeTunnel) ToolRoundTrip(ctx context.Context, proxy string, req *http.Request) (*http.Response, error) {
	return f.RoundTrip(ctx, proxy, core.JobGrant{}, req)
}

func readTools(t *testing.T, e *env, params string) (map[string]core.MCPTool, *fakeTunnel) {
	t.Helper()
	tun := &fakeTunnel{base: e.fj.Server().URL}
	ep, ok := jira.Plugin().(plugin.WorkerPlugin)
	require.True(t, ok)
	c, err := ep.Tools(tun, yamlDecoder("{}"))
	require.NoError(t, err)
	require.Equal(t, []string{"jira"}, c.Proxies)
	require.Len(t, c.Tools, 2)
	require.Equal(t, "jira.read", c.Tools[0].Name())
	tools, err := c.Tools[0].MCPTools(json.RawMessage(params))
	require.NoError(t, err)
	out := map[string]core.MCPTool{}
	for _, tl := range tools {
		out[tl.Name] = tl
	}
	return out, tun
}

func TestReadToolParams(t *testing.T) {
	ep := jira.Plugin().(plugin.WorkerPlugin)
	c, err := ep.Tools(nil, yamlDecoder("{}"))
	require.NoError(t, err)
	for _, p := range []string{``, `{}`, `{"jql":""}`, `{"jql":"  "}`} {
		_, err := c.Tools[0].MCPTools(json.RawMessage(p))
		require.ErrorContains(t, err, "jql is required", p)
	}
	_, err = c.Tools[0].MCPTools(json.RawMessage(`{"jql":"a = (b"}`))
	require.ErrorContains(t, err, "jql")
	_, err = c.Tools[0].MCPTools(json.RawMessage(`{"jql":"a = b","other":1}`))
	require.Error(t, err)
	_, err = ep.Tools(nil, yamlDecoder("{bogus: 1}"))
	require.Error(t, err)
	tools, err := c.Tools[0].MCPTools(json.RawMessage(`{"jql":"project = ABC"}`))
	require.NoError(t, err)
	require.Len(t, tools, 3)
}

func TestReadTools(t *testing.T) {
	ctx := context.Background()
	e := readEnv(t)
	e.fj.AddComment("ABC-1", "acc1", "hello")
	tools, tun := readTools(t, e, `{"jql":"project = ABC"}`)

	out, err := tools["jira_search"].Call(ctx, json.RawMessage(`{"jql":"labels = bug","order":"updated","fields":["customfield_10001"],"limit":500}`))
	require.NoError(t, err)
	var page core.JiraSearchPage
	require.NoError(t, json.Unmarshal([]byte(out), &page))
	require.Len(t, page.Issues, 1)
	require.Equal(t, "ABC-1", page.Issues[0].Key)

	out, err = tools["jira_search"].Call(ctx, json.RawMessage(`{}`))
	require.NoError(t, err)
	require.NotContains(t, out, "XYZ-1")
	_, err = tools["jira_search"].Call(ctx, json.RawMessage(`{"jql":"a ) OR (b"}`))
	require.Error(t, err)
	_, err = tools["jira_search"].Call(ctx, json.RawMessage(`{"jql":"a = b ORDER BY key"}`))
	require.Error(t, err)
	_, err = tools["jira_search"].Call(ctx, json.RawMessage(`{"order":"nope"}`))
	require.Error(t, err)

	out, err = tools["jira_get_issue"].Call(ctx, json.RawMessage(`{"key":"ABC-1","fields":["Story Points"]}`))
	require.NoError(t, err)
	var d core.JiraIssueDetail
	require.NoError(t, json.Unmarshal([]byte(out), &d))
	require.Equal(t, "First", d.Summary)
	require.EqualValues(t, 5, d.Fields["Story Points"])
	require.NotContains(t, out, "Story Planning")

	_, err = tools["jira_get_issue"].Call(ctx, json.RawMessage(`{"key":"ABC-1","fields":["Nope"]}`))
	require.Error(t, err)

	// out of scope and unknown give the same error
	_, errOut := tools["jira_get_issue"].Call(ctx, json.RawMessage(`{"key":"XYZ-1"}`))
	require.ErrorIs(t, errOut, core.ErrNotFound)
	_, errMissing := tools["jira_get_issue"].Call(ctx, json.RawMessage(`{"key":"ABC-99"}`))
	require.Equal(t, strings.ReplaceAll(errOut.Error(), "XYZ-1", "K"), strings.ReplaceAll(errMissing.Error(), "ABC-99", "K"))

	out, err = tools["jira_get_comments"].Call(ctx, json.RawMessage(`{"key":"ABC-1"}`))
	require.NoError(t, err)
	require.Contains(t, out, `"hello"`)
	require.Contains(t, out, `"total":1`)
	// the shared Client.Comments check refuses an out-of-scope key
	_, err = tools["jira_get_comments"].Call(ctx, json.RawMessage(`{"key":"XYZ-1"}`))
	require.ErrorIs(t, err, core.ErrNotFound)
	_, err = tools["jira_get_comments"].Call(ctx, json.RawMessage(`{"key":"bad"}`))
	require.Error(t, err)
	_, err = tools["jira_get_comments"].Call(ctx, json.RawMessage(`{"key":"ABC-1","x":1}`))
	require.Error(t, err)

	// every request went through the tunnel to the proxy jira, with no credentials
	require.NotEmpty(t, tun.proxies)
	for i := range tun.proxies {
		require.Equal(t, "jira", tun.proxies[i])
		require.Empty(t, tun.auth[i])
	}
}

func TestReadToolsCapAnswer(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.fj.AddIssue("ABC-1", "To Do")
	e.fj.SetText("ABC-1", "Big", strings.Repeat("x", 300<<10))
	tools, _ := readTools(t, e, `{"jql":"project = ABC"}`)
	out, err := tools["jira_get_issue"].Call(ctx, json.RawMessage(`{"key":"ABC-1"}`))
	require.NoError(t, err)
	require.LessOrEqual(t, len(out), jira.MaxAnswerBytes)
	require.True(t, strings.HasSuffix(out, "[truncated]"))
}

func TestTunnelClientNoTunnel(t *testing.T) {
	ep := jira.Plugin().(plugin.WorkerPlugin)
	c, err := ep.Tools(nil, yamlDecoder("{}"))
	require.NoError(t, err)
	tools, err := c.Tools[0].MCPTools(json.RawMessage(`{"jql":"project = ABC"}`))
	require.NoError(t, err)
	_, err = tools[0].Call(context.Background(), json.RawMessage(`{}`))
	require.ErrorContains(t, err, "no egress tunnel")
}
