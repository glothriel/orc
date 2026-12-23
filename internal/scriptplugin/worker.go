package scriptplugin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dop251/goja"

	"orc/internal/core"
	"orc/internal/plugin"
	"orc/internal/script"
)

const (
	// toolTimeout bounds the JavaScript execution of one tool call; the time
	// in tunnel.fetch does not count.
	toolTimeout = 10 * time.Second
	// envTimeout bounds one env function of a sandbox proxy.
	envTimeout = 2 * time.Second
)

func sum(source string) string {
	h := sha256.Sum256([]byte(source))
	return hex.EncodeToString(h[:])
}

// Bundles is the control plane side of PluginBundles: it answers from the
// worker files of the loaded script plugins. It sends a file only for a
// name asked for, only when its hash differs, and never a control plane file.
func Bundles(plugins []plugin.Plugin, logger *slog.Logger) core.PluginBundleHandler {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	byName := map[string]*scriptPlugin{}
	for _, p := range plugins {
		if sp, ok := p.(*scriptPlugin); ok {
			byName[sp.name] = sp
		}
	}
	return bundleHandler{plugins: byName, logger: logger}
}

type bundleHandler struct {
	plugins map[string]*scriptPlugin
	logger  *slog.Logger
}

func (h bundleHandler) PluginBundles(_ context.Context, have map[string]string) ([]core.PluginBundle, error) {
	var out []core.PluginBundle
	for _, name := range slices.Sorted(maps.Keys(have)) {
		p, ok := h.plugins[name]
		if !ok || p.workerPath == "" {
			h.logger.Warn("a worker asked for a plugin that has no worker file", "plugin", name, "file", name+workerSuffix)
			out = append(out, core.PluginBundle{Name: name, Error: fmt.Sprintf("plugins_dir has no %s", name+workerSuffix)})
			continue
		}
		hash := sum(p.workerSource)
		if have[name] == hash {
			continue
		}
		out = append(out, core.PluginBundle{Name: name, Source: p.workerSource, SHA256: hash})
	}
	return out, nil
}

// WorkerSet is the script plugins of a worker: the bundles it got from the
// control plane, loaded. Sync replaces the whole set at once; readers see
// the set of the last finished sync.
type WorkerSet struct {
	tunnel  core.EgressTunnel
	cfg     map[string]any
	bundled func(name string) bool
	logger  *slog.Logger

	syncMu sync.Mutex
	state  atomic.Pointer[workerState]
	// fixed are the sandbox proxies of the bundled plugins and the
	// hand-written ones, which the hosts of a script plugin must not clash
	// with.
	fixed []plugin.SandboxProxy
}

// CheckAgainst sets the sandbox proxies (the bundled plugins' and the
// hand-written ones) that the proxies of a script plugin are checked against
// at every Sync: a script plugin that claims a host another proxy owns is
// dropped, naming both. Call it before the first Sync.
func (s *WorkerSet) CheckAgainst(fixed []plugin.SandboxProxy) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	s.fixed = slices.Clone(fixed)
}

type workerState struct {
	entries map[string]*workerEntry
}

// workerEntry is one wanted plugin: loaded, or dropped with the reason.
type workerEntry struct {
	hash string
	p    *scriptPlugin
	cfg  map[string]any
	err  error
}

func (e *workerEntry) live() bool { return e.p != nil && e.err == nil }

// NewWorkerSet returns a set that wants the plugins under plugins: of
// worker.yaml (cfg, by name) whose name is not a bundled plugin (bundled
// says which are). Nothing is loaded before Sync. tunnel serves the
// tunnel.fetch of the tools.
func NewWorkerSet(tunnel core.EgressTunnel, cfg map[string]any, bundled func(name string) bool, logger *slog.Logger) *WorkerSet {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	s := &WorkerSet{tunnel: tunnel, cfg: cfg, bundled: bundled, logger: logger}
	s.state.Store(&workerState{entries: map[string]*workerEntry{}})
	return s
}

