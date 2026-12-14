package slack

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// Reactions swaps the emoji reactions of the bot on a message.
type Reactions struct {
	c *Client
}

// NewReactions returns the reaction boundary of messages.
func NewReactions(c *Client) *Reactions { return &Reactions{c: c} }

// React removes the reaction remove, then adds add, on message
// ("<channel>:<message ts>"); either may be empty and colons around an
// emoji are dropped. A reaction already added and one already absent are
// not errors.
func (r *Reactions) React(ctx context.Context, message, remove, add string) error {
	channel, ts, ok := strings.Cut(message, ":")
	if !ok || channel == "" || ts == "" {
		return fmt.Errorf("slack message %q: want <channel>:<message ts>", message)
	}
	if name := strings.Trim(remove, ":"); name != "" {
		if err := r.c.reaction(ctx, "reactions.remove", channel, ts, name, "no_reaction"); err != nil {
			return err
		}
	}
	if name := strings.Trim(add, ":"); name != "" {
		return r.c.reaction(ctx, "reactions.add", channel, ts, name, "already_reacted")
	}
	return nil
}

// reaction calls reactions.add or reactions.remove; the error code
// tolerated counts as success.
func (c *Client) reaction(ctx context.Context, method, channel, ts, name, tolerated string) error {
	in := map[string]any{"channel": channel, "timestamp": ts, "name": name}
	err := c.do(ctx, http.MethodPost, method, nil, in, nil)
	var ae *APIError
	if errors.As(err, &ae) && ae.Code == tolerated {
		return nil
	}
	return err
}
