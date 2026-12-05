package memory

import (
	"context"
	"fmt"
	"sort"
	"sync"

	"orc/internal/core"
)

// Chats is an in-memory core.ChatStore.
type Chats struct {
	mu    sync.Mutex
	chats map[string]core.Chat
}

var _ core.ChatStore = (*Chats)(nil)

// NewChats returns an empty store.
func NewChats() *Chats { return &Chats{chats: map[string]core.Chat{}} }

// Put creates or replaces a chat.
func (s *Chats) Put(_ context.Context, c core.Chat) error {
	cp, err := clone(c)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.chats[c.ID] = cp
	return nil
}

// Get returns a chat.
func (s *Chats) Get(_ context.Context, id string) (core.Chat, error) {
	s.mu.Lock()
	c, ok := s.chats[id]
	s.mu.Unlock()
	if !ok {
		return core.Chat{}, fmt.Errorf("chat %s: %w", id, core.ErrNotFound)
	}
	return clone(c)
}

// List returns the chats of a workflow run ("" for all), newest change first.
func (s *Chats) List(_ context.Context, workflowRunID string) ([]core.Chat, error) {
	s.mu.Lock()
	var out []core.Chat
	for _, c := range s.chats {
		if workflowRunID == "" || c.WorkflowRunID == workflowRunID {
			out = append(out, c)
		}
	}
	s.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ID < out[j].ID
	})
	res := make([]core.Chat, 0, len(out))
	for _, c := range out {
		cp, err := clone(c)
		if err != nil {
			return nil, err
		}
		res = append(res, cp)
	}
	return res, nil
}