// wanted are the names to ask the control plane for, sorted.
func (s *WorkerSet) wanted() []string {
	var out []string
	for name := range s.cfg {
		if !s.bundled(name) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// Sync asks the control plane for the bundles that differ from the ones
// held, loads them and swaps the set. A plugin whose file is missing, whose
// bundle does not load or whose config fails the schema is dropped and
// logged; an error of the call itself leaves the set as it was.
func (s *WorkerSet) Sync(ctx context.Context, client core.CPClient) error {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	names := s.wanted()
	prev := s.state.Load().entries
	next := make(map[string]*workerEntry, len(names))
	if len(names) > 0 {
		have := make(map[string]string, len(names))
		for _, n := range names {
			have[n] = ""
			if e, ok := prev[n]; ok && e.p != nil {
				have[n] = e.hash
			}
		}
		bundles, err := client.PluginBundles(ctx, have)
		if err != nil {
			return fmt.Errorf("plugin bundles: %w", err)
		}
		got := map[string]core.PluginBundle{}
		for _, b := range bundles {
			if _, asked := have[b.Name]; !asked {
				s.logger.Warn("the control plane sent a plugin bundle that was not asked for", "plugin", b.Name)
				continue
			}
			got[b.Name] = b
		}
		for _, n := range names {
			next[n] = s.entry(n, prev[n], got[n], have[n])
		}
	}
	s.checkHosts(prev, next)
	s.state.Store(&workerState{entries: next})
	return nil
}

// checkHosts rejects, in alphabetical order of the plugins, a plugin of next
// whose proxies claim a host that another proxy owns, naming both. A plugin
// that was loaded before and has a new bundle stays as it was.
func (s *WorkerSet) checkHosts(prev, next map[string]*workerEntry) {
	merged := slices.Clone(s.fixed)
	for _, name := range slices.Sorted(maps.Keys(next)) {
		e := next[name]
		if !e.live() {
			continue
		}
		try := slices.Concat(merged, e.sandboxProxies())
		if err := plugin.CheckHostClashes(try); err != nil {
			err = fmt.Errorf("plugin %q: %w", name, err)
			s.logger.Warn("the plugin is rejected on this worker", "plugin", name, "error", err)
			if p := prev[name]; p != nil && p != e && p.live() && plugin.CheckHostClashes(slices.Concat(merged, p.sandboxProxies())) == nil {
				next[name] = p
				merged = slices.Concat(merged, p.sandboxProxies())
				continue
			}
			next[name] = &workerEntry{err: err}
			continue
		}
		merged = try
	}
}

// entry builds the entry of plugin name from its previous entry and the
// control plane's answer b (zero when it sent none).
func (s *WorkerSet) entry(name string, prev *workerEntry, b core.PluginBundle, haveHash string) *workerEntry {
	drop := func(err error) *workerEntry {
		s.logger.Warn("the plugin is dropped on this worker", "plugin", name, "error", err)
		return &workerEntry{err: err}
	}
	if !pluginName.MatchString(name) {
		return drop(fmt.Errorf("plugins.%s: the plugin name must be lower-case letters and digits starting with a letter", name))
	}
	switch {
	case b.Error != "":
		return drop(fmt.Errorf("the control plane has no bundle for it: %s", b.Error))
	case b.Name != "":
		if got := sum(b.Source); b.SHA256 != "" && got != b.SHA256 {
			return drop(fmt.Errorf("the bundle does not match its sha256"))
		}
		p := &scriptPlugin{name: name, workerPath: name + workerSuffix, workerSource: b.Source}
		if err := p.loadWorker(b.Source); err != nil {
			return drop(err)
		}
		return s.configured(name, sum(b.Source), p)
	case prev != nil && prev.p != nil && haveHash != "":
		return prev // the control plane's file is the one held
	}
	return drop(fmt.Errorf("the control plane sent no bundle"))
}

// configured decodes plugins.<name> of worker.yaml against the bundle's
// configSchema.
func (s *WorkerSet) configured(name, hash string, p *scriptPlugin) *workerEntry {
	cfg, _, err := p.workerConfig.decode(s.cfg[name], nil)
	if err != nil {
		err = fmt.Errorf("config: plugins.%s: %w", name, err)
		s.logger.Warn("the plugin is dropped on this worker", "plugin", name, "error", err)
		return &workerEntry{hash: hash, p: p, err: err}
	}
	return &workerEntry{hash: hash, p: p, cfg: cfg}
}

func (s *WorkerSet) liveEntries() []*workerEntry {
	st := s.state.Load()
	var out []*workerEntry
	for _, n := range slices.Sorted(maps.Keys(st.entries)) {
		if e := st.entries[n]; e.live() {
			out = append(out, e)
		}
	}
	return out
}

// ToolProxies are the proxies the tools of the loaded plugins declare, by
// full tool name.
func (s *WorkerSet) ToolProxies() map[string][]string {
	out := map[string][]string{}
	for _, e := range s.liveEntries() {
		for _, c := range e.p.tools {
			out[c.full] = slices.Clone(c.proxies)
		}
	}
	return out
}

// Proxies are the names of the CP's proxies the loaded plugins use: the
// ones their tools read and their sandbox proxies, sorted.
func (s *WorkerSet) Proxies() []string {
	seen := map[string]bool{}
	for _, e := range s.liveEntries() {
		for _, c := range e.p.tools {
			for _, px := range c.proxies {
				seen[px] = true
			}
		}
		for _, px := range e.p.sandboxProxies {
			seen[px] = true
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

// Tool returns the tool of that full name. It is (nil, nil) for
// a name no script plugin of this worker owns, and an error for a plugin that
// was dropped or has no such tool.
func (s *WorkerSet) Tool(name string) (core.Tool, error) {
	plug, _, ok := strings.Cut(name, ".")
	if !ok {
		return nil, nil
	}
	e, ok := s.state.Load().entries[plug]
	if !ok {
		return nil, nil
	}
	if !e.live() {
		return nil, fmt.Errorf("tool %q: the plugin %q is not loaded on this worker: %w", name, plug, e.err)
	}
	for _, c := range e.p.tools {
		if c.full == name {
			return &workerTool{set: s, p: e.p, c: c, bare: strings.TrimPrefix(name, plug+"."), cfg: e.cfg}, nil
		}
	}
	return nil, fmt.Errorf("tool %q: the plugin %q has no such tool", name, plug)
}

// SandboxProxies are the sandbox proxies of the loaded plugins.
func (s *WorkerSet) SandboxProxies() []plugin.SandboxProxy {
	var out []plugin.SandboxProxy
	for _, e := range s.liveEntries() {
		out = append(out, e.sandboxProxies()...)
	}
	return out
}

// sandboxProxies are the entry's sandbox proxies.
func (e *workerEntry) sandboxProxies() []plugin.SandboxProxy {
	var out []plugin.SandboxProxy
	for i, full := range e.p.sandboxProxies {
		k := e.p.sandboxKeys[i]
		px := plugin.SandboxProxy{Name: full}
		if i < len(e.p.sandboxHosts) {
			px.Hosts = slices.Clone(e.p.sandboxHosts[i])
		}
		if k.hasEnv {
			px.Env = envFunc(e.p, k.key)
		}
		out = append(out, px)
	}
	return out
}

func envFunc(p *scriptPlugin, key string) func(url, token string) (map[string]string, error) {
	return func(url, token string) (map[string]string, error) {
		v, err := p.workerModule.CallExpr(context.Background(), envTimeout,
			`(function(k, u, t) { return sandboxProxies[k].env(u, t); })`, nil, key, url, token)
		if err != nil {
			return nil, fmt.Errorf("plugin %s: sandboxProxies.%s.env: %w", p.name, key, err)
		}
		if v == nil {
			return nil, nil
		}
		m, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("plugin %s: sandboxProxies.%s.env must return an object", p.name, key)
		}
		out := make(map[string]string, len(m))
		for k, x := range m {
			s, ok := x.(string)
			if !ok {
				return nil, fmt.Errorf("plugin %s: sandboxProxies.%s.env: variable %s is not a string", p.name, key, k)
			}
			out[k] = s
		}
		return out, nil
	}
}

// PluginSetup is the plugin setup of a script plugin on a worker: the commands
// to run for a grant of any of its proxies.
type PluginSetup struct {
	// Plugin is the plugin's name.
	Plugin string
	// Proxies are the full names of the plugin's proxies.
	Proxies []string
	// Run returns the commands for a grant; granted holds the settings of the
	// plugin's own granted proxies by full proxy name.
	Run func(granted map[string]map[string]any) ([]string, error)
}

// PluginSetups are the plugin setups of the loaded plugins that export
// pluginSetup and have proxies, sorted by plugin.
func (s *WorkerSet) PluginSetups() []PluginSetup {
	var out []PluginSetup
	for _, e := range s.liveEntries() {
		if !e.p.hasPluginSetup || len(e.p.sandboxProxies) == 0 {
			continue
		}
		out = append(out, PluginSetup{
			Plugin:  e.p.name,
			Proxies: slices.Clone(e.p.sandboxProxies),
			Run:     pluginSetupFunc(e.p),
		})
	}
	return out
}

func pluginSetupFunc(p *scriptPlugin) func(map[string]map[string]any) ([]string, error) {
	return func(granted map[string]map[string]any) ([]string, error) {
		byKey := map[string]any{}
		for i, full := range p.sandboxProxies {
			if g, ok := granted[full]; ok {
				if g == nil {
					g = map[string]any{}
				}
				byKey[p.sandboxKeys[i].key] = g
			}
		}
		v, err := p.workerModule.CallExpr(context.Background(), envTimeout,
			`(function(g) { return pluginSetup(g); })`, nil, byKey)
		if err != nil {
			return nil, fmt.Errorf("plugin %s: pluginSetup: %w", p.name, err)
		}
		if v == nil {
			return nil, nil
		}
		list, ok := v.([]any)
		if !ok {
			return nil, fmt.Errorf("plugin %s: pluginSetup must return an array of strings or null", p.name)
		}
		out := make([]string, 0, len(list))
		for _, x := range list {
			c, ok := x.(string)
			if !ok {
				return nil, fmt.Errorf("plugin %s: pluginSetup must return an array of strings or null", p.name)
			}
			out = append(out, c)
		}
		return out, nil
	}
}

// workerTool is a tool of a script plugin on a worker.
type workerTool struct {
	set  *WorkerSet
	p    *scriptPlugin
	c    tool
	bare string
	cfg  map[string]any
}

var _ core.Tool = (*workerTool)(nil)

func (w *workerTool) Name() string { return w.c.full }

const toolsExpr = `(function (c, p, cfg) {
  var ts = tools[c].tools(p, cfg);
  if (!Array.isArray(ts)) { throw new Error("tools must return a list"); }
  return ts.map(function (t) {
    if (typeof t.call !== "function") { throw new Error("tool " + t.name + " has no call function"); }
    return { name: t.name, description: t.description, inputSchema: t.inputSchema };
  });
})`

const callExpr = `(function (c, p, cfg, tool, args, fetch) {
  var t = tools[c].tools(p, cfg).find(function (x) { return x.name === tool; });
  if (!t) { throw new Error("no tool " + tool); }
  return t.call(args, { tunnel: { fetch: fetch } });
})`

// MCPTools validates the grant's parameters against the tool's schema
// and returns the tools its tools function lists.
func (w *workerTool) MCPTools(params json.RawMessage) ([]core.MCPTool, error) {
	var raw any
	if len(params) > 0 {
		if err := json.Unmarshal(params, &raw); err != nil {
			return nil, fmt.Errorf("parameters are not JSON: %w", err)
		}
	}
	p, _, err := w.c.params.decode(raw, nil)
	if err != nil {
		return nil, fmt.Errorf("parameters %w", err)
	}
	v, err := w.p.workerModule.CallExpr(context.Background(), toolTimeout, toolsExpr, nil, w.bare, script.ReadOnly(p), script.ReadOnly(w.cfg))
	if err != nil {
		return nil, err
	}
	list, _ := v.([]any)
	var tools []core.MCPTool
	seen := map[string]bool{}
	for _, item := range list {
		t, _ := item.(map[string]any)
		name, _ := t["name"].(string)
		if name == "" || seen[name] {
			return nil, fmt.Errorf("%s: a tool needs a name of its own", w.c.full)
		}
		seen[name] = true
		desc, _ := t["description"].(string)
		schema := json.RawMessage(`{"type":"object"}`)
		if t["inputSchema"] != nil {
			if schema, err = json.Marshal(t["inputSchema"]); err != nil {
				return nil, fmt.Errorf("%s: tool %s: inputSchema: %w", w.c.full, name, err)
			}
		}
		tools = append(tools, core.MCPTool{Name: name, Description: desc, InputSchema: schema,
			Call: func(ctx context.Context, args json.RawMessage) (string, error) { return w.call(ctx, p, name, args) }})
	}
	return tools, nil
}

// call runs the tool's call function; the text it returns is what the agent
// reads.
func (w *workerTool) call(ctx context.Context, params map[string]any, tool string, args json.RawMessage) (string, error) {
	var in any = map[string]any{}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &in); err != nil {
			return "", fmt.Errorf("arguments are not JSON: %w", err)
		}
	}
	m := w.p.workerModule
	var rt *goja.Runtime
	bind := func(r *goja.Runtime) error { rt = r; return nil }
	fetch := m.Helper(func() *goja.Runtime { return rt }, func(call goja.FunctionCall) goja.Value {
		v, err := w.tunnelFetch(ctx, rt, call)
		return settled(rt, v, err)
	})
	v, err := m.CallExpr(ctx, toolTimeout, callExpr, bind, w.bare, script.ReadOnly(params), script.ReadOnly(w.cfg), tool, script.ReadOnly(in), fetch)
	if err != nil {
		return "", fmt.Errorf("%s: tool %s: %w", w.c.full, tool, err)
	}
	switch x := v.(type) {
	case nil:
		return "", nil
	case string:
		return x, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("%s: tool %s: the result is not JSON: %w", w.c.full, tool, err)
	}
	return string(b), nil
}

// tunnelFetch is tunnel.fetch: one request to a proxy the tool
// declares, through the egress tunnel.
func (w *workerTool) tunnelFetch(ctx context.Context, rt *goja.Runtime, call goja.FunctionCall) (goja.Value, error) {
	r, err := parseFetchArgs(call)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(w.c.proxies, r.proxy) {
		return nil, fmt.Errorf("fetch: the proxy %q is not declared by the tool %s (declared: %s)", r.proxy, w.c.full, strings.Join(w.c.proxies, ", "))
	}
	if w.set.tunnel == nil {
		return nil, errors.New("fetch: the worker has no egress tunnel")
	}
	var body *strings.Reader
	if r.body != "" {
		body = strings.NewReader(r.body)
	}
	var req *http.Request
	if body != nil {
		req, err = http.NewRequestWithContext(ctx, r.method, r.path, body)
	} else {
		req, err = http.NewRequestWithContext(ctx, r.method, r.path, http.NoBody)
	}
	if err != nil {
		return nil, fmt.Errorf("fetch: %w", err)
	}
	for k, v := range r.headers {
		req.Header.Set(k, v)
	}
	resp, err := w.set.tunnel.ToolRoundTrip(ctx, r.proxy, req)
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", r.proxy, err)
	}
	defer func() { _ = resp.Body.Close() }()
	text, err := readFetchBody(resp)
	if err != nil {
		return nil, err
	}
	return fetchResponse(rt, resp.StatusCode, resp.Header, text), nil
}

// CheckWorkerConfig decodes the entries of plugins: of worker.yaml (cfg, by
// name) that name a plugin of plugins with a worker file against that
// file's configSchema. A name with no worker file among plugins is skipped:
// the control plane that serves the bundle is not known here.
func CheckWorkerConfig(plugins []plugin.Plugin, cfg map[string]any) error {
	for _, name := range slices.Sorted(maps.Keys(cfg)) {
		for _, p := range plugins {
			sp, ok := p.(*scriptPlugin)
			if !ok || sp.name != name || sp.workerModule == nil {
				continue
			}
			node := cfg[name]
			if node == nil {
				node = map[string]any{}
			}
			if _, _, err := sp.workerConfig.decode(node, nil); err != nil {
				return fmt.Errorf("config: plugins.%s: %w", name, err)
			}
		}
	}
	return nil
}

// Proxies are the proxies the tool declares.
func (w *workerTool) Proxies() []string { return slices.Clone(w.c.proxies) }
