//go:build op

package op

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	onepassword "github.com/1password/onepassword-sdk-go"
)

// createTimeout bounds the creation of the client, so a hanging SDK
// initialisation cannot block every later resolve.
const createTimeout = 30 * time.Second

// Client is the part of the 1Password SDK client the store uses.
type Client interface {
	Resolve(ctx context.Context, reference string) (string, error)
}

// NewClientFunc creates the SDK client. Creating one takes about 3 s.
type NewClientFunc func(ctx context.Context) (Client, error)

// Store reads op:<vault>/<item>/<field>. It creates the client on first use,
// shares it afterwards, and tries again after a failed creation.
type Store struct {
	newClient NewClientFunc

	mu      sync.Mutex
	client  Client
	pending *creation
}

type creation struct {
	done   chan struct{}
	client Client
	err    error
}

// NewStore returns a store that creates its client with newClient.
func NewStore(newClient NewClientFunc) *Store { return &Store{newClient: newClient} }

// Get resolves vault/item/field.
func (s *Store) Get(ctx context.Context, key string) (string, error) {
	c, err := s.get(ctx)
	if err != nil {
		return "", fmt.Errorf("op:%s: %w", key, err)
	}
	v, err := c.Resolve(ctx, "op://"+strings.TrimPrefix(key, "/"))
	if err != nil {
		return "", fmt.Errorf("op:%s: %w", key, err)
	}
	return v, nil
}

func (s *Store) get(ctx context.Context) (Client, error) {
	s.mu.Lock()
	if s.client != nil {
		c := s.client
		s.mu.Unlock()
		return c, nil
	}
	p := s.pending
	if p == nil {
		p = &creation{done: make(chan struct{})}
		s.pending = p
		go s.create(p)
	}
	s.mu.Unlock()
	select {
	case <-p.done:
		return p.client, p.err
	case <-ctx.Done():
		return nil, fmt.Errorf("wait for 1password client: %w", ctx.Err())
	}
}

// create runs detached from any caller's context, so that one caller giving
// up does not fail the creation the others wait for.
func (s *Store) create(p *creation) {
	ctx, cancel := context.WithTimeout(context.Background(), createTimeout)
	defer cancel()
	p.client, p.err = s.newClient(ctx)
	s.mu.Lock()
	if p.err == nil {
		s.client = p.client
	}
	s.pending = nil
	s.mu.Unlock()
	close(p.done)
}

// sdkClient creates the 1Password SDK client with a service account token.
func sdkClient(ctx context.Context, token string) (Client, error) {
	c, err := onepassword.NewClient(ctx,
		onepassword.WithServiceAccountToken(token),
		onepassword.WithIntegrationInfo("orc", "1.0.0"))
	if err != nil {
		return nil, fmt.Errorf("create 1password client: %w", err)
	}
	return c.Secrets(), nil
}
