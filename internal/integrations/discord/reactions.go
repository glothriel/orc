package discord

import (
	"context"
	"fmt"
	"strings"
)

// Reactions swaps the emoji reactions of the bot on a message.
type Reactions struct {
	c *Client
}

// NewReactions returns the reaction boundary of messages.
func NewReactions(c *Client) *Reactions { return &Reactions{c: c} }

// React removes the reaction remove, then adds add, on message
// ("<channel id>:<message id>"); either may be empty. An emoji is unicode or
// name:id of a custom one. A reaction already added and one already absent
// are not errors.
func (r *Reactions) React(ctx context.Context, message, remove, add string) error {
	channel, id, ok := strings.Cut(message, ":")
	if !ok || channel == "" || id == "" {
		return fmt.Errorf("discord message %q: want <channel id>:<message id>", message)
	}
	if remove = strings.TrimSpace(remove); remove != "" {
		if err := r.c.RemoveReaction(ctx, channel, id, remove); err != nil {
			return err
		}
	}
	if add = strings.TrimSpace(add); add != "" {
		return r.c.AddReaction(ctx, channel, id, add)
	}
	return nil
}
