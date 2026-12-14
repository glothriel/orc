package plugin

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"

	"orc/internal/core"
	"orc/internal/secret"
)

// reserved reports the names core owns; a plugin may not take one.
func reserved(name string) bool {
	return name == "chat" || name == "git" || name == "repos" || name == secret.EnvStore
}

// Registry holds the registered plugins by name.
type Registry struct {
	mu      sync.RWMutex
	plugins map[string]Plugin
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{plugins: map[string]Plugin{}}
}

// Add registers p. The name must be non-empty, not a core name and unique.
func (r *Registry) Add(p Plugin) error {
	name := p.Name()
	if name == "" {
		return fmt.Errorf("plugin: empty name: %w", core.ErrInvalidWorkflow)
	}
	if reserved(name) {
		return fmt.Errorf("plugin %q: name is reserved by core", name)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.plugins[name]; ok {
		return fmt.Errorf("plugin %q: %w", name, core.ErrAlreadyExists)
	}
	r.plugins[name] = p
	return nil
}

// Get returns the plugin of a name.
func (r *Registry) Get(name string) (Plugin, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.plugins[name]
	return p, ok
}

// Names returns the registered names, sorted.
func (r *Registry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.plugins))
	for n := range r.plugins {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Check reports the first thing c contributes outside the plugin's name,
// and an invalid UI entry. It returns a Contribution whose source and
// differ are wrapped to enforce the name at run time.
func Check(name string, c Contribution) (Contribution, error) {
	if (c.Source == nil) != (c.Differ == nil) {
		return c, fmt.Errorf("plugin %q: source and differ are contributed together", name)
	}
	if c.SecretStore != nil && name == secret.EnvStore {
		return c, fmt.Errorf("plugin %q: the store %q is built in", name, secret.EnvStore)
	}
	for t := range c.NodeTypes {
		if !strings.HasPrefix(t, name+".") {
			return c, fmt.Errorf("plugin %q: node type %q must start with %q", name, t, name+".")
		}
	}
	declared := make(map[string]bool, len(c.EventTypes))
	for _, t := range c.EventTypes {
		if !strings.HasPrefix(t, name+".") {
			return c, fmt.Errorf("plugin %q: event type %q must start with %q", name, t, name+".")
		}
		declared[t] = true
	}
	for k := range c.ScriptFunctions {
		if !strings.HasPrefix(k, name+".") {
			return c, fmt.Errorf("plugin %q: script function %q must start with %q", name, k, name+".")
		}
	}
	proxyNames := append([]string(nil), c.ProxyNames...)
	for n := range c.Proxies {
		proxyNames = append(proxyNames, n)
	}
	for _, n := range proxyNames {
		if err := checkProxyName(name, n); err != nil {
			return c, err
		}
	}
	for n, sk := range c.Skills {
		if n != name && !strings.HasPrefix(n, name+"-") {
			return c, fmt.Errorf("plugin %q: skill %q must equal %q or start with %q", name, n, name, name+"-")
		}
		if err := core.CheckSkill(n, sk.Files, true); err != nil {
			return c, fmt.Errorf("plugin %q: skill %q: %w", name, n, err)
		}
	}
	for _, e := range c.UI {
		if e.System != name {
			return c, fmt.Errorf("plugin %q: ui system %q must equal the plugin name", name, e.System)
		}
		if err := core.ValidateUIEntry(e); err != nil {
			return c, fmt.Errorf("plugin %q: %w", name, err)
		}
	}
	for i, d := range c.Describers {
		c.Describers[i] = &namedDescriber{name: name, inner: d}
	}
	if c.Source != nil {
		c.Source = &namedSource{name: name, inner: c.Source}
		c.Differ = &namedDiffer{name: name, inner: c.Differ, declared: declared}
	}
	if c.Hook != nil {
		c.Hook = &namedHook{name: name, inner: c.Hook, declared: declared}
	}
	if c.Listen != nil {
		c.Listen = namedListen(name, c.Listen)
	}
	return c, nil
}

// namedListen wraps listen so that references of another source than name
// are dropped and logged.
func namedListen(name string, listen func(context.Context, func(core.EntityRef)) error) func(context.Context, func(core.EntityRef)) error {
	return func(ctx context.Context, enqueue func(core.EntityRef)) error {
		return listen(ctx, func(ref core.EntityRef) {
			if ref.Source != name {
				slog.Warn("plugin listener: dropped an entity of another source", "plugin", name, "source", ref.Source)
				return
			}
			enqueue(ref)
		})
	}
}

// checkProxyName reports a proxy name that is neither the plugin's name nor
// starts with "<name>-".
func checkProxyName(plugin, proxy string) error {
	if proxy != plugin && !strings.HasPrefix(proxy, plugin+"-") {
		return fmt.Errorf("plugin %q: proxy %q must equal %q or start with %q", plugin, proxy, plugin, plugin+"-")
	}
	return nil
}

// CheckProxyClashes reports a proxy name provided by two plugins, or by a
// plugin and the hand-written proxies. byPlugin maps a plugin to its proxy
// names; handWritten are the names of the hand-written proxies.
func CheckProxyClashes(byPlugin map[string][]string, handWritten []string) error {
	owner := map[string]string{}
	for _, n := range handWritten {
		owner[n] = "a hand-written proxy"
	}
	plugins := make([]string, 0, len(byPlugin))
	for p := range byPlugin {
		plugins = append(plugins, p)
	}
	sort.Strings(plugins)
	for _, p := range plugins {
		names := append([]string(nil), byPlugin[p]...)
		sort.Strings(names)
		for _, n := range names {
			who := fmt.Sprintf("plugin %q", p)
			if prev, ok := owner[n]; ok {
				return fmt.Errorf("proxy %q of %s clashes with %s", n, who, prev)
			}
			owner[n] = who
		}
	}
	return nil
}

// Build builds the named plugin and checks its contribution (see Check);
// the plugin is built with deps and cfg.
func (r *Registry) Build(name string, deps PluginDeps, cfg Decoder) (Contribution, error) {
	p, ok := r.Get(name)
	if !ok {
		return Contribution{}, fmt.Errorf("plugin %q: %w", name, core.ErrNotFound)
	}
	c, err := p.Build(deps, cfg)
	if err != nil {
		return Contribution{}, err
	}
	return Check(name, c)
}

// namedSource errors on an EntityRef of another source.
type namedSource struct {
	name  string
	inner core.Source
}

func (s *namedSource) check(refs []core.EntityRef) error {
	for _, ref := range refs {
		if ref.Source != s.name {
			return fmt.Errorf("plugin %q: source returned an entity of source %q", s.name, ref.Source)
		}
	}
	return nil
}

func (s *namedSource) Changed(ctx context.Context, since core.PollCursor) ([]core.EntityRef, core.PollCursor, error) {
	refs, cur, err := s.inner.Changed(ctx, since)
	if err != nil {
		return nil, cur, err
	}
	return refs, cur, s.check(refs)
}

func (s *namedSource) Subscribed(subs []core.Subscription) []core.EntityRef {
	refs := s.inner.Subscribed(subs)
	if err := s.check(refs); err != nil {
		return nil
	}
	return refs
}

func (s *namedSource) Webhook(ctx context.Context, headers map[string][]string, body []byte) ([]core.EntityRef, error) {
	refs, err := s.inner.Webhook(ctx, headers, body)
	if err != nil {
		return nil, err
	}
	return refs, s.check(refs)
}

// Challenge passes a webhook URL challenge (Slack's url_verification, see
// events.WebhookChallenger) to the inner source; a source without
// challenges answers none.
func (s *namedSource) Challenge(headers map[string][]string, body []byte) ([]byte, bool, error) {
	c, ok := s.inner.(interface {
		Challenge(map[string][]string, []byte) ([]byte, bool, error)
	})
	if !ok {
		return nil, false, nil
	}
	return c.Challenge(headers, body)
}

func (s *namedSource) Fetch(ctx context.Context, ref core.EntityRef) (core.EntitySnapshot, error) {
	snap, err := s.inner.Fetch(ctx, ref)
	if err != nil {
		return snap, err
	}
	if err := s.check([]core.EntityRef{snap.Ref}); err != nil {
		return core.EntitySnapshot{}, err
	}
	return snap, nil
}

// namedDiffer errors on an event whose subject lacks the plugin's prefix or
// whose type is not declared.
type namedDiffer struct {
	name  string
	inner core.Differ
	// declared are the event types of the plugin.
	declared map[string]bool
}

func (d *namedDiffer) Diff(prev *core.EntitySnapshot, cur core.EntitySnapshot) ([]core.Event, error) {
	evs, err := d.inner.Diff(prev, cur)
	if err != nil {
		return nil, err
	}
	for _, ev := range evs {
		if !d.declared[ev.Type] {
			return nil, fmt.Errorf("plugin %q: differ emitted undeclared event type %q", d.name, ev.Type)
		}
		if !strings.HasPrefix(ev.Subject, d.name+":") {
			return nil, fmt.Errorf("plugin %q: differ emitted event %q with subject %q outside %q", d.name, ev.Type, ev.Subject, d.name+":")
		}
	}
	return evs, nil
}

// namedDescriber drops a description whose link is of another system than
// the plugin.
type namedDescriber struct {
	name  string
	inner core.EventDescriber
}

func (d *namedDescriber) DescribeEvent(f core.EventFilter) (core.EventDescription, bool) {
	desc, ok := d.inner.DescribeEvent(f)
	if !ok || (desc.Link != nil && desc.Link.System != d.name) {
		return core.EventDescription{}, false
	}
	return desc, true
}

// namedHook answers 500 and publishes nothing when the hook returns an event
// whose subject lacks the plugin's prefix or whose type is not declared.
type namedHook struct {
	name  string
	inner core.EventHook
	// declared are the event types of the plugin.
	declared map[string]bool
}

func (h *namedHook) ServeHook(w http.ResponseWriter, r *http.Request, rest string) core.HookResult {
	res := h.inner.ServeHook(w, r, rest)
	if res.Status != 0 {
		return res
	}
	for _, ev := range res.Events {
		if !h.declared[ev.Type] {
			return core.HookResult{Status: http.StatusInternalServerError, Message: fmt.Sprintf("plugin %q: hook emitted undeclared event type %q", h.name, ev.Type)}
		}
		if !strings.HasPrefix(ev.Subject, h.name+":") {
			return core.HookResult{Status: http.StatusInternalServerError, Message: fmt.Sprintf("plugin %q: hook emitted event %q with subject %q outside %q", h.name, ev.Type, ev.Subject, h.name+":")}
		}
	}
	return res
}
