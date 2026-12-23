package dsl

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/robfig/cron/v3"

	"orc/internal/core"
)

var nodeIDRe = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// portExhausted is the engine port of nodes with a budget.
const portExhausted = "exhausted"

// isCycleBreaker reports whether a node type may close a cycle without a
// budget (rule 6): wait.
func isCycleBreaker(nodeType string) bool { return nodeType == "wait" }

// validator builds and validates one workflow file.
type validator struct {
	l     *Loader
	dc    *dirContext
	file  string
	probs []core.Problem
	// ownOn keeps the "on" written in each node, before merging defaults.
	ownOn map[string]map[string]string
	// onLines keeps the line of each on entry: node -> port -> line.
	onLines map[string]map[string]int
	nodes   map[string]core.NodeSpec
	// top keeps the line of each top-level key; resetLines the line of
	// each budget's reset_on; defaultLines the line of each defaults.on port.
	top          map[string]int
	resetLines   map[string]int
	defaultLines map[string]int
}

func (v *validator) add(line int, format string, args ...any) {
	v.probs = append(v.probs, core.Problem{File: v.file, Line: line, Message: fmt.Sprintf(format, args...)})
}

// build converts the YAML tree into a Workflow, checking keys and types
// (rule 1).
func (v *validator) build(root *ynode) core.Workflow {
	def := core.Workflow{}
	v.ownOn, v.onLines = map[string]map[string]string{}, map[string]map[string]int{}
	v.top, v.resetLines, v.defaultLines = map[string]int{}, map[string]int{}, map[string]int{}
	if !root.isMap {
		v.add(root.line, "workflow must be a mapping")
		return def
	}
	for _, p := range root.pairs {
		v.top[p.key] = p.line
		switch p.key {
		case "version":
			if n, ok := p.val.scalar.(float64); !ok || n != 1 {
				v.add(p.line, "version must be 1")
			}
			def.Version = 1
		case "name":
			def.Name = v.str(p, "name")
		case "title":
			def.Title = v.str(p, "title")
		case "trigger":
			def.Trigger = v.trigger(p)
		case "interrupt":
			def.Interrupt = v.interrupt(p)
		case "input":
			def.Input = v.mapping(p, "input")
		case "vars":
			def.Vars = v.mapping(p, "vars")
		case "labels":
			def.Labels = v.labels(p)
		case "skills":
			def.Skills = v.skills(p)
		case "budgets":
			def.Budgets = v.budgets(p)
		case "defaults":
			def.Defaults = v.defaults(p)
		case "workspace":
			def.Workspace = v.workspace(p, "workspace")
		case "sandbox":
			def.Sandbox = v.sandbox(p, "sandbox")
		case "output":
			def.Output = v.mapping(p, "output")
		case "nodes":
			def.Nodes = v.nodeList(p)
		default:
			v.add(p.line, "unknown key %q", p.key)
		}
	}
	for _, req := range []string{"version", "name", "nodes"} {
		if _, ok := root.get(req); !ok {
			v.add(root.line, "missing required key %q", req)
		}
	}
	want := strings.TrimSuffix(v.file, ".yaml")
	want = strings.TrimSuffix(want, ".yml")
	if n, ok := root.get("name"); ok && def.Name != "" && def.Name != want {
		v.add(n.line, "name %q must equal the file name %q", def.Name, want)
	}
	return def
}

func (v *validator) str(p ypair, what string) string {
	s, ok := p.val.scalar.(string)
	if !ok || p.val.isMap || p.val.isSeq {
		v.add(p.line, "%s must be a string", what)
	}
	return s
}

func (v *validator) mapping(p ypair, what string) map[string]any {
	if !p.val.isMap {
		v.add(p.line, "%s must be a mapping", what)
		return nil
	}
	m, _ := p.val.toAny().(map[string]any)
	return m
}

