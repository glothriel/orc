package scriptplugin

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"time"

	"orc/internal/plugin"
	"orc/internal/script"
)

const (
	cpSuffix     = ".js"
	workerSuffix = ".worker.js"
)

// cpExports and workerExports are the exports a file may have.
func cpExports() []string {
	return []string{"configSchema", "uses", "eventTypes", "proxies", "hook", "nodes", "poll", "diff", "fetch"}
}

func workerExports() []string {
	return []string{"configSchema", "tools", "sandboxProxies", "pluginSetup"}
}

// Load reads the plugins in dir: <name>.js is the control plane file and
// <name>.worker.js the worker file of the plugin <name>; either may exist
// alone. A missing dir means no plugins; a file that is not .js is ignored
// with a log line. The plugins come sorted by name. It does not know the
// bundled plugins: the registry that takes them rejects a name that clashes.
func Load(dir string) ([]plugin.Plugin, error) {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("plugins_dir: %w", err)
	}
	type pair struct{ cp, worker string }
	pairs := map[string]*pair{}
	for _, e := range entries {
		file := e.Name()
		if e.IsDir() || !strings.HasSuffix(file, ".js") {
			slog.Info("plugins_dir: ignored a file that is not a .js file", "file", filepath.Join(dir, file))
			continue
		}
		name, isWorker := strings.TrimSuffix(file, cpSuffix), false
		if n, ok := strings.CutSuffix(file, workerSuffix); ok {
			name, isWorker = n, true
		}
		if !pluginName.MatchString(name) {
			return nil, fmt.Errorf("plugins_dir: %s: the plugin name %q must be lower-case letters and digits starting with a letter", filepath.Join(dir, file), name)
		}
		if pairs[name] == nil {
			pairs[name] = &pair{}
		}
		if isWorker {
			pairs[name].worker = filepath.Join(dir, file)
		} else {
			pairs[name].cp = filepath.Join(dir, file)
		}
	}
	names := make([]string, 0, len(pairs))
	for n := range pairs {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]plugin.Plugin, 0, len(names))
	for _, name := range names {
		p, err := loadPlugin(name, pairs[name].cp, pairs[name].worker)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// loadModule reads and loads one file, and rejects an export that is not in
// allowed.
func loadModule(path string, allowed []string) (*script.Module, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("plugins_dir: %w", err)
	}
	return loadModuleSource(path, string(src), allowed)
}

// loadModuleSource loads the source of a file labelled path.
func loadModuleSource(path, src string, allowed []string) (*script.Module, error) {
	m, err := script.LoadModule(path, src)
	if err != nil {
		return nil, err
	}
	for _, n := range m.Names() {
		found := false
		for _, a := range allowed {
			found = found || a == n
		}
		if !found {
			return nil, fmt.Errorf("%s: unknown export %q (known: %s)", path, n, strings.Join(allowed, ", "))
		}
	}
	return m, nil
}

func isFunc(v any) bool { return v != nil && reflect.TypeOf(v).Kind() == reflect.Func }

// objectExport returns the export name as a map; absent is nil.
func objectExport(m *script.Module, path, name string) (map[string]any, error) {
	if !m.Has(name) {
		return nil, nil
	}
	o, ok := m.Value(name).(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: export %q must be an object", path, name)
	}
	return o, nil
}

// schemaExport reads the JSON Schema of an export.
func schemaExport(path, what string, v any) (*schema, error) {
	s, err := newSchema(v)
	if err != nil {
		return nil, fmt.Errorf("%s: %s %w", path, what, err)
	}
	return s, nil
}

func loadPlugin(name, cpPath, workerPath string) (*scriptPlugin, error) {
	p := &scriptPlugin{name: name, cpPath: cpPath, workerPath: workerPath}
	if cpPath != "" {
		if err := p.loadCP(); err != nil {
			return nil, err
		}
	}
	if workerPath != "" {
		src, err := os.ReadFile(workerPath)
		if err != nil {
			return nil, fmt.Errorf("plugins_dir: %w", err)
		}
		p.workerSource = string(src)
		if err := p.loadWorker(p.workerSource); err != nil {
			return nil, err
		}
	}
	return p, nil
}

func (p *scriptPlugin) loadCP() error {
	path := p.cpPath
	m, err := loadModule(path, cpExports())
	if err != nil {
		return err
	}
	p.module = m
	p.config = emptyConfigSchema()
	if m.Has("configSchema") {
		if p.config, err = schemaExport(path, "configSchema", m.Value("configSchema")); err != nil {
			return err
		}
	}
	if props, _ := p.config.doc["properties"].(map[string]any); props["scripts"] != nil {
		return fmt.Errorf("%s: configSchema declares \"scripts\", which is reserved for the extensions of a plugin", path)
	}
	if err := p.loadUses(m, path); err != nil {
		return err
	}
	return p.loadParts(m, path)
}

