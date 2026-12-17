package scriptplugin

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"orc/internal/core"
)

// maxHookBody is the largest webhook body a script hook reads.
const maxHookBody = 1 << 20

// scriptHook is the core.EventHook over the hook export of a plugin without
// poll: hook(cfg, {method, path, headers, body, secret, hmacSha256}) returns
// {status, message, events}, which is a core.HookResult.
type scriptHook struct{ host *host }

var _ core.EventHook = (*scriptHook)(nil)

func (s *scriptHook) ServeHook(w http.ResponseWriter, r *http.Request, _ string) core.HookResult {
	h := s.host
	if h.p.extension && h.hookSecret == "" {
		return core.HookResult{Status: http.StatusUnauthorized, Message: "the plugin has no webhook secret"}
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxHookBody))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return core.HookResult{Status: http.StatusRequestEntityTooLarge, Message: fmt.Sprintf("body over %d bytes", maxHookBody)}
		}
		return core.HookResult{Status: http.StatusBadRequest, Message: "cannot read the body"}
	}
	v, _, err := h.invoke(r.Context(), "hook", nil, func(e *env) []any {
		return []any{e.hookArg(map[string]any{
			"method": r.Method, "path": r.URL.Path, "headers": lowerHeaders(r.Header), "body": string(body),
		})}
	})
	if err != nil {
		h.logger.Warn("script plugin hook failed", "plugin", h.p.name, "error", err)
		return core.HookResult{Status: http.StatusInternalServerError, Message: "the hook of the plugin failed"}
	}
	res, err := h.hookResult(v, body)
	if err != nil {
		h.logger.Warn("script plugin hook result", "plugin", h.p.name, "error", err)
		return core.HookResult{Status: http.StatusInternalServerError, Message: "the hook of the plugin failed"}
	}
	return res
}

// hookResult reads {status, message, events} the hook returned. Event types
// are bare and get the plugin's name; subjects are the script's own.
func (h *host) hookResult(v any, body []byte) (core.HookResult, error) {
	m, ok := v.(map[string]any)
	if v != nil && !ok {
		return core.HookResult{}, errors.New("hook must return an object")
	}
	var res core.HookResult
	switch st := m["status"].(type) {
	case nil:
	case int64:
		res.Status = int(st)
	case float64:
		res.Status = int(st)
	default:
		return core.HookResult{}, errors.New("hook: status must be a number")
	}
	if res.Status < 0 || res.Status > 599 {
		return core.HookResult{}, fmt.Errorf("hook: status %d is not an HTTP status", res.Status)
	}
	if msg, ok := m["message"].(string); ok {
		res.Message = msg
	}
	if res.Status != 0 {
		return res, nil
	}
	evs, _ := m["events"].([]any)
	sum := sha256.Sum256(body)
	for i, raw := range evs {
		ev, err := h.event(raw, fmt.Sprintf("events[%d]", i), fmt.Sprintf("%s:%s:%d", h.p.name, hex.EncodeToString(sum[:]), i))
		if err != nil {
			return core.HookResult{}, fmt.Errorf("hook: %w", err)
		}
		res.Events = append(res.Events, ev)
	}
	return res, nil
}

// event reads {type, subject, data, dedupeKey?} a script returned; the type
// is bare and gets the plugin's name, the subject is the script's own. A
// missing dedupeKey is defaultKey.
func (h *host) event(raw any, what, defaultKey string) (core.Event, error) {
	o, ok := raw.(map[string]any)
	if !ok {
		return core.Event{}, fmt.Errorf("%s must be an object", what)
	}
	bare, _ := o["type"].(string)
	full, err := EventType(h.p.name, bare)
	if err != nil {
		return core.Event{}, fmt.Errorf("%s: %w", what, err)
	}
	subject, _ := o["subject"].(string)
	data, err := eventData(o["data"])
	if err != nil {
		return core.Event{}, fmt.Errorf("%s: %w", what, err)
	}
	key, _ := o["dedupeKey"].(string)
	if key == "" {
		key = defaultKey
	}
	ev := core.Event{Type: full, Subject: subject, Data: data, DedupeKey: key}
	if h.clock != nil {
		ev.At = h.clock.Now()
	}
	return ev, nil
}

// eventData normalizes the data of an event to plain JSON values.
func eventData(v any) (map[string]any, error) {
	if v == nil {
		return map[string]any{}, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("data is not JSON: %w", err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil || out == nil {
		return nil, errors.New("data must be an object")
	}
	return out, nil
}