func (v *validator) stringMap(p ypair, what string) (map[string]string, map[string]int) {
	if !p.val.isMap {
		v.add(p.line, "%s must be a mapping", what)
		return nil, nil
	}
	out, lines := map[string]string{}, map[string]int{}
	for _, q := range p.val.pairs {
		out[q.key] = v.str(q, what+"."+q.key)
		lines[q.key] = q.line
	}
	return out, lines
}

func (v *validator) trigger(p ypair) *core.Trigger {
	if !p.val.isMap {
		v.add(p.line, "trigger must be a mapping")
		return nil
	}
	t := &core.Trigger{}
	var cronLine, tzLine, lockLine int
	for _, q := range p.val.pairs {
		switch q.key {
		case "on":
			t.On = v.str(q, "trigger.on")
			v.checkEventType(q.line, "trigger.on", t.On)
		case "match":
			t.Match = v.mapping(q, "trigger.match")
		case "lock":
			t.Lock = v.str(q, "trigger.lock")
			lockLine = q.line
		case "cron":
			t.Cron = v.str(q, "trigger.cron")
			v.checkCron(q.line, t.Cron)
			cronLine = q.line
		case "timezone":
			t.Timezone = v.str(q, "trigger.timezone")
			tzLine = q.line
			if t.Timezone != "" {
				if _, err := time.LoadLocation(t.Timezone); err != nil {
					v.add(q.line, "trigger.timezone: unknown timezone %q", t.Timezone)
				}
			}
		default:
			v.add(q.line, "unknown key %q in trigger", q.key)
		}
	}
	hasMatch := false
	for _, q := range p.val.pairs {
		hasMatch = hasMatch || q.key == "match"
	}
	switch {
	case t.Cron != "" && (t.On != "" || hasMatch):
		v.add(cronLine, "trigger.cron cannot be combined with trigger.on or trigger.match")
	case t.Cron == "" && cronLine == 0 && t.On == "":
		v.add(p.line, "trigger.on or trigger.cron is required")
	}
	if lockLine != 0 && cronLine != 0 {
		v.add(lockLine, "trigger.lock cannot be combined with trigger.cron")
	}
	if tzLine != 0 && cronLine == 0 {
		v.add(tzLine, "trigger.timezone needs trigger.cron")
	}
	return t
}

// checkCron validates a five-field cron expression (no seconds, no CRON_TZ=
// or TZ= prefix: the timezone is trigger.timezone).
func (v *validator) checkCron(line int, expr string) {
	if expr == "" {
		return
	}
	if strings.HasPrefix(expr, "CRON_TZ=") || strings.HasPrefix(expr, "TZ=") {
		v.add(line, "trigger.cron: use trigger.timezone instead of a CRON_TZ= prefix")
		return
	}
	if len(strings.Fields(expr)) != 5 {
		v.add(line, "trigger.cron: %q must have exactly 5 fields (descriptors such as @daily are not supported)", expr)
		return
	}
	if _, err := cron.ParseStandard(expr); err != nil {
		v.add(line, "trigger.cron: invalid expression %q: %v", expr, err)
	}
}

const interruptForm = "interrupt: {event: [{type: github.issue_closed, match: {author: humans}}]}"

