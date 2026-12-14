// Package secret resolves secret refs (<store>:<key>) through registered
// stores, with a per-store in-memory cache, and checks refs statically.
package secret

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"orc/internal/core"
)

// EnvStore is the name of the built-in store that reads environment variables.
const EnvStore = "env"

// DefaultTTL is how long a store plugin's values are cached when it sets no
// cache_ttl.
const DefaultTTL = time.Minute

// FailureTTL is how long a failed fetch is remembered per key, so a mistyped
// ref or a store outage does not call the store on every use.
const FailureTTL = 10 * time.Second

// Ref is a parsed secret ref.
type Ref struct {
	Store string
	Key   string
}

// String returns the ref in its textual form.
func (r Ref) String() string { return r.Store + ":" + r.Key }

// Parse splits "<store>:<key>" at the first colon.
func Parse(s string) (Ref, error) {
	store, key, ok := strings.Cut(s, ":")
	if !ok {
		return Ref{}, fmt.Errorf("secret ref %q: want <store>:<key>, got a bare name", s)
	}
	if store == "" {
		return Ref{}, fmt.Errorf("secret ref %q: empty store", s)
	}
	if key == "" {
		return Ref{}, fmt.Errorf("secret ref %q: empty key", s)
	}
	return Ref{Store: store, Key: key}, nil
}

// ParseEnv returns the variable name of an env: ref.
func ParseEnv(s string) (string, error) {
	r, err := Parse(s)
	if err != nil {
		return "", err
	}
	if r.Store != EnvStore {
		return "", fmt.Errorf("secret ref %q: only env: refs are allowed here", s)
	}
	return r.Key, nil
}

// Store fetches the value of a key.
type Store interface {
	Get(ctx context.Context, key string) (string, error)
}

type registered struct {
	store Store
	ttl   time.Duration
}

type entry struct {
	value   string
	fetched time.Time
	valid   bool
	err     error
	errAt   time.Time
	call    *call
}

type call struct {
	done  chan struct{}
	value string
	err   error
}

// Resolver resolves refs through registered stores and caches their values.
type Resolver struct {
	clock core.Clock

	mu      sync.Mutex
	stores  map[string]registered
	entries map[Ref]*entry
}

// NewResolver returns a resolver with only the env store.
func NewResolver(clock core.Clock) *Resolver {
	return &Resolver{
		clock:   clock,
		stores:  map[string]registered{},
		entries: map[Ref]*entry{},
	}
}

// Register adds a store under name; its values are cached for ttl.
func (r *Resolver) Register(name string, store Store, ttl time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stores[name] = registered{store: store, ttl: ttl}
}

// Resolve returns the value of a ref.
func (r *Resolver) Resolve(ctx context.Context, ref string) (string, error) {
	p, err := Parse(ref)
	if err != nil {
		return "", err
	}
	if p.Store == EnvStore {
		v := os.Getenv(p.Key)
		if v == "" {
			return "", fmt.Errorf("secret ref %q: environment variable %s is unset or empty", ref, p.Key)
		}
		return v, nil
	}
	r.mu.Lock()
	reg, ok := r.stores[p.Store]
	if !ok {
		r.mu.Unlock()
		return "", fmt.Errorf("secret ref %q: no secret store %q", ref, p.Store)
	}
	e := r.entries[p]
	if e == nil {
		e = &entry{}
		r.entries[p] = e
	}
	if e.valid && r.clock.Now().Sub(e.fetched) < reg.ttl {
		v := e.value
		r.mu.Unlock()
		return v, nil
	}
	if e.err != nil && r.clock.Now().Sub(e.errAt) < FailureTTL {
		err := e.err
		r.mu.Unlock()
		return "", fmt.Errorf("secret ref %q: %w", ref, err)
	}
	// Expired or never fetched: drop the old value, it is never served again.
	e.valid, e.value, e.err = false, "", nil
	c := e.call
	if c == nil {
		c = &call{done: make(chan struct{})}
		e.call = c
		go r.fetch(p, reg, e, c)
	}
	r.mu.Unlock()

	select {
	case <-c.done:
		if c.err != nil {
			return "", fmt.Errorf("secret ref %q: %w", ref, c.err)
		}
		return c.value, nil
	case <-ctx.Done():
		return "", fmt.Errorf("secret ref %q: %w", ref, ctx.Err())
	}
}

func (r *Resolver) fetch(p Ref, reg registered, e *entry, c *call) {
	// The call is shared, so it does not take one caller's cancellation.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	v, err := reg.store.Get(ctx, p.Key)
	r.mu.Lock()
	if err == nil {
		e.value, e.fetched, e.valid, e.err = v, r.clock.Now(), true, nil
	} else {
		e.err, e.errAt = err, r.clock.Now()
	}
	e.call = nil
	r.mu.Unlock()
	c.value, c.err = v, err
	close(c.done)
}

// Checker validates refs statically, reading no value.
type Checker struct {
	known      []string
	configured map[string]bool
	notBuilt   map[string]string
}

// NewChecker takes the store names bundled plugins offer and the names of the
// configured plugins. env is always known and configured.
func NewChecker(known []string, configured []string) *Checker {
	k := append([]string{EnvStore}, known...)
	sort.Strings(k[1:])
	cfg := map[string]bool{EnvStore: true}
	for _, n := range configured {
		cfg[n] = true
	}
	return &Checker{known: k, configured: cfg}
}

// WithNotBuilt sets the reasons stores are missing from this build, by store
// name; Check returns the reason for a ref of such a store.
func (c *Checker) WithNotBuilt(reasons map[string]string) *Checker {
	c.notBuilt = reasons
	return c
}

// Check rejects a bare name, an unknown store and a store whose plugin is not
// configured.
func (c *Checker) Check(ref string) error {
	p, err := Parse(ref)
	if err != nil {
		return err
	}
	if reason := c.notBuilt[p.Store]; reason != "" {
		return fmt.Errorf("secret ref %q: %s", ref, reason)
	}
	if !slicesContains(c.known, p.Store) {
		return fmt.Errorf("secret ref %q: unknown store %q (known: %s)", ref, p.Store, strings.Join(c.known, ", "))
	}
	if !c.configured[p.Store] {
		return fmt.Errorf("secret ref %q: store %q needs plugins.%s to be configured", ref, p.Store, p.Store)
	}
	return nil
}

// CheckEnv accepts env: refs only.
func (c *Checker) CheckEnv(ref string) error {
	_, err := ParseEnv(ref)
	if err != nil {
		return err
	}
	return nil
}

func slicesContains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}
