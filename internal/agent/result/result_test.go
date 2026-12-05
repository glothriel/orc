package result_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"orc/internal/agent/result"
	"orc/internal/core"
)

func TestContract(t *testing.T) {
	c, err := result.NewContract()
	require.NoError(t, err)
	text, err := c.Render([]string{"approve", "changes"})
	require.NoError(t, err)
	require.Contains(t, text, "Allowed values of `verdict`: approve, changes.")
	text, err = c.Render(nil)
	require.NoError(t, err)
	require.NotContains(t, text, "Allowed values")
	require.Contains(t, text, "Do not end your turn without calling `submit_result`.")
}

func TestInputSchema(t *testing.T) {
	s, err := result.InputSchema(core.ResultContract{Verdicts: []string{"a"}, ResultSchema: json.RawMessage(`{"properties":{"n":{"type":"integer"}},"required":["n"],"$defs":{"x":{}}}`)})
	require.NoError(t, err)
	require.Equal(t, []any{"summary", "verdict", "n"}, s["required"])
	require.Contains(t, s["properties"], "n")
	require.Contains(t, s, "$defs")
	require.Equal(t, false, s["additionalProperties"])
	_, err = result.InputSchema(core.ResultContract{ResultSchema: json.RawMessage(`[`)})
	require.Error(t, err)
	_, err = result.InputSchema(core.ResultContract{ResultSchema: json.RawMessage(`{"properties":{"prompt":{},"error":{}}}`)})
	require.ErrorContains(t, err, "result schema declares fields set by orc: prompt, error")
}

// mcpClient connects to the collector's MCP server as a command granted
// job would.
func mcpClient(t *testing.T, c *result.Collector, job string) *mcp.ClientSession {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.ServeSandbox(w, r, core.SandboxAccess{Job: job})
	}))
	t.Cleanup(srv.Close)
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "t"}, nil).Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: srv.URL}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// call calls a tool and returns its text and whether it is an error.
func call(t *testing.T, cs *mcp.ClientSession, tool string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	require.NoError(t, err)
	return res.Content[0].(*mcp.TextContent).Text, res.IsError
}

func TestSubmitThroughMCP(t *testing.T) {
	ctx := context.Background()
	c := result.NewCollector(nil)
	require.NoError(t, c.Expect(ctx, "job/1", core.ResultContract{Verdicts: []string{"approve", "changes"},
		ResultSchema: json.RawMessage(`{"type":"object","properties":{"count":{"type":"integer"}},"required":["count"]}`)}))
	_, ok := c.Take("job/1")
	require.False(t, ok)

	cs := mcpClient(t, c, "job/1")
	tools, err := cs.ListTools(ctx, nil)
	require.NoError(t, err)
	require.Len(t, tools.Tools, 1)
	require.Equal(t, result.ToolName, tools.Tools[0].Name)

	tests := []struct {
		name    string
		args    map[string]any
		wantErr string
	}{
		{"missing summary", map[string]any{"verdict": "approve", "count": 1}, "summary"},
		{"bad verdict", map[string]any{"summary": "s", "verdict": "maybe", "count": 1}, "verdict"},
		{"bad field", map[string]any{"summary": "s", "verdict": "approve", "count": "x"}, "count"},
		{"ok", map[string]any{"summary": "first", "verdict": "changes", "count": 1}, ""},
		{"undeclared field", map[string]any{"summary": "s", "verdict": "approve", "count": 1, "extra": true}, "extra"},
		{"last valid wins", map[string]any{"summary": "second", "verdict": "approve", "count": 2}, ""},
		{"invalid after valid keeps valid", map[string]any{"summary": 1}, "summary"},
	}
	for _, tt := range tests {
		text, isErr := call(t, cs, result.ToolName, tt.args)
		if tt.wantErr != "" {
			require.True(t, isErr, tt.name)
			require.Contains(t, text, tt.wantErr, tt.name)
			continue
		}
		require.False(t, isErr, "%s: %s", tt.name, text)
		require.Equal(t, "ok", text)
	}
	got, ok := c.Take("job/1")
	require.True(t, ok)
	require.Equal(t, core.AgentResult{Verdict: "approve", Summary: "second", Fields: map[string]any{"count": 2.0}}, got)
	c.Forget("job/1")
	_, ok = c.Take("job/1")
	require.False(t, ok)
	_, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: result.ToolName, Arguments: map[string]any{"summary": "late"}})
	require.ErrorContains(t, err, "Not Found", "a forgotten job is not served")
}

func TestVerdictWithoutVerdictsRejected(t *testing.T) {
	ctx := context.Background()
	c := result.NewCollector(nil)
	require.NoError(t, c.Expect(ctx, "job/2", core.ResultContract{}))
	text, isErr := call(t, mcpClient(t, c, "job/2"), result.ToolName, map[string]any{"summary": "s", "verdict": "clear"})
	require.True(t, isErr, "a verdict left over from a continued session is a validation error")
	require.Contains(t, text, "verdict")
	_, ok := c.Take("job/2")
	require.False(t, ok)
}