// interrupt reads interrupt.event: a non-empty list of {type, match} with
// unique types and literal match values.
func (v *validator) interrupt(p ypair) []core.EventFilter {
	if !p.val.isMap {
		v.add(p.line, "interrupt must be a mapping: %s", interruptForm)
		return nil
	}
	var list *ynode
	for _, q := range p.val.pairs {
		if q.key != "event" {
			v.add(q.line, "unknown key %q in interrupt (only event is allowed)", q.key)
			continue
		}
		list = q.val
	}
	if list == nil {
		v.add(p.line, "interrupt.event is required: %s", interruptForm)
		return nil
	}
	if !list.isSeq || len(list.items) == 0 {
		v.add(p.line, "interrupt.event must be a non-empty list: %s", interruptForm)
		return nil
	}
	var out []core.EventFilter
	seen := map[string]bool{}
	for i, it := range list.items {
		if !it.isMap {
			v.add(it.line, "interrupt.event[%d] must be a mapping {type, match}: %s", i, interruptForm)
			continue
		}
		f := core.EventFilter{}
		for _, q := range it.pairs {
			switch q.key {
			case "type":
				f.Type = v.str(q, fmt.Sprintf("interrupt.event[%d].type", i))
			case "match":
				if !q.val.isMap {
					v.add(q.line, "interrupt.event[%d]: match must be a mapping", i)
					continue
				}
				f.Match, _ = q.val.toAny().(map[string]any)
				if w := templateIn(f.Match); w != "" {
					v.add(q.line, "interrupt.event[%d]: match.%s must be a literal, not a template", i, w)
				}
			default:
				v.add(q.line, "interrupt.event[%d]: unknown key %q (type, match)", i, q.key)
			}
		}
		v.checkEventType(it.line, fmt.Sprintf("interrupt.event[%d]", i), f.Type)
		switch {
		case f.Type == "":
			v.add(it.line, "interrupt.event[%d]: type is required", i)
		case seen[f.Type]:
			v.add(it.line, "interrupt.event[%d]: type %s appears twice", i, f.Type)
		}
		seen[f.Type] = true
		out = append(out, f)
	}
	return out
}

// templateIn returns the path of the first string holding "{{" in val, or "".
func templateIn(val any) string {
	switch t := val.(type) {
	case string:
		if strings.Contains(t, "{{") {
			return "(value)"
		}
	case []any:
		for _, x := range t {
			if w := templateIn(x); w != "" {
				return w
			}
		}
	case map[string]any:
		for _, k := range sortedKeys(t) {
			if w := templateIn(t[k]); w != "" {
				if w == "(value)" {
					return k
				}
				return k + "." + w
			}
		}
	}
	return ""
}

func (v *validator) labels(p ypair) []string {
	if !p.val.isSeq {
		v.add(p.line, "labels must be a list of strings")
		return nil
	}
	out := make([]string, 0, len(p.val.items))
	for _, it := range p.val.items {
		s, ok := it.scalar.(string)
		if !ok || it.isMap || it.isSeq || s == "" {
			v.add(it.line, "labels entries must be non-empty strings")
			continue
		}
		out = append(out, s)
	}
	return out
}

func (v *validator) skills(p ypair) []string {
	if !p.val.isSeq {
		v.add(p.line, "skills must be a list of skill names")
		return nil
	}
	out := make([]string, 0, len(p.val.items))
	for _, it := range p.val.items {
		s, ok := it.scalar.(string)
		if !ok || it.isMap || it.isSeq || !core.ValidSkillName(s) {
			v.add(it.line, "skills entries must be valid skill names")
			continue
		}
		out = append(out, s)
	}
	return out
}

func (v *validator) budgets(p ypair) map[string]core.Budget {
	if !p.val.isMap {
		v.add(p.line, "budgets must be a mapping")
		return nil
	}
	out := map[string]core.Budget{}
	for _, q := range p.val.pairs {
		b := core.Budget{}
		if !q.val.isMap {
			v.add(q.line, "budget %q must be a mapping {max, reset_on}", q.key)
			continue
		}
		for _, r := range q.val.pairs {
			switch r.key {
			case "max":
				n, ok := r.val.scalar.(float64)
				if !ok || n < 1 || n != float64(int(n)) {
					v.add(r.line, "budget %q: max must be a positive integer", q.key)
				}
				b.Max = int(n)
			case "reset_on":
				list, ok := stringList(r.val.toAny())
				if !ok {
					v.add(r.line, "budget %q: reset_on must be a list of node ids", q.key)
				}
				b.ResetOn = list
				v.resetLines[q.key] = r.line
			default:
				v.add(r.line, "unknown key %q in budget %q", r.key, q.key)
			}
		}
		if _, ok := q.val.get("max"); !ok {
			v.add(q.line, "budget %q: max is required", q.key)
		}
		out[q.key] = b
	}
	return out
}

