package memory

import (
	"context"
	"fmt"
	"sync"

	"orc/internal/core"
)

// Definitions is an in-memory core.DefinitionStore.
type Definitions struct {
	mu     sync.Mutex
	byHash map[string]core.Definition
	latest map[string]string
}

// NewDefinitions returns an empty store.
func NewDefinitions() *Definitions {
	return &Definitions{byHash: map[string]core.Definition{}, latest: map[string]string{}}
}

// Put stores a definition and makes it the latest of its name.
func (s *Definitions) Put(_ context.Context, def core.Definition) error {
	c, err := clone(def)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.byHash[def.Hash] = c
	s.latest[def.Name] = def.Hash
	return nil
}

// Get returns a definition by hash.
func (s *Definitions) Get(_ context.Context, hash string) (core.Definition, error) {
	s.mu.Lock()
	def, ok := s.byHash[hash]
	s.mu.Unlock()
	if !ok {
		return core.Definition{}, fmt.Errorf("definition %s: %w", hash, core.ErrNotFound)
	}
	return clone(def)
}

// Latest returns the latest definition with the name.
func (s *Definitions) Latest(ctx context.Context, name string) (core.Definition, error) {
	s.mu.Lock()
	hash, ok := s.latest[name]
	s.mu.Unlock()
	if !ok {
		return core.Definition{}, fmt.Errorf("definition %q: %w", name, core.ErrNotFound)
	}
	return s.Get(ctx, hash)
}
