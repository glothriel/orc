package events

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"orc/internal/core"
)

// HookTokenHeader carries the part of the webhook path after the source
// name (/hooks/jira/<token>) to core.Source.Webhook.
const HookTokenHeader = "X-Orc-Hook-Token"

// maxWebhookBody limits a webhook delivery.
const maxWebhookBody = 25 << 20

// Webhooks serves POST /hooks/<source>[/<token>]: the source verifies the
// delivery and returns entity references, which are enqueued; the answer
// is 202 right after Enqueue, 401 for a bad signature or token.
type Webhooks struct {
	sources core.Lookup[core.Source]
	queue   Enqueuer
	logger  *slog.Logger
}

// NewWebhooks returns the webhook handler.
func NewWebhooks(sources core.Lookup[core.Source], queue Enqueuer, logger *slog.Logger) *Webhooks {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Webhooks{sources: sources, queue: queue, logger: logger}
}

func (h *Webhooks) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name, token, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/hooks/"), "/")
	src, ok := h.sources.Get(name)
	if !ok {
		http.NotFound(w, r)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxWebhookBody))
	if err != nil {
		http.Error(w, "read body", http.StatusBadRequest)
		return
	}
	headers := r.Header.Clone()
	headers.Del(HookTokenHeader)
	if token != "" {
		headers.Set(HookTokenHeader, token)
	}
	refs, err := src.Webhook(r.Context(), headers, body)
	switch {
	case errors.Is(err, core.ErrUnauthorized):
		h.logger.Warn("webhook rejected", "source", name)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	case err != nil:
		h.logger.Warn("webhook invalid", "source", name, "err", err)
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	for _, ref := range refs {
		h.queue.Enqueue(ref)
	}
	w.WriteHeader(http.StatusAccepted)
}