func (v *validator) defaults(p ypair) core.Defaults {
	d := core.Defaults{}
	if !p.val.isMap {
		v.add(p.line, "defaults must be a mapping")
		return d
	}
	for _, q := range p.val.pairs {
		if q.key != "on" {
			v.add(q.line, "unknown key %q in defaults (only on is allowed)", q.key)
			continue
		}
		d.On, v.defaultLines = v.stringMap(q, "defaults.on")
	}
	return d
}

// sandbox checks a sandbox mapping: the key image is a template or an
// image name.
func (v *validator) sandbox(p ypair, what string) map[string]any {
	m := v.mapping(p, what)
	for _, q := range p.val.pairs {
		if q.key == "access" {
			v.access(q)
			continue
		}
		if q.key == "caches" {
			v.caches(q)
			continue
		}
		if q.key != "image" {
			v.add(q.line, "unknown key %q in sandbox", q.key)
			continue
		}
		s := v.str(q, "sandbox.image")
		if s != "" && !strings.Contains(s, "{{") && !core.ValidImageName(s) {
			v.add(q.line, "sandbox.image %q is not an image name (%s)", s, "lowercase letters, digits and -, at most 31 characters")
		}
	}
	return m
}

// access checks sandbox.access: a mapping from a proxy name to a mapping of
// settings (possibly empty).
func (v *validator) access(p ypair) {
	if !p.val.isMap {
		v.add(p.line, "sandbox.access must be a mapping of proxy names to settings")
		return
	}
	for _, q := range p.val.pairs {
		if q.key == "" {
			v.add(q.line, "sandbox.access has an empty proxy name")
			continue
		}
		if q.val.isMap {
			if settings, _ := q.val.toAny().(map[string]any); v.l.checks.Access != nil && !hasTemplate(settings) {
				if err := v.l.checks.Access(q.key, settings); err != nil {
					v.add(q.line, "sandbox.access.%s: %v", q.key, err)
				}
			}
			continue
		}
		v.add(q.line, "sandbox.access.%s must be a mapping of settings", q.key)
	}
}

// caches checks sandbox.caches: a template, or a mapping of cache names to
// paths. Literal names and paths are checked here; entries with a template
// are checked when the job is rendered.
func (v *validator) caches(p ypair) {
	if s, ok := p.val.scalar.(string); ok && !p.val.isMap && !p.val.isSeq {
		if !strings.Contains(s, "{{") {
			v.add(p.line, "sandbox.caches must be a mapping of cache names to paths or a template")
		}
		return
	}
	if !p.val.isMap {
		v.add(p.line, "sandbox.caches must be a mapping of cache names to paths or a template")
		return
	}
	literal := map[string]string{}
	for _, q := range p.val.pairs {
		path, ok := q.val.scalar.(string)
		if !ok || q.val.isMap || q.val.isSeq {
			v.add(q.line, "sandbox.caches.%s must be a path", q.key)
			continue
		}
		if strings.Contains(q.key, "{{") || strings.Contains(path, "{{") {
			continue
		}
		if err := core.ValidateCaches(map[string]string{q.key: path}); err != nil {
			v.add(q.line, "sandbox.caches: %v", err)
			continue
		}
		literal[q.key] = path
	}
	if err := core.ValidateCaches(literal); err != nil {
		v.add(p.line, "sandbox.caches: %v", err)
	}
}

// hasTemplate reports whether a string inside val holds a template.
func hasTemplate(val any) bool {
	switch t := val.(type) {
	case string:
		return strings.Contains(t, "{{")
	case []any:
		for _, e := range t {
			if hasTemplate(e) {
				return true
			}
		}
	case map[string]any:
		for _, e := range t {
			if hasTemplate(e) {
				return true
			}
		}
	}
	return false
}

