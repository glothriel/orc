// Command fakeagent is an ACP agent over stdio driven by a scenario file,
// used by tests, the demo and orc dev without a real agent.
//
// Usage: fakeagent --scenario scenario.json
//
// For each prompt the first rule whose regular expression matches the
// prompt text (and that has uses left) runs its actions: message,
// write_file, run, permission, submit (submit_result through the MCP
// server handed to the session), send (send_to_workflow of a chat),
// history (says every earlier prompt the session remembers), hang, exit.
// A rule without submit ends the turn without a result. Rule use counts,
// sessions and forks are kept in a state file next to the scenario, so
// they survive agent restarts and session/load and session/fork work
// across processes. load_session also advertises session/fork: a fork
// remembers the prompts of its source up to the fork.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"

	acp "github.com/coder/acp-go-sdk"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Scenario is the scenario file.
type Scenario struct {
	// LoadSession advertises the loadSession capability.
	LoadSession bool `json:"load_session"`
	// ModelOptions, when set, makes every session advertise a config
	// option of category model with these choices; the value set through
	// session/set_config_option is kept in the state.
	ModelOptions []ModelChoice `json:"model_options,omitempty"`
	Rules        []Rule        `json:"rules"`
}

// ModelChoice is a choice of the model option; with Group it is listed
// in a group of that name.
type ModelChoice struct {
	Value string `json:"value"`
	Group string `json:"group,omitempty"`
}

// ModelSet is a recorded session/set_config_option of the model.
type ModelSet struct {
	Session string `json:"session"`
	Value   string `json:"value"`
}

// configOptions returns the session config options the scenario offers.
func (sc Scenario) configOptions() []acp.SessionConfigOption {
	if len(sc.ModelOptions) == 0 {
		return nil
	}
	var ungrouped acp.SessionConfigSelectOptionsUngrouped
	var grouped acp.SessionConfigSelectOptionsGrouped
	idx := map[string]int{}
	for _, c := range sc.ModelOptions {
		opt := acp.SessionConfigSelectOption{Name: c.Value, Value: acp.SessionConfigValueId(c.Value)}
		if c.Group == "" {
			ungrouped = append(ungrouped, opt)
			continue
		}
		i, ok := idx[c.Group]
		if !ok {
			i = len(grouped)
			idx[c.Group] = i
			grouped = append(grouped, acp.SessionConfigSelectGroup{Group: acp.SessionConfigGroupId(c.Group), Name: c.Group})
		}
		grouped[i].Options = append(grouped[i].Options, opt)
	}
	opts := acp.SessionConfigSelectOptions{}
	if len(grouped) > 0 {
		opts.Grouped = &grouped
		if len(ungrouped) > 0 {
			// the protocol has either form: ungrouped choices get a group
			grouped = append(grouped, acp.SessionConfigSelectGroup{Group: "other", Name: "other", Options: ungrouped})
		}
	} else {
		opts.Ungrouped = &ungrouped
	}
	cat := acp.SessionConfigOptionCategoryModel
	return []acp.SessionConfigOption{{Select: &acp.SessionConfigOptionSelect{
		Id: "model", Name: "Model", Type: "select", Category: &cat,
		CurrentValue: acp.SessionConfigValueId(sc.ModelOptions[0].Value), Options: opts,
	}}}
}

// Rule matches prompts and lists actions.
type Rule struct {
	Match   string   `json:"match"`
	Times   int      `json:"times,omitempty"`
	Actions []Action `json:"actions"`
}

// Action is one step of a turn; exactly one field is set.
type Action struct {
	Message    string     `json:"message,omitempty"`
	Tool       *Tool      `json:"tool,omitempty"`
	WriteFile  *WriteFile `json:"write_file,omitempty"`
	Run        string     `json:"run,omitempty"`
	Permission string     `json:"permission,omitempty"`
	Submit     any        `json:"submit,omitempty"`
	Send       string     `json:"send,omitempty"`
	History    bool       `json:"history,omitempty"`
	Hang       bool       `json:"hang,omitempty"`
	Exit       *int       `json:"exit,omitempty"`
}

// Tool reports a tool call (tool_call, then a completed tool_call_update
// with Output); nothing is executed.
type Tool struct {
	Title  string `json:"title"`
	Kind   string `json:"kind,omitempty"`
	Input  any    `json:"input,omitempty"`
	Output string `json:"output,omitempty"`
}

