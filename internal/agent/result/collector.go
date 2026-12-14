package result

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"orc/internal/core"
)

// ToolName is the name of the MCP tool agents call with their result.
const ToolName = "submit_result"

// SendToolName is the MCP tool of a side chat that sends feedback to the
// chat's workflow.
const SendToolName = core.SendToWorkflowTool

// SendToolDescription is what the chat agent reads about send_to_workflow.
const SendToolDescription = "Send feedback to the running workflow this chat belongs to: the workflow " +
	"(for example the next planning round) receives the text and acts on it. Only call it after the " +
	"user explicitly confirmed in this chat that you should send it, and after you showed them the exact " +
	"text: propose the text, ask for an OK, and send exactly what they approved. Never send on your own " +
	"initiative. If it returns an error (for example the workflow does not accept feedback right now), " +
	"tell the user."

// SendInputSchema is the input of send_to_workflow.
func SendInputSchema() map[string]any {
	return map[string]any{"type": "object", "additionalProperties": false, "required": []any{"text"},
		"properties": map[string]any{"text": map[string]any{"type": "string", "minLength": 1,
			"description": "The feedback for the workflow, exactly as the user approved it."}}}
}

// SendFunc sends a chat's feedback to its workflow; the message (or the
// error) is what the agent reads.
type SendFunc = func(ctx context.Context, text string) (string, error)

// InputSchema builds the submit_result input schema from a contract:
// summary (required), verdict (enum, required when there are verdicts)
// and the properties of the result schema. Nothing else is accepted
// (additionalProperties: false), so a stray field, e.g. a verdict left
// over from a continued session, is a validation error the agent fixes.
func InputSchema(c core.ResultContract) (map[string]any, error) {
	props := map[string]any{"summary": map[string]any{"type": "string", "description": "Short summary of what you did and found."}}
	required := []any{"summary"}
	if len(c.Verdicts) > 0 {
		enum := make([]any, len(c.Verdicts))
		for i, v := range c.Verdicts {
			enum[i] = v
		}
		props["verdict"] = map[string]any{"type": "string", "enum": enum}
		required = append(required, "verdict")
	}
	schema := map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}
	if len(c.ResultSchema) > 0 && string(c.ResultSchema) != "null" {
		var rs map[string]any
		if err := json.Unmarshal(c.ResultSchema, &rs); err != nil {
			return nil, fmt.Errorf("result schema: %w", err)
		}
		if bad := core.ReservedFieldsIn(rs); len(bad) > 0 {
			return nil, fmt.Errorf("result schema declares fields set by orc: %s", strings.Join(bad, ", "))
		}
		if p, ok := rs["properties"].(map[string]any); ok {
			for k, v := range p {
				props[k] = v
			}
		}
		if r, ok := rs["required"].([]any); ok {
			schema["required"] = append(required, r...)
		}
		if defs, ok := rs["$defs"]; ok {
			schema["$defs"] = defs
		}
	}
	return schema, nil
}

type expectation struct {
	schema map[string]any
	valid  *jsonschema.Schema
	last   *core.AgentResult
	// send is set for a chat job: its tool is send_to_workflow
	send SendFunc
	// tools are the extra tools of the job's capabilities
	tools []core.CapabilityTool
}

// Collector is the tool server (core.ToolServer): an
// MCP server over streamable HTTP whose tools are those of the job the
// request's grant is for, submit_result (core.ResultCollector) or a side
// chat's send_to_workflow. A grant for one job never reaches another's.
type Collector struct {
	mu   sync.Mutex
	jobs map[string]*expectation
	mcp  *mcp.StreamableHTTPHandler
}

var (
	_ core.ResultCollector = (*Collector)(nil)
	_ core.LocalGateway    = (*Collector)(nil)
)

// NewCollector returns a collector.
func NewCollector(logger *slog.Logger) *Collector {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	c := &Collector{jobs: map[string]*expectation{}}
	// stateless: every request stands alone, nothing outlives the job
	c.mcp = mcp.NewStreamableHTTPHandler(c.server, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, Logger: logger})
	return c
}

