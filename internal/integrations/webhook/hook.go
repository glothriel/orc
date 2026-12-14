package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"orc/internal/core"
	"orc/internal/secret"
)

// maxIdempotencyKey is the longest Idempotency-Key header, in bytes.
const maxIdempotencyKey = 255

// signaturePrefix starts the value of X-Orc-Signature.
const signaturePrefix = "sha256="

// hook is the event hook of /hooks/webhook/<endpoint>.
type hook struct {
	endpoints map[string]bool
	max       int64
	origins   []string
	secrets   map[string]string
	clock     core.Clock
	resolve   *secret.Resolver
}

var _ core.EventHook = (*hook)(nil)

// ServeHook answers one request: CORS headers first, then the endpoint, the
// method, the body, the signature and the JSON object it carries.
func (h *hook) ServeHook(w http.ResponseWriter, r *http.Request, rest string) core.HookResult {
	h.cors(w, r)
	if !h.endpoints[rest] {
		return core.HookResult{Status: http.StatusNotFound, Message: "unknown endpoint"}
	}
	switch r.Method {
	case http.MethodOptions:
		if len(h.origins) > 0 && slices.Contains(h.origins, r.Header.Get("Origin")) {
			w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Idempotency-Key, X-Orc-Signature")
			w.Header().Set("Access-Control-Max-Age", "86400")
		}
		return core.HookResult{Status: http.StatusNoContent}
	case http.MethodPost:
	default:
		w.Header().Set("Allow", "POST, OPTIONS")
		return core.HookResult{Status: http.StatusMethodNotAllowed, Message: "method not allowed"}
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, h.max))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return core.HookResult{Status: http.StatusRequestEntityTooLarge, Message: fmt.Sprintf("body over %d bytes", h.max)}
		}
		return core.HookResult{Status: http.StatusBadRequest, Message: "cannot read the body"}
	}
	if ref, ok := h.secrets[rest]; ok {
		if res := h.verify(r.Context(), ref, r.Header.Get("X-Orc-Signature"), body); res != nil {
			return *res
		}
	}
	key := r.Header.Get("Idempotency-Key")
	if len(key) > maxIdempotencyKey {
		return core.HookResult{Status: http.StatusBadRequest, Message: fmt.Sprintf("Idempotency-Key over %d bytes", maxIdempotencyKey)}
	}
	var data map[string]any
	if err := json.Unmarshal(body, &data); err != nil || data == nil {
		return core.HookResult{Status: http.StatusBadRequest, Message: "the body must be a JSON object"}
	}
	data["endpoint"] = rest
	if key == "" {
		sum := sha256.Sum256(body)
		key = hex.EncodeToString(sum[:])
	}
	return core.HookResult{Events: []core.Event{{
		Type:      EventReceived,
		Subject:   Name + ":" + rest,
		Data:      data,
		DedupeKey: Name + ":" + rest + ":" + key,
		At:        h.clock.Now(),
	}}}
}

// cors sets the headers every answer to a listed origin carries.
func (h *hook) cors(w http.ResponseWriter, r *http.Request) {
	if len(h.origins) == 0 {
		return
	}
	w.Header().Add("Vary", "Origin")
	if o := r.Header.Get("Origin"); o != "" && slices.Contains(h.origins, o) {
		w.Header().Set("Access-Control-Allow-Origin", o)
	}
}

// verify checks X-Orc-Signature against the secret, resolved now. It returns
// nil when the signature is right.
func (h *hook) verify(ctx context.Context, ref, header string, body []byte) *core.HookResult {
	key, err := h.resolve.Resolve(ctx, ref)
	if err != nil {
		return &core.HookResult{Status: http.StatusInternalServerError, Message: "cannot resolve the secret of the endpoint"}
	}
	got, ok := strings.CutPrefix(header, signaturePrefix)
	sig, err := hex.DecodeString(got)
	if !ok || err != nil {
		return &core.HookResult{Status: http.StatusUnauthorized, Message: "missing or wrong signature"}
	}
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write(body)
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return &core.HookResult{Status: http.StatusUnauthorized, Message: "missing or wrong signature"}
	}
	return nil
}