// WriteFile writes a file itself, as agents do with their own tools
// (path relative to cwd).
type WriteFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// State persists across agent processes.
type State struct {
	Counts   map[int]int     `json:"counts"`
	Sessions []string        `json:"sessions"`
	Prompts  []Prompt        `json:"prompts"`
	Forks    map[string]Fork `json:"forks,omitempty"`
	Models   []ModelSet      `json:"models,omitempty"`
}

// Fork records where a forked session comes from: its source and how many
// prompts of the source's history it took.
type Fork struct {
	From    string `json:"from"`
	Prompts int    `json:"prompts"`
}

// history returns the prompts session sid remembers: those of its fork
// ancestry up to each fork, then its own.
func (st *State) history(sid string) []string {
	var own []string
	for _, p := range st.Prompts {
		if p.Session == sid {
			own = append(own, p.Text)
		}
	}
	f, ok := st.Forks[sid]
	if !ok {
		return own
	}
	parent := st.history(f.From)
	return append(parent[:min(f.Prompts, len(parent))], own...)
}

// Prompt is a recorded prompt (tests read them).
type Prompt struct {
	Session string `json:"session"`
	Text    string `json:"text"`
	Rule    int    `json:"rule"`
}

func main() {
	path := flag.String("scenario", "", "scenario file")
	flag.Parse()
	if err := run(*path); err != nil {
		fmt.Fprintln(os.Stderr, "fakeagent:", err)
		os.Exit(1)
	}
}

func run(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("scenario: %w", err)
	}
	var sc Scenario
	if err := json.Unmarshal(b, &sc); err != nil {
		return fmt.Errorf("scenario: %w", err)
	}
	a := &agent{sc: sc, statePath: path + ".state.json", sessions: map[string]*session{}}
	a.conn = acp.NewAgentSideConnection(a, os.Stdout, os.Stdin)
	<-a.conn.Done()
	a.closeAll()
	return nil
}

type session struct {
	cwd     string
	servers []acp.McpServer
	mcp     *mcp.ClientSession
}

type agent struct {
	sc        Scenario
	statePath string
	conn      *acp.AgentSideConnection
	mu        sync.Mutex
	sessions  map[string]*session
	tools     int
}

var (
	_ acp.Agent                    = (*agent)(nil)
	_ acp.AgentLoader              = (*agent)(nil)
	_ acp.AgentUnstableForkSession = (*agent)(nil)
)

// withState runs fn on the state file under an exclusive file lock.
func (a *agent) withState(fn func(*State)) error {
	lock, err := os.OpenFile(a.statePath+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("state lock: %w", err)
	}
	defer func() { _ = lock.Close() }()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("state lock: %w", err)
	}
	st := State{Counts: map[int]int{}}
	if b, err := os.ReadFile(a.statePath); err == nil {
		if err := json.Unmarshal(b, &st); err != nil {
			return fmt.Errorf("state: %w", err)
		}
		if st.Counts == nil {
			st.Counts = map[int]int{}
		}
	}
	fn(&st)
	b, err := json.MarshalIndent(st, "", " ")
	if err != nil {
		return fmt.Errorf("state: %w", err)
	}
	// write and rename: readers without the lock (tests) never see a
	// half-written file
	tmp := a.statePath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return fmt.Errorf("state: %w", err)
	}
	if err := os.Rename(tmp, a.statePath); err != nil {
		return fmt.Errorf("state: %w", err)
	}
	return nil
}

func (a *agent) Initialize(context.Context, acp.InitializeRequest) (acp.InitializeResponse, error) {
	return acp.InitializeResponse{
		ProtocolVersion:   acp.ProtocolVersionNumber,
		AgentCapabilities: a.capabilities(),
		AuthMethods:       []acp.AuthMethod{},
	}, nil
}

func (a *agent) capabilities() acp.AgentCapabilities {
	c := acp.AgentCapabilities{LoadSession: a.sc.LoadSession, McpCapabilities: acp.McpCapabilities{Http: true}}
	if a.sc.LoadSession {
		c.SessionCapabilities.Fork = &acp.SessionForkCapabilities{}
	}
	return c
}

