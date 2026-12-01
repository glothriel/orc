package core

import (
	"fmt"
	"sort"
	"sync"
)

// Lookup is the read side of a Registry, used by consumers.
type Lookup[T any] interface {
	Get(name string) (T, bool)
	Names() []string
}

// Registry is a generic name -> implementation registry used for node
// types, job handlers, event sources and agent runners. Registries are
// values created in the composition root; there are no global registries.
type Registry[T any] struct {
	mu    sync.RWMutex
	items map[string]T
}

// NewRegistry returns an empty registry.
func NewRegistry[T any]() *Registry[T] {
	return &Registry[T]{items: map[string]T{}}
}

// Register adds an implementation under name. Names are unique.
func (r *Registry[T]) Register(name string, v T) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if name == "" {
		return fmt.Errorf("register: empty name: %w", ErrInvalidDefinition)
	}
	if _, ok := r.items[name]; ok {
		return fmt.Errorf("register %q: %w", name, ErrAlreadyExists)
	}
	r.items[name] = v
	return nil
}

// Get returns the implementation registered under name.
func (r *Registry[T]) Get(name string) (T, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	v, ok := r.items[name]
	return v, ok
}

// Names returns all registered names, sorted.
func (r *Registry[T]) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.items))
	for k := range r.items {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
