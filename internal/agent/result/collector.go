package result

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync"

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
	// key authenticates the job's MCP server; lis is where it is served
	key string
	lis net.Listener
}

// KeyEnv is the environment variable of orc mcp-result holding the job's
// key.
const KeyEnv = "ORC_RESULT_KEY"

// Collector receives submit_result (or send_to_workflow) calls from orc
// mcp-result processes (core.ResultCollector). Each job is served on a
// listener of its own, the agent's sandbox's "orc" service, and only
// with the job's key: a fresh random secret in the MCP server's
// environment.
type Collector struct {
	command string
	logger  *slog.Logger
	mu      sync.Mutex
	jobs    map[string]*expectation
}

var _ core.ResultCollector = (*Collector)(nil)

// NewCollector returns a collector; command is the orc binary started as
// the MCP server, as the agent's sandbox sees it.
func NewCollector(command string, logger *slog.Logger) *Collector {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Collector{command: command, logger: logger, jobs: map[string]*expectation{}}
}

// Expect registers the contract of a job, serves it on lis until Forget
// and returns the MCP server to hand to the agent, which reaches lis at
// addr.
func (c *Collector) Expect(_ context.Context, jobID string, contract core.ResultContract, lis net.Listener, addr string) (core.MCPServer, error) {
	schema, err := InputSchema(contract)
	if err != nil {
		return core.MCPServer{}, err
	}
	b, err := json.Marshal(schema)
	if err != nil {
		return core.MCPServer{}, fmt.Errorf("input schema: %w", err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
	if err != nil {
		return core.MCPServer{}, fmt.Errorf("input schema: %w", err)
	}
	comp := jsonschema.NewCompiler()
	if err := comp.AddResource("mem:///submit_result.json", doc); err != nil {
		return core.MCPServer{}, fmt.Errorf("input schema: %w", err)
	}
	valid, err := comp.Compile("mem:///submit_result.json")
	if err != nil {
		return core.MCPServer{}, fmt.Errorf("input schema: %w", err)
	}
	return c.expect(jobID, &expectation{schema: schema, valid: valid}, lis, addr)
}

// ExpectChat registers a side chat job: its MCP server offers
// send_to_workflow, whose calls go to send. It is served on lis as
// Expect's.
func (c *Collector) ExpectChat(_ context.Context, jobID string, send SendFunc, lis net.Listener, addr string) (core.MCPServer, error) {
	return c.expect(jobID, &expectation{schema: SendInputSchema(), send: send}, lis, addr)
}

func (c *Collector) expect(jobID string, e *expectation, lis net.Listener, addr string) (core.MCPServer, error) {
	key, err := newKey()
	if err != nil {
		return core.MCPServer{}, err
	}
	e.key, e.lis = key, lis
	c.mu.Lock()
	if old, ok := c.jobs[jobID]; ok {
		_ = old.lis.Close()
	}
	c.jobs[jobID] = e
	c.mu.Unlock()
	go c.serve(jobID, e)
	return core.MCPServer{Name: "orc", Command: c.command, Args: []string{"mcp-result", "--job", jobID, "--addr", addr},
		Env: map[string]string{KeyEnv: key}}, nil
}

func newKey() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("result key: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// serve accepts the connections of one job until its listener closes.
func (c *Collector) serve(jobID string, e *expectation) {
	for {
		conn, err := e.lis.Accept()
		if err != nil {
			return
		}
		go c.handle(jobID, e, conn)
	}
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

// Forget drops a job and stops serving it.
func (c *Collector) Forget(jobID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.jobs[jobID]; ok {
		_ = e.lis.Close()
		delete(c.jobs, jobID)
	}
}

// request and response are the JSON lines of the protocol.
type request struct {
	Op   string          `json:"op"`
	Job  string          `json:"job"`
	Key  string          `json:"key"`
	Args json.RawMessage `json:"args,omitempty"`
}

type response struct {
	Schema map[string]any `json:"schema,omitempty"`
	// Tool is the tool of the job: submit_result ("") or send_to_workflow.
	Tool    string `json:"tool,omitempty"`
	Message string `json:"message,omitempty"`
	Error   string `json:"error,omitempty"`
}

// handle serves one connection to the job's listener: only that job,
// only with its key.
func (c *Collector) handle(jobID string, e *expectation, conn net.Conn) {
	defer func() { _ = conn.Close() }()
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	enc := json.NewEncoder(conn)
	for sc.Scan() {
		var req request
		var resp response
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			resp.Error = "bad request: " + err.Error()
		} else if req.Job != jobID || subtle.ConstantTimeCompare([]byte(req.Key), []byte(e.key)) != 1 {
			resp.Error = "wrong job or key"
		} else {
			resp = c.call(req)
		}
		if err := enc.Encode(resp); err != nil {
			c.logger.Warn("result collector write", "error", err)
			return
		}
	}
}

func (c *Collector) call(req request) response {
	c.mu.Lock()
	e, ok := c.jobs[req.Job]
	if !ok {
		c.mu.Unlock()
		return response{Error: fmt.Sprintf("job %s is not expecting a result", req.Job)}
	}
	if req.Op == "send" {
		send := e.send
		c.mu.Unlock()
		return serveSend(send, req.Args)
	}
	defer c.mu.Unlock()
	switch req.Op {
	case "schema":
		if e.send != nil {
			return response{Schema: e.schema, Tool: SendToolName}
		}
		return response{Schema: e.schema}
	case "submit":
		if e.send != nil {
			return response{Error: "this chat has no submit_result"}
		}
		res, err := validate(e.valid, req.Args)
		if err != nil {
			return response{Error: err.Error()}
		}
		e.last = &res
		return response{}
	default:
		return response{Error: fmt.Sprintf("unknown op %q", req.Op)}
	}
}

// serveSend runs send_to_workflow outside the collector's lock (it waits
// for the control plane).
func serveSend(send SendFunc, args json.RawMessage) response {
	if send == nil {
		return response{Error: "this job has no " + SendToolName}
	}
	var in struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(args, &in); err != nil || strings.TrimSpace(in.Text) == "" {
		return response{Error: "expected {\"text\": \"...\"} with the approved feedback"}
	}
	msg, err := send(context.Background(), in.Text)
	if err != nil {
		return response{Error: err.Error()}
	}
	return response{Message: msg}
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
