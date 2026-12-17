package scriptplugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"orc/internal/core"
	"orc/internal/script"
)

// pollInterval is poll.interval: the string checked at load, or the
// function evaluated with the config.
func (h *host) pollInterval() (time.Duration, error) {
	if h.p.pollInterval > 0 {
		return h.p.pollInterval, nil
	}
	v, _, err := h.invoke(context.Background(), "poll", []string{"interval"}, func(*env) []any { return nil })
	if err != nil {
		return 0, fmt.Errorf("plugin %s: poll.interval: %w", h.p.name, err)
	}
	s, ok := v.(string)
	if !ok {
		return 0, fmt.Errorf("plugin %s: poll.interval must return a duration string", h.p.name)
	}
	d, err := parseInterval(s)
	if err != nil {
		return 0, fmt.Errorf("plugin %s: poll.interval: %w", h.p.name, err)
	}
	return d, nil
}

// normJSON turns a value a script returned into plain JSON values.
func normJSON(v any) (any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("not JSON: %w", err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("not JSON: %w", err)
	}
	return out, nil
}

// scriptSource is the core.Source of a plugin with poll. Changed runs
// poll.run and returns the refs of its entities; their data waits for Fetch.
// The cursor of a script lives in memory, so a restart polls from null: the
// poller's own cursor has only a name and a time.
type scriptSource struct {
	host *host

	mu     sync.Mutex
	cursor any
	// latest is the data of the entities of the latest poll, by ref, taken
	// by the Fetch of that ref.
	latest map[core.EntityRef]map[string]any
}

var _ core.Source = (*scriptSource)(nil)

// Changed runs poll.run. A throw is returned as an error and keeps the
// cursor: it is returned as it came and the script's own is not advanced.
func (s *scriptSource) Changed(ctx context.Context, since core.PollCursor) ([]core.EntityRef, core.PollCursor, error) {
	h := s.host
	s.mu.Lock()
	cursor := s.cursor
	s.mu.Unlock()
	v, _, err := h.invoke(ctx, "poll", []string{"run"}, func(e *env) []any {
		return []any{script.ReadOnly(cursor), map[string]any{"fetch": e.fetchFn()}}
	})
	if err != nil {
		h.logger.Warn("script plugin poll failed", "plugin", h.p.name, "error", err)
		return nil, since, fmt.Errorf("poll.run of the plugin %s: %w", h.p.name, err)
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, since, fmt.Errorf("poll.run of the plugin %s must return {entities, cursor}", h.p.name)
	}
	list, _ := m["entities"].([]any)
	var refs []core.EntityRef
	latest := map[core.EntityRef]map[string]any{}
	for i, raw := range list {
		o, ok := raw.(map[string]any)
		if !ok {
			return nil, since, fmt.Errorf("poll.run of the plugin %s: entities[%d] must be an object", h.p.name, i)
		}
		ref, err := h.entityRef(o)
		if err != nil {
			return nil, since, fmt.Errorf("poll.run of the plugin %s: entities[%d]: %w", h.p.name, i, err)
		}
		data, err := eventData(o["data"])
		if err != nil {
			return nil, since, fmt.Errorf("poll.run of the plugin %s: entities[%d]: %w", h.p.name, i, err)
		}
		if _, dup := latest[ref]; !dup {
			refs = append(refs, ref)
		}
		latest[ref] = data
	}
	next, err := normJSON(m["cursor"])
	if err != nil {
		return nil, since, fmt.Errorf("poll.run of the plugin %s: cursor: %w", h.p.name, err)
	}
	s.mu.Lock()
	s.cursor, s.latest = next, latest
	s.mu.Unlock()
	at := since.At
	if h.clock != nil {
		at = h.clock.Now()
	}
	return refs, core.PollCursor{Name: since.Name, At: at}, nil
}

// entityRef reads {kind, id} of an entity.
func (h *host) entityRef(o map[string]any) (core.EntityRef, error) {
	kind, _ := o["kind"].(string)
	id, _ := o["id"].(string)
	if kind == "" || id == "" {
		return core.EntityRef{}, errors.New("kind and id must be non-empty strings")
	}
	return core.EntityRef{Source: h.p.sourceName(), Kind: kind, ID: id}, nil
}