func (v *validator) workspace(p ypair, what string) map[string]any {
	m := v.mapping(p, what)
	for _, q := range p.val.pairs {
		switch q.key {
		case "repo", "branch", "from":
			v.str(q, "workspace."+q.key)
		case "repos":
			if _, ok := q.val.scalar.(string); !ok && !q.val.isSeq {
				v.add(q.line, "workspace.repos must be a template or a list")
			}
			for _, it := range q.val.items {
				v.repoEntry(it)
			}
		case "mode":
			if s, _ := q.val.scalar.(string); s != "read-only" && s != "snapshot" {
				v.add(q.line, "workspace.mode must be read-only or snapshot")
			}
		default:
			v.add(q.line, "unknown key %q in workspace", q.key)
		}
	}
	return m
}

// repoEntry checks one workspace.repos entry: a repository name (or a
// template) or a mapping {repo, branch, from, mode}.
func (v *validator) repoEntry(n *ynode) {
	switch {
	case n.isSeq:
		v.add(n.line, "workspace.repos entry must be a repository or a mapping {repo, branch, from, mode}")
	case n.isMap:
		keys := map[string]bool{}
		for _, q := range n.pairs {
			keys[q.key] = true
			switch q.key {
			case "repo", "branch", "from":
				v.str(q, "workspace.repos entry "+q.key)
			case "mode":
				if s, _ := q.val.scalar.(string); s != "read-only" && s != "snapshot" {
					v.add(q.line, "workspace.repos entry mode must be read-only or snapshot")
				}
			default:
				v.add(q.line, "unknown key %q in workspace.repos entry", q.key)
			}
		}
		switch {
		case !keys["repo"]:
			v.add(n.line, "workspace.repos entry needs repo")
		case !keys["branch"] && !keys["mode"]:
			v.add(n.line, "workspace.repos entry needs a branch (writable) or mode: read-only")
		}
	default:
		if _, ok := n.scalar.(string); !ok {
			v.add(n.line, "workspace.repos entry must be a repository or a mapping {repo, branch, from, mode}")
		}
	}
}

func (v *validator) nodeList(p ypair) []core.NodeSpec {
	if !p.val.isMap || len(p.val.pairs) == 0 {
		v.add(p.line, "nodes must be a non-empty mapping")
		return nil
	}
	var out []core.NodeSpec
	for _, q := range p.val.pairs {
		out = append(out, v.node(q))
	}
	return out
}

func (v *validator) node(p ypair) core.NodeSpec {
	spec := core.NodeSpec{ID: p.key, Line: p.line, Lines: map[string]int{}, Attrs: map[string]any{}}
	if !p.val.isMap {
		v.add(p.line, "node %q must be a mapping", p.key)
		return spec
	}
	for _, q := range p.val.pairs {
		spec.Lines[q.key] = q.line
		switch q.key {
		case "type":
			spec.Type = v.str(q, fmt.Sprintf("node %q: type", p.key))
		case "on":
			own, lines := v.stringMap(q, fmt.Sprintf("node %q: on", p.key))
			v.ownOn[p.key], v.onLines[p.key] = own, lines
		case "budget":
			spec.Budget = v.str(q, fmt.Sprintf("node %q: budget", p.key))
		case "set":
			spec.Set = v.mapping(q, fmt.Sprintf("node %q: set", p.key))
		case "workspace":
			spec.Workspace = v.workspace(q, fmt.Sprintf("node %q: workspace", p.key))
		case "sandbox":
			if q.val.isMap {
				spec.Sandbox = v.sandbox(q, fmt.Sprintf("node %q: sandbox", p.key))
			} else {
				spec.Attrs[q.key] = q.val.toAny()
			}
		default:
			spec.Attrs[q.key] = q.val.toAny()
		}
	}
	if _, ok := p.val.get("type"); !ok {
		v.add(p.line, "node %q: missing required key \"type\"", p.key)
	}
	return spec
}