// TestJobsApart: a grant reaches only its own job; no job, no tools.
func TestJobsApart(t *testing.T) {
	ctx := context.Background()
	c := result.NewCollector(nil)
	require.NoError(t, c.Expect(ctx, "a", core.ResultContract{}))
	require.NoError(t, c.Expect(ctx, "b", core.ResultContract{}))
	_, isErr := call(t, mcpClient(t, c, "a"), result.ToolName, map[string]any{"summary": "from a"})
	require.False(t, isErr)
	_, ok := c.Take("b")
	require.False(t, ok)
	for _, job := range []string{"", "other"} {
		rec := httptest.NewRecorder()
		c.ServeSandbox(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{}")), core.SandboxAccess{Job: job})
		require.Equal(t, http.StatusNotFound, rec.Code)
	}
	require.Error(t, result.NewCollector(nil).Expect(ctx, "j", core.ResultContract{ResultSchema: json.RawMessage(`{"properties":{"n":{"type":12}}}`)}))
}

// TestSendToWorkflowThroughMCP: a chat job offers send_to_workflow only;
// its calls reach the send function, whose answer or error the agent reads.
func TestSendToWorkflowThroughMCP(t *testing.T) {
	ctx := context.Background()
	c := result.NewCollector(nil)
	var sent []string
	require.NoError(t, c.ExpectChat(ctx, "chat/c/1", func(_ context.Context, text string) (string, error) {
		if text == "refuse" {
			return "", errors.New("the workflow does not accept feedback right now")
		}
		sent = append(sent, text)
		return "sent to the workflow", nil
	}))

	cs := mcpClient(t, c, "chat/c/1")
	tools, err := cs.ListTools(ctx, nil)
	require.NoError(t, err)
	require.Len(t, tools.Tools, 1)
	require.Equal(t, result.SendToolName, tools.Tools[0].Name)
	require.Contains(t, tools.Tools[0].Description, "explicitly confirmed", "the agent must get the user's OK first")

	text, isErr := call(t, cs, result.SendToolName, map[string]any{"text": "add X to the plan"})
	require.False(t, isErr, text)
	require.Equal(t, "sent to the workflow", text)
	text, isErr = call(t, cs, result.SendToolName, map[string]any{"text": "refuse"})
	require.True(t, isErr)
	require.Contains(t, text, "does not accept feedback")
	text, isErr = call(t, cs, result.SendToolName, map[string]any{"text": "  "})
	require.True(t, isErr)
	require.Contains(t, text, "approved feedback")
	require.Equal(t, []string{"add X to the plan"}, sent)

	// the chat job takes no submit_result; a result job takes no send
	_, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: result.ToolName, Arguments: map[string]any{"summary": "x"}})
	require.Error(t, err)
	require.NoError(t, c.Expect(ctx, "job/2", core.ResultContract{}))
	_, err = mcpClient(t, c, "job/2").CallTool(ctx, &mcp.CallToolParams{Name: result.SendToolName, Arguments: map[string]any{"text": "x"}})
	require.Error(t, err)
}

func fakeTool(name string) core.CapabilityTool {
	return core.CapabilityTool{Name: name, Description: "d", InputSchema: json.RawMessage(`{"type":"object","properties":{"x":{"type":"string"}}}`),
		Call: func(_ context.Context, args json.RawMessage) (string, error) {
			if strings.Contains(string(args), "boom") {
				return "", errors.New("it broke")
			}
			return "got " + string(args), nil
		}}
}

func TestCapabilityTools(t *testing.T) {
	ctx := context.Background()
	c := result.NewCollector(nil)
	require.NoError(t, c.Expect(ctx, "a", core.ResultContract{Tools: []core.CapabilityTool{fakeTool("fake")}}))
	require.NoError(t, c.Expect(ctx, "b", core.ResultContract{}))

	cs := mcpClient(t, c, "a")
	tools, err := cs.ListTools(ctx, nil)
	require.NoError(t, err)
	var names []string
	for _, tl := range tools.Tools {
		names = append(names, tl.Name)
	}
	require.ElementsMatch(t, []string{"submit_result", "fake"}, names)
	text, isErr := call(t, cs, "fake", map[string]any{"x": "1"})
	require.False(t, isErr)
	require.Equal(t, `got {"x":"1"}`, text)
	text, isErr = call(t, cs, "fake", map[string]any{"x": "boom"})
	require.True(t, isErr)
	require.Equal(t, "it broke", text)

	other, err := mcpClient(t, c, "b").ListTools(ctx, nil)
	require.NoError(t, err)
	require.Len(t, other.Tools, 1, "another job's grant does not see the tool")
}

func TestCapabilityToolClash(t *testing.T) {
	c := result.NewCollector(nil)
	err := c.Expect(context.Background(), "a", core.ResultContract{Tools: []core.CapabilityTool{fakeTool("submit_result")}})
	require.ErrorIs(t, err, core.ErrInvalidTools)
	err = c.Expect(context.Background(), "a", core.ResultContract{Tools: []core.CapabilityTool{fakeTool("x"), fakeTool("x")}})
	require.ErrorIs(t, err, core.ErrInvalidTools)
}
