package sqlite

import (
	"context"
	"time"

	"orc/internal/core"
)

// Chats returns the core.ChatStore.
func (d *DB) Chats() *Chats { return &Chats{d: d} }

// Chats is the SQLite core.ChatStore.
type Chats struct{ d *DB }

var _ core.ChatStore = (*Chats)(nil)

// Put creates or replaces a chat.
func (s *Chats) Put(ctx context.Context, c core.Chat) error {
	data, err := encode(c)
	if err != nil {
		return err
	}
	return s.d.exec(ctx, "put chat",
		`INSERT INTO chats (id, instance_id, updated_at, data) VALUES (?, ?, ?, ?)
		 ON CONFLICT (id) DO UPDATE SET updated_at = excluded.updated_at, data = excluded.data`,
		c.ID, c.InstanceID, c.UpdatedAt.UTC().Format(time.RFC3339Nano), data)
}

// Get returns a chat.
func (s *Chats) Get(ctx context.Context, id string) (core.Chat, error) {
	return one[core.Chat](s.d.db.QueryRowContext(ctx, `SELECT data FROM chats WHERE id = ?`, id), "chat "+id)
}

// List returns the chats of an instance ("" for all), newest change first.
func (s *Chats) List(ctx context.Context, instanceID string) ([]core.Chat, error) {
	if instanceID == "" {
		rows, err := s.d.db.QueryContext(ctx, `SELECT data FROM chats ORDER BY updated_at DESC, id`)
		return many[core.Chat](rows, err)
	}
	rows, err := s.d.db.QueryContext(ctx, `SELECT data FROM chats WHERE instance_id = ? ORDER BY updated_at DESC, id`, instanceID)
	return many[core.Chat](rows, err)
}