// UnstableForkSession copies a known session under a new id; the fork
// remembers the source's prompts so far.
func (a *agent) UnstableForkSession(_ context.Context, p acp.UnstableForkSessionRequest) (acp.UnstableForkSessionResponse, error) {
	if !a.sc.LoadSession {
		return acp.UnstableForkSessionResponse{}, acp.NewMethodNotFound(acp.AgentMethodSessionFork)
	}
	var id string
	known := false
	if err := a.withState(func(st *State) {
		for _, s := range st.Sessions {
			known = known || s == string(p.SessionId)
		}
		if !known {
			return
		}
		id = fmt.Sprintf("fake-%d", len(st.Sessions)+1)
		st.Sessions = append(st.Sessions, id)
		if st.Forks == nil {
			st.Forks = map[string]Fork{}
		}
		st.Forks[id] = Fork{From: string(p.SessionId), Prompts: len(st.history(string(p.SessionId)))}
	}); err != nil {
		return acp.UnstableForkSessionResponse{}, err
	}
	if !known {
		return acp.UnstableForkSessionResponse{}, acp.NewInvalidParams(map[string]any{"error": "unknown session " + string(p.SessionId)})
	}
	a.mu.Lock()
	a.sessions[id] = &session{cwd: p.Cwd, servers: p.McpServers}
	a.mu.Unlock()
	return acp.UnstableForkSessionResponse{SessionId: acp.SessionId(id), ConfigOptions: a.sc.configOptions()}, nil
}

func (a *agent) NewSession(_ context.Context, p acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	var id string
	if err := a.withState(func(st *State) {
		id = fmt.Sprintf("fake-%d", len(st.Sessions)+1)
		st.Sessions = append(st.Sessions, id)
	}); err != nil {
		return acp.NewSessionResponse{}, err
	}
	a.mu.Lock()
	a.sessions[id] = &session{cwd: p.Cwd, servers: p.McpServers}
	a.mu.Unlock()
	return acp.NewSessionResponse{SessionId: acp.SessionId(id), ConfigOptions: a.sc.configOptions()}, nil
}

func (a *agent) LoadSession(_ context.Context, p acp.LoadSessionRequest) (acp.LoadSessionResponse, error) {
	if !a.sc.LoadSession {
		return acp.LoadSessionResponse{}, acp.NewMethodNotFound(acp.AgentMethodSessionLoad)
	}
	known := false
	if err := a.withState(func(st *State) {
		for _, s := range st.Sessions {
			known = known || s == string(p.SessionId)
		}
	}); err != nil {
		return acp.LoadSessionResponse{}, err
	}
	if !known {
		return acp.LoadSessionResponse{}, acp.NewInvalidParams(map[string]any{"error": "unknown session " + string(p.SessionId)})
	}
	a.mu.Lock()
	a.sessions[string(p.SessionId)] = &session{cwd: p.Cwd, servers: p.McpServers}
	a.mu.Unlock()
	return acp.LoadSessionResponse{ConfigOptions: a.sc.configOptions()}, nil
}

func (a *agent) Prompt(ctx context.Context, p acp.PromptRequest) (acp.PromptResponse, error) {
	a.mu.Lock()
	s, ok := a.sessions[string(p.SessionId)]
	a.mu.Unlock()
	if !ok {
		return acp.PromptResponse{}, acp.NewInvalidParams(map[string]any{"error": "unknown session"})
	}
	var parts []string
	for _, b := range p.Prompt {
		if b.Text != nil {
			parts = append(parts, b.Text.Text)
		}
	}
	text := strings.Join(parts, "\n")
	rule := -1
	if err := a.withState(func(st *State) {
		for i, r := range a.sc.Rules {
			re, err := regexp.Compile(r.Match)
			if err != nil || !re.MatchString(text) || (r.Times > 0 && st.Counts[i] >= r.Times) {
				continue
			}
			rule = i
			st.Counts[i]++
			break
		}
		st.Prompts = append(st.Prompts, Prompt{Session: string(p.SessionId), Text: text, Rule: rule})
	}); err != nil {
		return acp.PromptResponse{}, err
	}
	if rule >= 0 {
		for _, act := range a.sc.Rules[rule].Actions {
			if err := a.act(ctx, string(p.SessionId), s, act); err != nil {
				return acp.PromptResponse{}, err
			}
		}
	}
	return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
}