// Expect registers the contract of a job until Forget.
func (c *Collector) Expect(_ context.Context, jobID string, contract core.ResultContract) error {
	seen := map[string]bool{ToolName: true}
	for _, t := range contract.Tools {
		if t.Name == "" || t.Call == nil {
			return fmt.Errorf("%w: a tool needs a name and a call", core.ErrInvalidTools)
		}
		if seen[t.Name] {
			return fmt.Errorf("%w: tool %q clashes with another tool", core.ErrInvalidTools, t.Name)
		}
		seen[t.Name] = true
	}
	schema, err := InputSchema(contract)
	if err != nil {
		return err
	}
	b, err := json.Marshal(schema)
	if err != nil {
		return fmt.Errorf("input schema: %w", err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
	if err != nil {
		return fmt.Errorf("input schema: %w", err)
	}
	comp := jsonschema.NewCompiler()
	if err := comp.AddResource("mem:///submit_result.json", doc); err != nil {
		return fmt.Errorf("input schema: %w", err)
	}
	valid, err := comp.Compile("mem:///submit_result.json")
	if err != nil {
		return fmt.Errorf("input schema: %w", err)
	}
	c.put(jobID, &expectation{schema: schema, valid: valid, tools: contract.Tools})
	return nil
}

// ExpectChat registers a side chat job until Forget: its tool is
// send_to_workflow, whose calls go to send.
func (c *Collector) ExpectChat(_ context.Context, jobID string, send SendFunc) error {
	c.put(jobID, &expectation{schema: SendInputSchema(), send: send})
	return nil
}

func (c *Collector) put(jobID string, e *expectation) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.jobs[jobID] = e
}

func (c *Collector) job(jobID string) (*expectation, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.jobs[jobID]
	return e, ok
}

// Take returns the last valid result of a job.
func (c *Collector) Take(jobID string) (core.AgentResult, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.jobs[jobID]
	if !ok || e.last == nil {
		return core.AgentResult{}, false
	}
	return *e.last, true
}

// Forget drops a job: its tools answer no more.
func (c *Collector) Forget(jobID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.jobs, jobID)
}

type jobKey struct{}

// ServeSandbox serves the MCP server of the grant's job.
func (c *Collector) ServeSandbox(w http.ResponseWriter, r *http.Request, access core.SandboxAccess) {
	if _, ok := c.job(access.Job); !ok {
		http.Error(w, fmt.Sprintf("orc: no tools for job %q", access.Job), http.StatusNotFound)
		return
	}
	c.mcp.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), jobKey{}, access.Job)))
}

// server builds the MCP server of a request's job.
func (c *Collector) server(r *http.Request) *mcp.Server {
	jobID, _ := r.Context().Value(jobKey{}).(string)
	e, ok := c.job(jobID)
	if !ok {
		return nil
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "orc", Version: "v1"}, nil)
	if e.send != nil {
		server.AddTool(&mcp.Tool{Name: SendToolName, Description: SendToolDescription, InputSchema: e.schema},
			func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return toolResult(c.callSend(ctx, jobID, req.Params.Arguments)), nil
			})
		return server
	}
	server.AddTool(&mcp.Tool{
		Name:        ToolName,
		Description: "Submit your final result. Call it exactly once when you have finished; if it returns an error, fix the input and call it again.",
		InputSchema: e.schema,
	}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if err := c.submit(jobID, req.Params.Arguments); err != nil {
			return toolResult("", err), nil
		}
		return toolResult("ok", nil), nil
	})
	for _, t := range e.tools {
		schema := t.InputSchema
		if len(schema) == 0 {
			schema = json.RawMessage(`{"type":"object"}`)
		}
		server.AddTool(&mcp.Tool{Name: t.Name, Description: t.Description, InputSchema: schema},
			func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return toolResult(t.Call(ctx, req.Params.Arguments)), nil
			})
	}
	return server
}

func toolResult(text string, err error) *mcp.CallToolResult {
	if err != nil {
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}}}
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

// errNotExpected: the job is over (or was never registered).
var errNotExpected = errors.New("not expecting a result")

func (c *Collector) submit(jobID string, args json.RawMessage) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.jobs[jobID]
	if !ok {
		return fmt.Errorf("job %s: %w", jobID, errNotExpected)
	}
	res, err := validate(e.valid, args)
	if err != nil {
		return err
	}
	e.last = &res
	return nil
}

// errBadFeedback: send_to_workflow without text.
var errBadFeedback = errors.New(`expected {"text": "..."} with the approved feedback`)

// callSend runs send_to_workflow outside the collector's lock (it waits
// for the control plane).
func (c *Collector) callSend(ctx context.Context, jobID string, args json.RawMessage) (string, error) {
	e, ok := c.job(jobID)
	if !ok {
		return "", fmt.Errorf("job %s: %w", jobID, errNotExpected)
	}
	var in struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(args, &in); err != nil || strings.TrimSpace(in.Text) == "" {
		return "", errBadFeedback
	}
	return e.send(ctx, in.Text)
}

func validate(schema *jsonschema.Schema, args json.RawMessage) (core.AgentResult, error) {
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(args))
	if err != nil {
		return core.AgentResult{}, fmt.Errorf("invalid JSON: %w", err)
	}
	if err := schema.Validate(inst); err != nil {
		var ve *jsonschema.ValidationError
		if errors.As(err, &ve) {
			return core.AgentResult{}, fmt.Errorf("invalid result: %s", ve.Error())
		}
		return core.AgentResult{}, fmt.Errorf("invalid result: %w", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(args, &fields); err != nil {
		return core.AgentResult{}, fmt.Errorf("invalid result: %w", err)
	}
	res := core.AgentResult{Fields: map[string]any{}}
	res.Summary, _ = fields["summary"].(string)
	res.Verdict, _ = fields["verdict"].(string)
	for k, v := range fields {
		if k != "summary" && k != "verdict" {
			res.Fields[k] = v
		}
	}
	return res, nil
}