// usesPattern is a name in uses: "<plugin>.<function>".
var usesPattern = regexp.MustCompile(`^[a-z][a-z0-9]*\.[A-Za-z][A-Za-z0-9]*$`)

// loadUses reads the export uses: a list of "<plugin>.<function>" strings.
func (p *scriptPlugin) loadUses(m *script.Module, path string) error {
	if !m.Has("uses") {
		return nil
	}
	list, ok := m.Value("uses").([]any)
	if !ok {
		return fmt.Errorf("%s: export \"uses\" must be a list of <plugin>.<function> strings", path)
	}
	seen := map[string]bool{}
	for _, v := range list {
		s, ok := v.(string)
		if !ok || !usesPattern.MatchString(s) {
			return fmt.Errorf("%s: export \"uses\": %v is not a <plugin>.<function> string", path, v)
		}
		if !seen[s] {
			seen[s] = true
			p.uses = append(p.uses, s)
		}
	}
	return nil
}

// loadParts reads the exports a plugin file and an extension share: hook,
// diff, fetch, poll, eventTypes, proxies and nodes.
func (p *scriptPlugin) loadParts(m *script.Module, path string) error {
	var err error
	for _, fn := range []string{"hook", "diff", "fetch"} {
		if m.Has(fn) && !isFunc(m.Value(fn)) {
			return fmt.Errorf("%s: export %q must be a function", path, fn)
		}
	}
	if err := p.loadPoll(m, path); err != nil {
		return err
	}
	events, err := objectExport(m, path, "eventTypes")
	if err != nil {
		return err
	}
	for _, bare := range sortedKeys(events) {
		full, err := EventType(p.name, bare)
		if err != nil {
			return fmt.Errorf("%s: eventTypes: %w", path, err)
		}
		e, ok := events[bare].(map[string]any)
		if !ok {
			return fmt.Errorf("%s: eventTypes.%s must be an object", path, bare)
		}
		summary, _ := e["summary"].(string)
		ev := eventType{full: full, summary: summary}
		if d, ok := e["data"]; ok {
			if ev.data, err = schemaExport(path, "eventTypes."+bare+".data", d); err != nil {
				return err
			}
		}
		p.events = append(p.events, ev)
	}
	proxies, err := objectExport(m, path, "proxies")
	if err != nil {
		return err
	}
	for _, key := range sortedKeys(proxies) {
		full, err := Proxy(p.name, key)
		if err != nil {
			return fmt.Errorf("%s: proxies: %w", path, err)
		}
		if _, ok := proxies[key].(map[string]any); !ok {
			return fmt.Errorf("%s: proxies.%s must be an object", path, key)
		}
		p.proxies = append(p.proxies, full)
		if p.proxyKeys == nil {
			p.proxyKeys = map[string]string{}
		}
		p.proxyKeys[full] = key
	}
	nodes, err := objectExport(m, path, "nodes")
	if err != nil {
		return err
	}
	for _, bare := range sortedKeys(nodes) {
		full, err := NodeType(p.name, bare)
		if err != nil {
			return fmt.Errorf("%s: nodes: %w", path, err)
		}
		n, ok := nodes[bare].(map[string]any)
		if !ok {
			return fmt.Errorf("%s: nodes.%s must be an object", path, bare)
		}
		if !isFunc(n["run"]) {
			return fmt.Errorf("%s: nodes.%s.run must be a function", path, bare)
		}
		summary, _ := n["summary"].(string)
		node := nodeType{full: full, summary: summary}
		if node.params, err = schemaExport(path, "nodes."+bare+".params", n["params"]); err != nil {
			return err
		}
		ports, _ := n["ports"].([]any)
		for _, port := range ports {
			s, ok := port.(string)
			if !ok || s == "" {
				return fmt.Errorf("%s: nodes.%s.ports must be a list of names", path, bare)
			}
			node.ports = append(node.ports, s)
		}
		p.nodes = append(p.nodes, node)
	}
	return nil
}