func (a *agent) act(ctx context.Context, sid string, s *session, act Action) error {
	switch {
	case act.Message != "":
		return a.say(ctx, sid, act.Message)
	case act.Tool != nil:
		return a.tool(ctx, sid, *act.Tool)
	case act.WriteFile != nil:
		p := filepath.Join(s.cwd, act.WriteFile.Path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return fmt.Errorf("write_file: %w", err)
		}
		if err := os.WriteFile(p, []byte(act.WriteFile.Content), 0o644); err != nil { //nolint:gosec // workspace files
			return fmt.Errorf("write_file: %w", err)
		}
		return nil
	case act.Run != "":
		cmd := exec.CommandContext(ctx, "bash", "-c", act.Run)
		cmd.Dir = s.cwd
		out, err := cmd.CombinedOutput()
		return a.say(ctx, sid, fmt.Sprintf("$ %s\n%s(err: %v)", act.Run, out, err))
	case act.Permission != "":
		_, err := a.conn.RequestPermission(ctx, acp.RequestPermissionRequest{
			SessionId: acp.SessionId(sid),
			ToolCall:  acp.ToolCallUpdate{ToolCallId: "perm-1", Title: acp.PatchSet(act.Permission)},
			Options: []acp.PermissionOption{
				{OptionId: "once", Name: "Allow once", Kind: acp.PermissionOptionKindAllowOnce},
				{OptionId: "always", Name: "Always allow", Kind: acp.PermissionOptionKindAllowAlways},
				{OptionId: "reject", Name: "Reject", Kind: acp.PermissionOptionKindRejectOnce},
			},
		})
		if err != nil {
			return fmt.Errorf("permission: %w", err)
		}
		return nil
	case act.Submit != nil:
		return a.callTool(ctx, sid, s, "submit_result", act.Submit)
	case act.Send != "":
		return a.callTool(ctx, sid, s, "send_to_workflow", map[string]any{"text": act.Send})
	case act.History:
		var hist []string
		if err := a.withState(func(st *State) { hist = st.history(sid) }); err != nil {
			return err
		}
		// the current prompt is the last one: earlier ones are the history
		if len(hist) > 0 {
			hist = hist[:len(hist)-1]
		}
		return a.say(ctx, sid, "history: "+strings.Join(hist, " | "))
	case act.Hang:
		<-ctx.Done()
		return fmt.Errorf("hang: %w", ctx.Err())
	case act.Exit != nil:
		os.Exit(*act.Exit)
	}
	return nil
}

// callTool calls a tool of the "orc" MCP server of the session and reports
// the tool's answer as an agent message.
func (a *agent) callTool(ctx context.Context, sid string, s *session, name string, args any) error {
	cs, err := a.mcpSession(ctx, s, name)
	if err != nil {
		return a.say(ctx, sid, "no "+name+" tool: "+err.Error())
	}
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	text := ""
	for _, c := range res.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			text += t.Text
		}
	}
	return a.say(ctx, sid, fmt.Sprintf("%s: %s (error: %v)", name, text, res.IsError))
}

// tool reports a tool call and its completion.
func (a *agent) tool(ctx context.Context, sid string, t Tool) error {
	a.mu.Lock()
	a.tools++
	id := acp.ToolCallId(fmt.Sprintf("tool-%d", a.tools))
	a.mu.Unlock()
	kind := acp.ToolKind(t.Kind)
	if kind == "" {
		kind = acp.ToolKindOther
	}
	updates := []acp.SessionUpdate{
		acp.StartToolCall(id, t.Title, acp.WithStartKind(kind), acp.WithStartStatus(acp.ToolCallStatusInProgress), acp.WithStartRawInput(t.Input)),
		acp.UpdateToolCall(id, acp.WithUpdateStatus(acp.ToolCallStatusCompleted),
			acp.WithUpdateContent([]acp.ToolCallContent{acp.ToolContent(acp.TextBlock(t.Output))})),
	}
	for _, u := range updates {
		if err := a.conn.SessionUpdate(ctx, acp.SessionNotification{SessionId: acp.SessionId(sid), Update: u}); err != nil {
			return fmt.Errorf("session update: %w", err)
		}
	}
	return nil
}

