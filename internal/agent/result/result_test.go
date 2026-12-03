package result_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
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

// collector returns a collector of the binary /bin/orc.
func collector() *result.Collector { return result.NewCollector("/bin/orc", nil) }

// listen returns a loopback listener (a sandbox service) and its address.
func listen(t *testing.T) (net.Listener, string) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = lis.Close() })
	return lis, lis.Addr().String()
}

// mcpClient runs ServeMCP of srv (as the agent would start it) over an
// in-memory pipe and returns an MCP client.
func mcpClient(t *testing.T, srv core.MCPServer) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	server, clientConn := net.Pipe()
	go func() { _ = result.ServeMCP(ctx, server, server, srv.Args[2], srv.Args[4], srv.Env[result.KeyEnv]) }()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "t"}, nil).Connect(ctx, &mcp.IOTransport{Reader: clientConn, Writer: clientConn}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cs.Close(); cancel() })
	return cs
}

func TestSubmitThroughMCP(t *testing.T) {
	ctx := context.Background()
	c := collector()
	lis, addr := listen(t)
	srv, err := c.Expect(ctx, "job/1", core.ResultContract{Verdicts: []string{"approve", "changes"},
		ResultSchema: json.RawMessage(`{"type":"object","properties":{"count":{"type":"integer"}},"required":["count"]}`)}, lis, addr)
	require.NoError(t, err)
	key := srv.Env[result.KeyEnv]
	require.Len(t, key, 64)
	require.Equal(t, core.MCPServer{Name: "orc", Command: "/bin/orc", Args: []string{"mcp-result", "--job", "job/1", "--addr", addr},
		Env: map[string]string{result.KeyEnv: key}}, srv)
	_, ok := c.Take("job/1")
	require.False(t, ok)

	cs := mcpClient(t, srv)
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
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: result.ToolName, Arguments: tt.args})
		require.NoError(t, err, tt.name)
		text := res.Content[0].(*mcp.TextContent).Text
		if tt.wantErr != "" {
			require.True(t, res.IsError, tt.name)
			require.Contains(t, text, tt.wantErr, tt.name)
			continue
		}
		require.False(t, res.IsError, "%s: %s", tt.name, text)
		require.Equal(t, "ok", text)
	}
	got, ok := c.Take("job/1")
	require.True(t, ok)
	require.Equal(t, core.AgentResult{Verdict: "approve", Summary: "second", Fields: map[string]any{"count": 2.0}}, got)
	c.Forget("job/1")
	_, ok = c.Take("job/1")
	require.False(t, ok)
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: result.ToolName, Arguments: map[string]any{"summary": "late"}})
	require.NoError(t, err)
	require.True(t, res.IsError, "a forgotten job rejects results")
	_, err = net.Dial("tcp", addr) //nolint:noctx // test
	require.Error(t, err, "Forget stops serving the job")
}

func TestVerdictWithoutVerdictsRejected(t *testing.T) {
	ctx := context.Background()
	c := collector()
	lis, addr := listen(t)
	srv, err := c.Expect(ctx, "job/2", core.ResultContract{}, lis, addr)
	require.NoError(t, err)
	cs := mcpClient(t, srv)
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: result.ToolName, Arguments: map[string]any{"summary": "s", "verdict": "clear"}})
	require.NoError(t, err)
	require.True(t, res.IsError, "a verdict left over from a continued session is a validation error")
	require.Contains(t, res.Content[0].(*mcp.TextContent).Text, "verdict")
	_, ok := c.Take("job/2")
	require.False(t, ok)
}

func TestServeMCPErrors(t *testing.T) {
	ctx := context.Background()
	c := collector()
	lis, addr := listen(t)
	srv, err := c.Expect(ctx, "j", core.ResultContract{}, lis, addr)
	require.NoError(t, err)
	server, _ := net.Pipe()
	err = result.ServeMCP(ctx, server, server, "j", addr, "wrong")
	require.ErrorContains(t, err, "wrong job or key")
	err = result.ServeMCP(ctx, server, server, "other", addr, srv.Env[result.KeyEnv])
	require.ErrorContains(t, err, "wrong job or key", "a job's listener serves that job only")
	_, err = collector().Expect(ctx, "j", core.ResultContract{ResultSchema: json.RawMessage(`{"properties":{"n":{"type":12}}}`)}, lis, addr)
	require.Error(t, err)
}