// validate runs rules 2-9 on a structurally valid workflow.
func (v *validator) validate(def *core.Workflow) {
	v.nodes = map[string]core.NodeSpec{}
	for _, n := range def.Nodes {
		if !nodeIDRe.MatchString(n.ID) {
			v.add(n.Line, "node id %q must match %s", n.ID, nodeIDRe)
		}
		v.nodes[n.ID] = n
	}
	v.checkBudgets(def)
	v.checkDefaults(def)
	for i, n := range def.Nodes {
		def.Nodes[i] = v.checkNode(def, n)
		v.nodes[n.ID] = def.Nodes[i]
	}
	v.checkInput(def)
	v.checkTemplates(def)
	if len(v.probs) == 0 && len(def.Nodes) > 0 {
		v.checkGraph(def)
	}
}

func (v *validator) checkBudgets(def *core.Workflow) {
	for _, name := range sortedKeys(def.Budgets) {
		for _, n := range def.Budgets[name].ResetOn {
			if _, ok := v.nodes[n]; !ok {
				v.add(v.resetLines[name], "budget %q: reset_on node %q does not exist", name, n)
			}
		}
	}
}

func (v *validator) checkDefaults(def *core.Workflow) {
	for _, port := range sortedKeys(def.Defaults.On) {
		if _, ok := v.nodes[def.Defaults.On[port]]; !ok {
			v.add(v.defaultLines[port], "defaults.on.%s: node %q does not exist", port, def.Defaults.On[port])
		}
	}
}

// checkNode runs rules 3 (type), 4 (ports) and 8 (budget) for one node
// and returns the node with on merged with defaults.
func (v *validator) checkNode(def *core.Workflow, n core.NodeSpec) core.NodeSpec {
	if n.Type == "" {
		return n // reported while building
	}
	typ, ok := v.l.types.Get(n.Type)
	if !ok {
		msg := fmt.Sprintf("node %q: unknown type %q", n.ID, n.Type)
		if v.l.unknownHint != nil {
			if h := v.l.unknownHint(n.Type); h != "" {
				msg += ": " + h
			}
		}
		v.add(n.Lines["type"], "%s", msg)
		return n
	}
	if n.Type == "wait" {
		for _, e := range eventEntries(n.Attrs["event"]) {
			t, _ := e["type"].(string)
			v.checkEventType(n.Lines["event"], fmt.Sprintf("node %q: event", n.ID), t)
		}
	}
	if caps, ok := n.Attrs["tools"].(map[string]any); ok && v.l.checks.Tool != nil {
		for _, name := range sortedKeys(caps) {
			if err := v.l.checks.Tool(name); err != nil {
				v.add(n.Lines["tools"], "node %q: tool %q: %v", n.ID, name, err)
			}
		}
	}
	own := v.ownOn[n.ID]
	n.On = own
	for _, p := range typ.Validate(n, &vctx{v: v, def: def}) {
		p.File = v.file
		v.probs = append(v.probs, p)
	}
	if n.Budget != "" {
		if _, ok := def.Budgets[n.Budget]; !ok {
			v.add(n.Lines["budget"], "node %q: budget %q does not exist", n.ID, n.Budget)
		}
	}
	ports := typ.Ports(n)
	if n.Budget != "" {
		ports = append(ports, portExhausted)
	}
	isPort := map[string]bool{}
	merged := map[string]string{}
	route := func(port string) (string, bool) {
		if t, ok := own[port]; ok {
			return t, true
		}
		t, ok := def.Defaults.On[port]
		return t, ok
	}
	for _, port := range ports {
		if isPort[port] {
			continue
		}
		isPort[port] = true
		if t, ok := route(port); ok {
			merged[port] = t
		} else {
			v.add(n.Line, "node %q: port %q is not connected", n.ID, port)
		}
	}
	// every node leaving through a port has interrupted (not an end):
	// optional, unconnected it ends the workflow run
	if len(ports) > 0 && !isPort[core.PortInterrupted] {
		isPort[core.PortInterrupted] = true
		if t, ok := route(core.PortInterrupted); ok {
			merged[core.PortInterrupted] = t
		}
	}
	for _, port := range sortedKeys(own) {
		line := v.onLines[n.ID][port]
		if !isPort[port] {
			v.add(line, "node %q: on.%s: type %s has no port %q", n.ID, port, n.Type, port)
			continue
		}
		if _, ok := v.nodes[own[port]]; !ok {
			v.add(line, "node %q: on.%s: node %q does not exist", n.ID, port, own[port])
		}
	}
	if len(merged) == 0 {
		merged = nil
	}
	n.On = merged
	return n
}