// say sends an agent message chunk.
func (a *agent) say(ctx context.Context, sid, text string) error {
	if err := a.conn.SessionUpdate(ctx, acp.SessionNotification{SessionId: acp.SessionId(sid), Update: acp.UpdateAgentMessageText(text)}); err != nil {
		return fmt.Errorf("session update: %w", err)
	}
	return nil
}

var errNoTool = errors.New("the orc MCP server does not offer the tool")

func (a *agent) mcpSession(ctx context.Context, s *session, tool string) (*mcp.ClientSession, error) {
	if s.mcp == nil {
		cs, err := a.connectMCP(ctx, s)
		if err != nil {
			return nil, err
		}
		s.mcp = cs
	}
	tools, err := s.mcp.ListTools(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("list tools: %w", err)
	}
	for _, t := range tools.Tools {
		if t.Name == tool {
			return s.mcp, nil
		}
	}
	return nil, errNoTool
}

func (a *agent) connectMCP(ctx context.Context, s *session) (*mcp.ClientSession, error) {
	for _, srv := range s.servers {
		if srv.Http == nil || srv.Http.Name != "orc" {
			continue
		}
		headers := http.Header{}
		for _, h := range srv.Http.Headers {
			headers.Set(h.Name, h.Value)
		}
		client := mcp.NewClient(&mcp.Implementation{Name: "fakeagent", Version: "v1"}, nil)
		cs, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: srv.Http.Url,
			HTTPClient: &http.Client{Transport: headerTransport{headers}}}, nil)
		if err != nil {
			return nil, fmt.Errorf("connect mcp: %w", err)
		}
		return cs, nil
	}
	return nil, errNoTool
}

// headerTransport adds the MCP server's headers to every request.
type headerTransport struct{ headers http.Header }

func (t headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for k, v := range t.headers {
		r.Header[k] = v
	}
	return http.DefaultTransport.RoundTrip(r) //nolint:wrapcheck // a transport
}

func (a *agent) closeAll() {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, s := range a.sessions {
		if s.mcp != nil {
			_ = s.mcp.Close()
		}
	}
}

func (a *agent) Authenticate(context.Context, acp.AuthenticateRequest) (acp.AuthenticateResponse, error) {
	return acp.AuthenticateResponse{}, nil
}

func (a *agent) Logout(context.Context, acp.LogoutRequest) (acp.LogoutResponse, error) {
	return acp.LogoutResponse{}, nil
}

func (a *agent) Cancel(context.Context, acp.CancelNotification) error { return nil }

func (a *agent) CloseSession(context.Context, acp.CloseSessionRequest) (acp.CloseSessionResponse, error) {
	return acp.CloseSessionResponse{}, nil
}

func (a *agent) DeleteSession(context.Context, acp.DeleteSessionRequest) (acp.DeleteSessionResponse, error) {
	return acp.DeleteSessionResponse{}, nil
}

func (a *agent) ListSessions(context.Context, acp.ListSessionsRequest) (acp.ListSessionsResponse, error) {
	return acp.ListSessionsResponse{}, nil
}

func (a *agent) ResumeSession(context.Context, acp.ResumeSessionRequest) (acp.ResumeSessionResponse, error) {
	return acp.ResumeSessionResponse{}, acp.NewMethodNotFound(acp.AgentMethodSessionResume)
}

func (a *agent) SetSessionConfigOption(_ context.Context, p acp.SetSessionConfigOptionRequest) (acp.SetSessionConfigOptionResponse, error) {
	if p.ValueId == nil {
		return acp.SetSessionConfigOptionResponse{}, acp.NewInvalidParams(map[string]any{"error": "not a value id"})
	}
	if err := a.withState(func(st *State) {
		st.Models = append(st.Models, ModelSet{Session: string(p.ValueId.SessionId), Value: string(p.ValueId.Value)})
	}); err != nil {
		return acp.SetSessionConfigOptionResponse{}, err
	}
	return acp.SetSessionConfigOptionResponse{ConfigOptions: a.sc.configOptions()}, nil
}

func (a *agent) SetSessionMode(context.Context, acp.SetSessionModeRequest) (acp.SetSessionModeResponse, error) {
	return acp.SetSessionModeResponse{}, nil
}