// loadWorker loads the worker file, read from workerPath into src.
func (p *scriptPlugin) loadWorker(src string) error {
	path := p.workerPath
	m, err := loadModuleSource(path, src, workerExports())
	if err != nil {
		return err
	}
	p.workerModule = m
	p.workerConfig = emptyConfigSchema()
	if m.Has("configSchema") {
		if p.workerConfig, err = schemaExport(path, "configSchema", m.Value("configSchema")); err != nil {
			return err
		}
		if p.workerConfig.hasRef() {
			return fmt.Errorf("%s: configSchema uses format %q: a worker holds no secrets", path, formatRef)
		}
	}
	caps, err := objectExport(m, path, "tools")
	if err != nil {
		return err
	}
	for _, bare := range sortedKeys(caps) {
		full, err := Tool(p.name, bare)
		if err != nil {
			return fmt.Errorf("%s: tools: %w", path, err)
		}
		c, ok := caps[bare].(map[string]any)
		if !ok {
			return fmt.Errorf("%s: tools.%s must be an object", path, bare)
		}
		if !isFunc(c["tools"]) {
			return fmt.Errorf("%s: tools.%s.tools must be a function", path, bare)
		}
		cp := tool{full: full}
		if cp.params, err = schemaExport(path, "tools."+bare+".params", c["params"]); err != nil {
			return err
		}
		if cp.params.hasRef() {
			return fmt.Errorf("%s: tools.%s.params uses format %q: a worker holds no secrets", path, bare, formatRef)
		}
		proxies, _ := c["proxies"].([]any)
		for _, px := range proxies {
			s, _ := px.(string)
			if s != p.name && !strings.HasPrefix(s, p.name+"/") {
				return fmt.Errorf("%s: tools.%s.proxies: %v must equal %q or start with %q", path, bare, px, p.name, p.name+"/")
			}
			cp.proxies = append(cp.proxies, s)
		}
		p.tools = append(p.tools, cp)
	}
	sandbox, err := objectExport(m, path, "sandboxProxies")
	if err != nil {
		return err
	}
	for _, key := range sortedKeys(sandbox) {
		full, err := Proxy(p.name, key)
		if err != nil {
			return fmt.Errorf("%s: sandboxProxies: %w", path, err)
		}
		sp, ok := sandbox[key].(map[string]any)
		if !ok || (sp["env"] != nil && !isFunc(sp["env"])) {
			return fmt.Errorf("%s: sandboxProxies.%s must be an object with an env function", path, key)
		}
		hosts, err := hostsOf(sp["hosts"])
		if err != nil {
			return fmt.Errorf("%s: sandboxProxies.%s.hosts %w", path, key, err)
		}
		p.sandboxProxies = append(p.sandboxProxies, full)
		p.sandboxHosts = append(p.sandboxHosts, hosts)
		p.sandboxKeys = append(p.sandboxKeys, sandboxKey{key: key, hasEnv: sp["env"] != nil})
	}
	if m.Has("pluginSetup") {
		if !isFunc(m.Value("pluginSetup")) {
			return fmt.Errorf("%s: pluginSetup must be a function", path)
		}
		p.hasPluginSetup = true
	}
	return nil
}

// hostsOf reads the hosts of a sandbox proxy: absent is none, else an array
// of valid host names. The loader never changes a host.
func hostsOf(v any) ([]string, error) {
	if v == nil {
		return nil, nil
	}
	list, ok := v.([]any)
	if !ok {
		return nil, errors.New("must be an array of strings")
	}
	out := make([]string, 0, len(list))
	for _, e := range list {
		h, ok := e.(string)
		if !ok {
			return nil, errors.New("must be an array of strings")
		}
		if err := plugin.CheckHost(h); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, nil
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// minPollInterval is the shortest poll.interval.
const minPollInterval = 10 * time.Second

// loadPoll checks the poll, diff and fetch exports: poll needs diff, a
// plugin with hook and poll needs fetch, and diff and fetch mean nothing
// without poll. A string interval is checked here; a function is evaluated
// in Build.
func (p *scriptPlugin) loadPoll(m *script.Module, path string) error {
	if !m.Has("poll") {
		for _, n := range []string{"diff", "fetch"} {
			if m.Has(n) {
				return fmt.Errorf("%s: export %q needs the export \"poll\"", path, n)
			}
		}
		return nil
	}
	poll, err := objectExport(m, path, "poll")
	if err != nil {
		return err
	}
	if !isFunc(poll["run"]) {
		return fmt.Errorf("%s: poll.run must be a function", path)
	}
	if !m.Has("diff") {
		return fmt.Errorf("%s: export \"poll\" needs the export \"diff\"", path)
	}
	if m.Has("hook") && !m.Has("fetch") {
		return fmt.Errorf("%s: exports \"hook\" and \"poll\" need the export \"fetch\": a webhook names an entity without its data", path)
	}
	switch iv := poll["interval"].(type) {
	case string:
		d, err := parseInterval(iv)
		if err != nil {
			return fmt.Errorf("%s: poll.interval: %w", path, err)
		}
		p.pollInterval = d
	default:
		if !isFunc(iv) {
			return fmt.Errorf("%s: poll.interval must be a duration string or a function", path)
		}
	}
	return nil
}

func parseInterval(s string) (time.Duration, error) {
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("%q is not a duration", s)
	}
	if d < minPollInterval {
		return 0, fmt.Errorf("%q is under the minimum %s", s, minPollInterval)
	}
	return d, nil
}