func (v *validator) checkInput(def *core.Workflow) {
	if def.Input == nil {
		return
	}
	if ref, ok := def.Input["$ref"].(string); ok {
		if _, exists := v.dc.files[ref]; !exists {
			v.add(v.top["input"], "input $ref %s does not exist", ref)
		}
		return
	}
	b, err := json.Marshal(def.Input)
	if err == nil {
		err = compileSchema("input", b)
	}
	if err != nil {
		v.add(v.top["input"], "input: %v", err)
	}
}

// checkTemplates compiles every template (rule 9) and checks node
// references (rule 7).
func (v *validator) checkTemplates(def *core.Workflow) {
	for _, n := range def.Nodes {
		for _, k := range sortedKeys(n.Attrs) {
			v.walk(n.Lines[k], fmt.Sprintf("node %q: %s", n.ID, k), n.Attrs[k])
		}
		v.walk(n.Lines["set"], fmt.Sprintf("node %q: set", n.ID), toAnyMap(n.Set))
		v.walk(n.Lines["workspace"], fmt.Sprintf("node %q: workspace", n.ID), toAnyMap(n.Workspace))
		v.walk(n.Lines["sandbox"], fmt.Sprintf("node %q: sandbox", n.ID), toAnyMap(n.Sandbox))
	}
	v.walk(v.top["sandbox"], "sandbox", toAnyMap(def.Sandbox))
	v.walk(v.top["output"], "output", toAnyMap(def.Output))
	v.checkTitle(def.Title)
	v.walk(v.top["workspace"], "workspace", toAnyMap(def.Workspace))
	if def.Trigger != nil {
		v.walk(v.top["trigger"], "trigger.match", toAnyMap(def.Trigger.Match))
		v.walk(v.top["trigger"], "trigger.lock", def.Trigger.Lock)
	}
}

// checkTitle compiles the title template; only input is in its scope.
func (v *validator) checkTitle(title string) {
	if !strings.Contains(title, "{{") {
		return
	}
	info, err := v.l.analyzer.CheckTemplate(title)
	if err != nil {
		v.add(v.top["title"], "title: %v", err)
		return
	}
	if len(info.NodeRefs) > 0 {
		v.add(v.top["title"], "title: only input is in scope, not nodes")
	}
}

func toAnyMap(m map[string]any) any {
	if m == nil {
		return nil
	}
	return m
}

func (v *validator) walk(line int, where string, val any) {
	switch t := val.(type) {
	case string:
		if !strings.Contains(t, "{{") {
			return
		}
		info, err := v.l.analyzer.CheckTemplate(t)
		if err != nil {
			v.add(line, "%s: %v", where, err)
			return
		}
		v.refs(line, where, info.NodeRefs)
	case []any:
		for i, x := range t {
			v.walk(line, fmt.Sprintf("%s[%d]", where, i), x)
		}
	case map[string]any:
		for _, k := range sortedKeys(t) {
			v.walk(line, where+"."+k, t[k])
		}
	}
}

func (v *validator) refs(line int, where string, refs []string) {
	for _, r := range refs {
		if _, ok := v.nodes[r]; !ok {
			v.add(line, "%s: reference to unknown node %q", where, r)
		}
	}
}

