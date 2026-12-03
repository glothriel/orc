package result

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// errCollector means the collector rejected a request.
var errCollector = errors.New("result collector")

// collectorClient is one connection of orc mcp-result to the collector.
type collectorClient struct {
	key  string
	mu   sync.Mutex
	conn net.Conn
	sc   *bufio.Scanner
}

func dial(ctx context.Context, addr, key string) (*collectorClient, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", addr, err)
	}
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	return &collectorClient{key: key, conn: conn, sc: sc}, nil
}

func (s *collectorClient) call(req request) (response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	req.Key = s.key
	b, err := json.Marshal(req)
	if err != nil {
		return response{}, fmt.Errorf("encode: %w", err)
	}
	if _, err := s.conn.Write(append(b, '\n')); err != nil {
		return response{}, fmt.Errorf("write: %w", err)
	}
	if !s.sc.Scan() {
		return response{}, fmt.Errorf("read: %w", io.ErrUnexpectedEOF)
	}
	var resp response
	if err := json.Unmarshal(s.sc.Bytes(), &resp); err != nil {
		return response{}, fmt.Errorf("decode: %w", err)
	}
	return resp, nil
}

// ServeMCP is orc mcp-result: a stdio MCP server with one tool,
// submit_result, whose calls are validated by the collector of the job
// at addr (authenticated with key), or send_to_workflow for a side chat
// job.
func ServeMCP(ctx context.Context, in io.ReadCloser, out io.WriteCloser, jobID, addr, key string) error {
	sock, err := dial(ctx, addr, key)
	if err != nil {
		return err
	}
	defer func() { _ = sock.conn.Close() }()
	resp, err := sock.call(request{Op: "schema", Job: jobID})
	if err != nil {
		return err
	}
	if resp.Error != "" {
		return fmt.Errorf("%w: %s", errCollector, resp.Error)
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "orc", Version: "v1"}, nil)
	if resp.Tool == SendToolName {
		server.AddTool(&mcp.Tool{Name: SendToolName, Description: SendToolDescription, InputSchema: resp.Schema},
			func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				r, err := sock.call(request{Op: "send", Job: jobID, Args: req.Params.Arguments})
				if err != nil {
					return nil, err
				}
				if r.Error != "" {
					return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: r.Error}}}, nil
				}
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: r.Message}}}, nil
			})
		return runMCP(ctx, server, in, out)
	}
	server.AddTool(&mcp.Tool{
		Name:        ToolName,
		Description: "Submit your final result. Call it exactly once when you have finished; if it returns an error, fix the input and call it again.",
		InputSchema: resp.Schema,
	}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		r, err := sock.call(request{Op: "submit", Job: jobID, Args: req.Params.Arguments})
		if err != nil {
			return nil, err
		}
		if r.Error != "" {
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: r.Error}}}, nil
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
	})
	return runMCP(ctx, server, in, out)
}

func runMCP(ctx context.Context, server *mcp.Server, in io.ReadCloser, out io.WriteCloser) error {
	if err := server.Run(ctx, &mcp.IOTransport{Reader: in, Writer: out}); err != nil && !errors.Is(err, io.EOF) && ctx.Err() == nil {
		return fmt.Errorf("mcp server: %w", err)
	}
	return nil
}
