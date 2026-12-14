package events

import (
	"context"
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

// WebhookChallenger is optionally implemented by sources whose service
// verifies the webhook URL with a challenge (Slack url_verification).
type WebhookChallenger interface {
	// Challenge reports whether the delivery is a challenge; ok means the
	// answer is written with 200 instead of enqueueing. An error wrapping
	// core.ErrUnauthorized gives 401, any other error 400.
	Challenge(headers map[string][]string, body []byte) (answer []byte, ok bool, err error)
}

// Webhooks serves POST /hooks/<source>[/<token>]: the source verifies the
// delivery and returns entity references, which are enqueued; the answer
// is 202 right after Enqueue, 401 for a bad signature or token.
type Webhooks struct {
	sources core.Lookup[core.Source]
	hooks   core.Lookup[core.EventHook]
	pub     HookPublisher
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

// HookPublisher publishes the events of an event hook that something takes.
type HookPublisher interface {
	Publish(ctx context.Context, ev core.Event) error
	Takes(ctx context.Context, ev core.Event) (bool, error)
}

// WithHooks makes the handler serve the event hooks first: a request to
// /hooks/<name> of a registered hook goes to it, any method. Other names
// take the source path.
func (h *Webhooks) WithHooks(hooks core.Lookup[core.EventHook], pub HookPublisher) *Webhooks {
	h.hooks, h.pub = hooks, pub
	return h
}

func (h *Webhooks) serveHook(w http.ResponseWriter, r *http.Request, name, rest string) bool {
	if h.hooks == nil || h.pub == nil {
		return false
	}
	hook, ok := h.hooks.Get(name)
	if !ok {
		return false
	}
	res := hook.ServeHook(w, r, rest)
	switch {
	case res.Status == http.StatusNoContent:
		w.WriteHeader(http.StatusNoContent)
		return true
	case res.Status != 0:
		http.Error(w, res.Message, res.Status)
		return true
	}
	for _, ev := range res.Events {
		taken, err := h.pub.Takes(r.Context(), ev)
		if err == nil && taken {
			err = h.pub.Publish(r.Context(), ev)
		}
		if err != nil {
			h.logger.Error("event hook publish failed", "hook", name, "type", ev.Type, "err", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return true
		}
	}
	w.WriteHeader(http.StatusAccepted)
	return true
}

func (h *Webhooks) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/hooks/"), "/")
	if h.serveHook(w, r, name, rest) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := rest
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
	if c, isChallenger := src.(WebhookChallenger); isChallenger {
		answer, isChallenge, cerr := c.Challenge(headers, body)
		switch {
		case errors.Is(cerr, core.ErrUnauthorized):
			h.logger.Warn("webhook rejected", "source", name)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		case cerr != nil:
			h.logger.Warn("webhook invalid", "source", name, "err", cerr)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		case isChallenge:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(answer)
			return
		}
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