func TestDialError(t *testing.T) {
	lis, addr := listen(t)
	require.NoError(t, lis.Close())
	server, _ := net.Pipe()
	err := result.ServeMCP(context.Background(), server, server, "j", addr, "k")
	require.ErrorContains(t, err, "dial")
}

func TestProtocolErrors(t *testing.T) {
	lis, addr := listen(t)
	_, err := collector().Expect(context.Background(), "x", core.ResultContract{}, lis, addr)
	require.NoError(t, err)
	conn, err := net.Dial("tcp", addr) //nolint:noctx // test
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	dec := json.NewDecoder(conn)
	for _, line := range []string{"not json\n", `{"op":"other","job":"x"}` + "\n"} {
		_, err := conn.Write([]byte(line))
		require.NoError(t, err)
		var resp map[string]any
		require.NoError(t, dec.Decode(&resp))
		require.NotEmpty(t, resp["error"])
	}
}

// TestSendToWorkflowThroughMCP: a chat job offers send_to_workflow only;
// its calls reach the send function, whose answer or error the agent reads.
func TestSendToWorkflowThroughMCP(t *testing.T) {
	ctx := context.Background()
	c := collector()
	lis, addr := listen(t)
	var sent []string
	srv, err := c.ExpectChat(ctx, "chat/c/1", func(_ context.Context, text string) (string, error) {
		if text == "refuse" {
			return "", errors.New("the workflow does not accept feedback right now")
		}
		sent = append(sent, text)
		return "sent to the workflow", nil
	}, lis, addr)
	require.NoError(t, err)
	require.Equal(t, []string{"mcp-result", "--job", "chat/c/1", "--addr", addr}, srv.Args)

	cs := mcpClient(t, srv)
	tools, err := cs.ListTools(ctx, nil)
	require.NoError(t, err)
	require.Len(t, tools.Tools, 1)
	require.Equal(t, result.SendToolName, tools.Tools[0].Name)
	require.Contains(t, tools.Tools[0].Description, "explicitly confirmed", "the agent must get the user's OK first")

	call := func(args map[string]any) (string, bool) {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: result.SendToolName, Arguments: args})
		require.NoError(t, err)
		return res.Content[0].(*mcp.TextContent).Text, res.IsError
	}
	text, isErr := call(map[string]any{"text": "add X to the plan"})
	require.False(t, isErr, text)
	require.Equal(t, "sent to the workflow", text)
	text, isErr = call(map[string]any{"text": "refuse"})
	require.True(t, isErr)
	require.Contains(t, text, "does not accept feedback")
	require.Equal(t, []string{"add X to the plan"}, sent)

	// the chat job takes no submit_result; a result job takes no send
	lis2, addr2 := listen(t)
	srv2, err := c.Expect(ctx, "job/2", core.ResultContract{}, lis2, addr2)
	require.NoError(t, err)
	raw := func(addr, line string) {
		t.Helper()
		conn, err := net.Dial("tcp", addr) //nolint:noctx // test
		require.NoError(t, err)
		defer func() { _ = conn.Close() }()
		_, err = conn.Write([]byte(line + "\n"))
		require.NoError(t, err)
		var resp map[string]any
		require.NoError(t, json.NewDecoder(conn).Decode(&resp))
		require.NotEmpty(t, resp["error"], line)
	}
	chatKey, jobKey := srv.Env[result.KeyEnv], srv2.Env[result.KeyEnv]
	raw(addr, `{"op":"submit","job":"chat/c/1","key":"`+chatKey+`","args":{"summary":"x"}}`)
	raw(addr2, `{"op":"send","job":"job/2","key":"`+jobKey+`","args":{"text":"x"}}`)
	raw(addr, `{"op":"send","job":"chat/c/1","key":"`+chatKey+`","args":{"text":"  "}}`)
	raw(addr, `{"op":"send","job":"chat/c/1","key":"`+jobKey+`","args":{"text":"x"}}`)
}