// Webhook runs hook, which verifies the delivery and names entities.
func (s *scriptSource) Webhook(ctx context.Context, headers map[string][]string, body []byte) ([]core.EntityRef, error) {
	h := s.host
	if !h.p.module.Has("hook") || (h.p.extension && h.hookSecret == "") {
		return nil, fmt.Errorf("plugin %s has no webhook: %w", h.p.sourceName(), core.ErrUnauthorized)
	}
	if len(body) > maxHookBody {
		return nil, fmt.Errorf("webhook body over %d bytes", maxHookBody)
	}
	lower := map[string]any{}
	for k, vs := range headers {
		if len(vs) > 0 {
			lower[strings.ToLower(k)] = vs[0]
		}
	}
	v, _, err := h.invoke(ctx, "hook", nil, func(e *env) []any {
		return []any{e.hookArg(map[string]any{
			"method": "POST", "path": "/hooks/" + h.p.sourceName(), "headers": lower, "body": string(body),
		})}
	})
	if err != nil {
		return nil, fmt.Errorf("hook of the plugin %s: %w", h.p.name, err)
	}
	m, ok := v.(map[string]any)
	if v != nil && !ok {
		return nil, errors.New("hook must return an object")
	}
	if _, has := m["events"]; has {
		return nil, fmt.Errorf("hook of the plugin %s returned events: with poll exported it returns entities", h.p.name)
	}
	var status int
	switch st := m["status"].(type) {
	case nil:
	case int64:
		status = int(st)
	case float64:
		status = int(st)
	default:
		return nil, errors.New("hook: status must be a number")
	}
	switch {
	case status == 401:
		return nil, fmt.Errorf("hook of the plugin %s: %w", h.p.name, core.ErrUnauthorized)
	case status >= 400:
		msg, _ := m["message"].(string)
		return nil, fmt.Errorf("hook of the plugin %s: status %d: %s", h.p.name, status, msg)
	case status != 0:
		return nil, nil
	}
	list, _ := m["entities"].([]any)
	refs := make([]core.EntityRef, 0, len(list))
	for i, raw := range list {
		o, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("hook: entities[%d] must be an object", i)
		}
		ref, err := h.entityRef(o)
		if err != nil {
			return nil, fmt.Errorf("hook: entities[%d]: %w", i, err)
		}
		refs = append(refs, ref)
	}
	return refs, nil
}

// Fetch takes the data the latest poll returned for the ref, or else asks
// the fetch export.
func (s *scriptSource) Fetch(ctx context.Context, ref core.EntityRef) (core.EntitySnapshot, error) {
	h := s.host
	snap := core.EntitySnapshot{Ref: ref}
	if h.clock != nil {
		snap.TakenAt = h.clock.Now()
	}
	s.mu.Lock()
	data, ok := s.latest[ref]
	delete(s.latest, ref)
	s.mu.Unlock()
	if ok {
		snap.Data = data
		return snap, nil
	}
	if !h.p.module.Has("fetch") {
		return snap, fmt.Errorf("plugin %s: entity %s %s is not in the latest poll: %w", h.p.name, ref.Kind, ref.ID, core.ErrNotFound)
	}
	v, _, err := h.invoke(ctx, "fetch", nil, func(e *env) []any {
		return []any{script.ReadOnly(map[string]any{"kind": ref.Kind, "id": ref.ID}), map[string]any{"fetch": e.fetchFn()}}
	})
	if err != nil {
		return snap, fmt.Errorf("fetch of the plugin %s: %w", h.p.name, err)
	}
	m, ok := v.(map[string]any)
	if !ok {
		return snap, fmt.Errorf("fetch of the plugin %s must return {data}", h.p.name)
	}
	if snap.Data, err = eventData(m["data"]); err != nil {
		return snap, fmt.Errorf("fetch of the plugin %s: %w", h.p.name, err)
	}
	return snap, nil
}

// Subscribed names no entity: a script plugin has none to refresh.
func (s *scriptSource) Subscribed([]core.Subscription) []core.EntityRef { return nil }

// scriptDiffer is the core.Differ over the diff export.
type scriptDiffer struct{ host *host }

var _ core.Differ = (*scriptDiffer)(nil)

func snapshotValue(snap core.EntitySnapshot) map[string]any {
	data := snap.Data
	if data == nil {
		data = map[string]any{}
	}
	return map[string]any{"kind": snap.Ref.Kind, "id": snap.Ref.ID, "data": data}
}

// Diff calls diff(prev, cur), with prev null for a new entity. diff gets no
// config, fetch or secret.
func (d *scriptDiffer) Diff(prev *core.EntitySnapshot, cur core.EntitySnapshot) ([]core.Event, error) {
	h := d.host
	var p any
	if prev != nil {
		p = snapshotValue(*prev)
	}
	v, err := h.p.module.CallPath(context.Background(), jsTimeout, "diff", nil, nil, script.ReadOnly(p), script.ReadOnly(snapshotValue(cur)))
	if err != nil {
		return nil, fmt.Errorf("diff of the plugin %s: %w", h.p.name, err)
	}
	if v == nil {
		return nil, nil
	}
	list, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("diff of the plugin %s must return a list of events", h.p.name)
	}
	var out []core.Event
	for i, raw := range list {
		o, _ := raw.(map[string]any)
		bare, _ := o["type"].(string)
		key := fmt.Sprintf("%s:%s:%s:%s", h.p.sourceName(), cur.Ref.Kind, cur.Ref.ID, bare)
		ev, err := h.event(raw, fmt.Sprintf("diff of the plugin %s: events[%d]", h.p.name, i), key)
		if err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, nil
}