// checkGraph runs rules 5 (reachability) and 6 (cycles).
func (v *validator) checkGraph(def *core.Workflow) {
	first := def.Nodes[0].ID
	seen := map[string]bool{first: true}
	queue := []string{first}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, port := range sortedKeys(v.nodes[cur].On) {
			next := v.nodes[cur].On[port]
			if !seen[next] {
				seen[next] = true
				queue = append(queue, next)
			}
		}
	}
	for _, n := range def.Nodes {
		if !seen[n.ID] {
			v.add(n.Line, "node %q is not reachable from %q", n.ID, first)
		}
	}
	for _, cycle := range v.unguardedCycles(def) {
		v.add(v.nodes[cycle[0]].Line, "cycle without a budget or wait node: %s", strings.Join(append(cycle, cycle[0]), " -> "))
	}
}

// unguardedCycles returns the strongly connected components (with at
// least one worker) of the graph without budget and wait nodes, and without
// interrupted workers: a workflow run takes one at most once.
func (v *validator) unguardedCycles(def *core.Workflow) [][]string {
	guard := func(id string) bool {
		n := v.nodes[id]
		return n.Budget != "" || isCycleBreaker(n.Type)
	}
	index, low := map[string]int{}, map[string]int{}
	onStack := map[string]bool{}
	var stack []string
	var out [][]string
	counter := 0
	var strong func(id string)
	strong = func(id string) {
		index[id], low[id] = counter, counter
		counter++
		stack = append(stack, id)
		onStack[id] = true
		for _, port := range sortedKeys(v.nodes[id].On) {
			next := v.nodes[id].On[port]
			if guard(next) || port == core.PortInterrupted {
				continue
			}
			if _, ok := index[next]; !ok {
				strong(next)
				low[id] = min(low[id], low[next])
			} else if onStack[next] {
				low[id] = min(low[id], index[next])
			}
		}
		if low[id] != index[id] {
			return
		}
		var comp []string
		for {
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			onStack[top] = false
			comp = append(comp, top)
			if top == id {
				break
			}
		}
		if len(comp) > 1 || selfLoop(v.nodes[id]) {
			order := map[string]int{}
			for i, n := range def.Nodes {
				order[n.ID] = i
			}
			sort.Slice(comp, func(i, j int) bool { return order[comp[i]] < order[comp[j]] })
			out = append(out, comp)
		}
	}
	for _, n := range def.Nodes {
		if _, ok := index[n.ID]; !ok && !guard(n.ID) {
			strong(n.ID)
		}
	}
	return out
}

func selfLoop(n core.NodeSpec) bool {
	for port, t := range n.On {
		if t == n.ID && port != core.PortInterrupted {
			return true
		}
	}
	return false
}

// vctx is the core.ValidationContext handed to node types.
type vctx struct {
	v   *validator
	def *core.Workflow
}

func (c *vctx) File(path string) (string, bool) {
	src, ok := c.v.dc.files[path]
	return src, ok
}

func (c *vctx) WorkflowExists(name string) bool {
	return c.v.dc.defNames[name]
}

func (c *vctx) WorkflowNamesImage(name string) bool {
	return c.v.dc.imageNames[name]
}

func (c *vctx) Node(id string) (core.NodeSpec, bool) {
	n, ok := c.v.nodes[id]
	return n, ok
}

func (c *vctx) Script(spec core.NodeSpec, attr, code string) []core.Problem {
	line := spec.Lines[attr]
	info, err := c.v.l.analyzer.CheckScript(code)
	if err != nil {
		return []core.Problem{{File: c.v.file, Line: line, Message: fmt.Sprintf("node %q: %s: %v", spec.ID, attr, err)}}
	}
	var probs []core.Problem
	for _, r := range info.NodeRefs {
		if _, ok := c.v.nodes[r]; !ok {
			probs = append(probs, core.Problem{File: c.v.file, Line: line, Message: fmt.Sprintf("node %q: %s: reference to unknown node %q", spec.ID, attr, r)})
		}
	}
	return probs
}

// eventEntries returns the mapping entries of a wait's event list.
func eventEntries(v any) []map[string]any {
	list, _ := v.([]any)
	var out []map[string]any
	for _, e := range list {
		if m, ok := e.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}
