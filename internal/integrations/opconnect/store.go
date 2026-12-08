package opconnect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"

	"orc/internal/core"
)

// maxBody bounds what is read from a response.
const maxBody = 16 << 20

// TokenFunc resolves the Connect token on use.
type TokenFunc func(ctx context.Context) (string, error)

// Store reads opconnect:<vault>/<item>/<field> and
// opconnect:<vault>/<item>/<section>/<field> from a Connect server. Vault
// ids, item ids and item bodies are cached for the TTL.
type Store struct {
	base   string
	token  TokenFunc
	clock  core.Clock
	ttl    time.Duration
	client *http.Client

	mu     sync.Mutex
	vaults map[string]cached[string]
	items  map[string]cached[string] // key: vault id + "\x00" + item argument
	bodies map[string]cached[*item]  // key: vault id + "\x00" + item id
}

type cached[T any] struct {
	v   T
	exp time.Time
}

type section struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

type field struct {
	ID      string   `json:"id"`
	Label   string   `json:"label"`
	Value   string   `json:"value"`
	Section *section `json:"section"`
}

type item struct {
	ID       string    `json:"id"`
	Sections []section `json:"sections"`
	Fields   []field   `json:"fields"`
}

type named struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Title string `json:"title"`
}

// NewStore returns a store for the Connect server at baseURL.
func NewStore(baseURL string, token TokenFunc, clock core.Clock, ttl time.Duration, client *http.Client) *Store {
	return &Store{
		base: strings.TrimRight(baseURL, "/"), token: token, clock: clock, ttl: ttl, client: client,
		vaults: map[string]cached[string]{},
		items:  map[string]cached[string]{},
		bodies: map[string]cached[*item]{},
	}
}

// Get resolves vault/item/field or vault/item/section/field.
func (s *Store) Get(ctx context.Context, key string) (string, error) {
	v, err := s.get(ctx, key)
	if err != nil {
		return "", fmt.Errorf("opconnect:%s: %w", key, err)
	}
	return v, nil
}

func (s *Store) get(ctx context.Context, key string) (string, error) {
	parts := strings.Split(key, "/")
	if len(parts) != 3 && len(parts) != 4 {
		return "", errors.New("want <vault>/<item>/<field> or <vault>/<item>/<section>/<field>")
	}
	for _, p := range parts {
		if p == "" {
			return "", errors.New("empty part in ref")
		}
	}
	vaultID, err := s.vaultID(ctx, parts[0])
	if err != nil {
		return "", err
	}
	itemID, err := s.itemID(ctx, vaultID, parts[1])
	if err != nil {
		return "", err
	}
	it, err := s.item(ctx, vaultID, itemID)
	if err != nil {
		return "", err
	}
	if len(parts) == 3 {
		return pick(it, "", parts[2])
	}
	return pick(it, parts[2], parts[3])
}

// pick returns the one field named by sec (or no section when empty) and f.
func pick(it *item, sec, f string) (string, error) {
	var want map[string]bool
	if sec != "" {
		want = map[string]bool{}
		for _, s := range it.Sections {
			if s.ID == sec || s.Label == sec {
				want[s.ID] = true
			}
		}
		if len(want) == 0 {
			return "", fmt.Errorf("section %q not found in the item", sec)
		}
	}
	var found []field
	for _, fl := range it.Fields {
		if fl.ID != f && fl.Label != f {
			continue
		}
		switch {
		case sec == "" && fl.Section == nil:
		case sec != "" && fl.Section != nil && want[fl.Section.ID]:
		default:
			continue
		}
		found = append(found, fl)
	}
	switch len(found) {
	case 0:
		return "", fmt.Errorf("field %q not found in the item", f)
	case 1:
		if found[0].Value == "" {
			return "", fmt.Errorf("field %q has no value", f)
		}
		return found[0].Value, nil
	}
	return "", fmt.Errorf("field %q matches %d fields in the item", f, len(found))
}

func (s *Store) vaultID(ctx context.Context, arg string) (string, error) {
	s.mu.Lock()
	c, ok := s.vaults[arg]
	s.mu.Unlock()
	if ok && s.clock.Now().Before(c.exp) {
		return c.v, nil
	}
	id, err := s.resolveID(ctx, "/v1/vaults", "name", arg, "vault")
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	s.vaults[arg] = cached[string]{id, s.clock.Now().Add(s.ttl)}
	s.mu.Unlock()
	return id, nil
}

func (s *Store) itemID(ctx context.Context, vaultID, arg string) (string, error) {
	k := vaultID + "\x00" + arg
	s.mu.Lock()
	c, ok := s.items[k]
	s.mu.Unlock()
	if ok && s.clock.Now().Before(c.exp) {
		return c.v, nil
	}
	id, err := s.resolveID(ctx, "/v1/vaults/"+url.PathEscape(vaultID)+"/items", "title", arg, "item")
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	s.items[k] = cached[string]{id, s.clock.Now().Add(s.ttl)}
	s.mu.Unlock()
	return id, nil
}

// resolveID finds the id of a vault or item by exact name or title, else by
// reading arg as an id.
func (s *Store) resolveID(ctx context.Context, collection, attr, arg, what string) (string, error) {
	q := url.Values{"filter": {attr + ` eq "` + escapeFilter(arg) + `"`}}
	var list []named
	if err := s.call(ctx, collection+"?"+q.Encode(), &list, what); err != nil {
		return "", err
	}
	var ids []string
	for _, n := range list {
		if n.Name == arg || n.Title == arg {
			ids = append(ids, n.ID)
		}
	}
	switch len(ids) {
	case 1:
		return ids[0], nil
	case 0:
	default:
		return "", fmt.Errorf("%s %q matches %d %ss; use its id", what, arg, len(ids), what)
	}
	var direct named
	if err := s.call(ctx, collection+"/"+url.PathEscape(arg), &direct, what); err != nil {
		return "", err
	}
	if direct.ID == "" {
		return "", fmt.Errorf("%s %q not found", what, arg)
	}
	return direct.ID, nil
}

func (s *Store) item(ctx context.Context, vaultID, itemID string) (*item, error) {
	k := vaultID + "\x00" + itemID
	s.mu.Lock()
	c, ok := s.bodies[k]
	s.mu.Unlock()
	if ok && s.clock.Now().Before(c.exp) {
		return c.v, nil
	}
	var it item
	if err := s.call(ctx, "/v1/vaults/"+url.PathEscape(vaultID)+"/items/"+url.PathEscape(itemID), &it, "item"); err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.bodies[k] = cached[*item]{&it, s.clock.Now().Add(s.ttl)}
	s.mu.Unlock()
	return &it, nil
}

func escapeFilter(v string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(v)
}

// call GETs path (with its query) and decodes the JSON body into out. Errors
// never hold the token or the body.
func (s *Store) call(ctx context.Context, path string, out any, what string) error {
	tok, err := s.token(ctx)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base+path, nil)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		if errors.Is(err, syscall.ECONNREFUSED) {
			return fmt.Errorf("1Password Connect is not running at %s", s.base)
		}
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("1Password Connect at %s: %w", s.base, err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusForbidden:
		return errors.New("the Connect token is invalid or lacks access to the vault")
	case resp.StatusCode == http.StatusNotFound:
		return fmt.Errorf("%s not found", what)
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("1Password Connect answered %s", resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return errors.New("1Password Connect sent an unexpected response")
	}
	return nil
}
