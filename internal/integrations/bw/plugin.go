// Package bw is the bw plugin: a secret store over the local server of the
// Bitwarden CLI (`bw serve`), with refs bw:<item>/<field>.
package bw

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"

	"orc/internal/core"
	"orc/internal/plugin"
	"orc/internal/secret"
)

// Name is the plugin's name.
const Name = "bw"

// DefaultURL is where `bw serve` listens by default.
const DefaultURL = "http://127.0.0.1:8087"

// PluginConfig is the plugins.bw section of orc.yaml. There is no token:
// `bw serve` has no authentication of its own.
type PluginConfig struct {
	// URL of `bw serve` (default DefaultURL).
	URL string `yaml:"url"`
	// CacheTTL is a Go duration (default secret.DefaultTTL). The vault is
	// synced when the last sync is older than this.
	CacheTTL string `yaml:"cache_ttl"`
}

type bwPlugin struct{}

// Plugin returns the bw plugin.
func Plugin() plugin.Plugin { return bwPlugin{} }

func (bwPlugin) Name() string { return Name }

// Offline contributes nothing but the store flag, without clients.
func (bwPlugin) Offline() plugin.Contribution {
	return plugin.Contribution{HasSecretStore: true}
}

func checkConfig(dec plugin.Decoder) (PluginConfig, time.Duration, error) {
	var c PluginConfig
	if err := dec.Decode(&c); err != nil {
		return c, 0, err
	}
	if c.URL == "" {
		c.URL = DefaultURL
	}
	u, err := url.Parse(c.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return c, 0, fmt.Errorf("config: plugins.bw.url: %q is not an http(s) URL", c.URL)
	}
	var ttl time.Duration
	if c.CacheTTL != "" {
		if ttl, err = time.ParseDuration(c.CacheTTL); err != nil || ttl <= 0 {
			return c, 0, fmt.Errorf("config: plugins.bw.cache_ttl: %q is not a positive duration", c.CacheTTL)
		}
	}
	return c, ttl, nil
}

// Check decodes the config strictly.
func (bwPlugin) Check(dec plugin.Decoder, _ *secret.Checker) error {
	_, _, err := checkConfig(dec)
	return err
}

// Store reads fields of vault items through `bw serve`.
type Store struct {
	base  string
	ttl   time.Duration
	clock core.Clock
	hc    *http.Client

	mu       sync.Mutex
	lastSync time.Time
	synced   bool
	syncing  *syncCall
}

type syncCall struct {
	done chan struct{}
	err  error
}

// NewStore returns a store for the server at base. ttl is how old the last
// sync may be before the next fetch syncs again.
func NewStore(base string, ttl time.Duration, clock core.Clock, hc *http.Client) *Store {
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	if ttl <= 0 {
		ttl = secret.DefaultTTL
	}
	return &Store{base: strings.TrimRight(base, "/"), ttl: ttl, clock: clock, hc: hc}
}

type envelope struct {
	Success bool            `json:"success"`
	Data    json.RawMessage `json:"data"`
}

// call does one request and returns the data of the answer. found is false
// when the server answers success:false or 404.
func (s *Store) call(ctx context.Context, method, path string) (data json.RawMessage, found bool, err error) {
	req, err := http.NewRequestWithContext(ctx, method, s.base+path, nil)
	if err != nil {
		return nil, false, fmt.Errorf("bw serve request %s: %w", path, err)
	}
	resp, err := s.hc.Do(req)
	if err != nil {
		if errors.Is(err, syscall.ECONNREFUSED) {
			return nil, false, fmt.Errorf("bw serve is not running at %s", s.base)
		}
		return nil, false, fmt.Errorf("bw serve at %s: %w", s.base, errors.Unwrap(err))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return nil, false, nil
	}
	var env envelope
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&env) != nil {
		return nil, false, fmt.Errorf("bw serve at %s: %s %s: status %d", s.base, method, path, resp.StatusCode)
	}
	return env.Data, env.Success, nil
}

func (s *Store) checkUnlocked(ctx context.Context) error {
	data, ok, err := s.call(ctx, http.MethodGet, "/status")
	if err != nil {
		return err
	}
	var st struct {
		Template struct {
			Status string `json:"status"`
		} `json:"template"`
	}
	if !ok || json.Unmarshal(data, &st) != nil {
		return fmt.Errorf("bw serve at %s: unreadable status", s.base)
	}
	switch st.Template.Status {
	case "unlocked":
		return nil
	case "locked":
		return fmt.Errorf("the vault of bw serve at %s is locked: unlock it (bw unlock, BW_SESSION)", s.base)
	default:
		return fmt.Errorf("bw serve at %s is %s: log in (bw login) and unlock it", s.base, st.Template.Status)
	}
}

// sync calls POST /sync when the last successful sync is older than the TTL.
// Concurrent callers share one sync; a failed sync fails them all.
func (s *Store) sync(ctx context.Context) error {
	s.mu.Lock()
	if s.synced && s.clock.Now().Sub(s.lastSync) < s.ttl {
		s.mu.Unlock()
		return nil
	}
	call := s.syncing
	if call == nil {
		call = &syncCall{done: make(chan struct{})}
		s.syncing = call
		go func() {
			sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
			defer cancel()
			_, ok, err := s.call(sctx, http.MethodPost, "/sync")
			if err == nil && !ok {
				err = fmt.Errorf("bw serve at %s: sync failed", s.base)
			}
			s.mu.Lock()
			call.err = err
			if err == nil {
				s.synced, s.lastSync = true, s.clock.Now()
			}
			s.syncing = nil
			s.mu.Unlock()
			close(call.done)
		}()
	}
	s.mu.Unlock()
	select {
	case <-call.done:
		return call.err
	case <-ctx.Done():
		return fmt.Errorf("waiting for sync: %w", ctx.Err())
	}
}

type item struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Notes string `json:"notes"`
	Login struct {
		Username string `json:"username"`
		Password string `json:"password"`
	} `json:"login"`
	Fields []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"fields"`
}

// findItem looks key up as an item id, then as an exact item name.
func (s *Store) findItem(ctx context.Context, key string) (*item, error) {
	if data, ok, err := s.call(ctx, http.MethodGet, "/object/item/"+url.PathEscape(key)); err != nil {
		return nil, err
	} else if ok {
		var it item
		if json.Unmarshal(data, &it) == nil && it.ID != "" {
			return &it, nil
		}
	}
	data, ok, err := s.call(ctx, http.MethodGet, "/list/object/items?search="+url.QueryEscape(key))
	if err != nil {
		return nil, err
	}
	var list struct {
		Data []item `json:"data"`
	}
	if !ok || json.Unmarshal(data, &list) != nil {
		return nil, fmt.Errorf("bw serve at %s: unreadable item list", s.base)
	}
	var match []item
	for _, it := range list.Data {
		if it.Name == key {
			match = append(match, it)
		}
	}
	switch len(match) {
	case 0:
		return nil, errors.New("no item with that id or name")
	case 1:
		return &match[0], nil
	}
	return nil, fmt.Errorf("%d items have that name", len(match))
}

// Get reads <item>/<field>. The item name may contain "/": the split is at
// the last one.
func (s *Store) Get(ctx context.Context, key string) (string, error) {
	ref := "bw:" + key
	i := strings.LastIndex(key, "/")
	if i <= 0 || i == len(key)-1 {
		return "", fmt.Errorf("%s: want bw:<item>/<field>", ref)
	}
	name, field := key[:i], key[i+1:]
	if err := s.checkUnlocked(ctx); err != nil {
		return "", fmt.Errorf("%s: %w", ref, err)
	}
	if err := s.sync(ctx); err != nil {
		return "", fmt.Errorf("%s: sync: %w", ref, err)
	}
	it, err := s.findItem(ctx, name)
	if err != nil {
		return "", fmt.Errorf("%s: %w", ref, err)
	}
	var v string
	switch field {
	case "username":
		v = it.Login.Username
	case "password":
		v = it.Login.Password
	case "notes":
		v = it.Notes
	case "totp":
		data, ok, err := s.call(ctx, http.MethodGet, "/object/totp/"+url.PathEscape(it.ID))
		var code string
		if err != nil {
			return "", fmt.Errorf("%s: %w", ref, err)
		}
		if ok {
			code = stringData(data)
		}
		if !ok || code == "" {
			return "", fmt.Errorf("%s: the item has no totp", ref)
		}
		return code, nil
	default:
		found := false
		for _, f := range it.Fields {
			if f.Name == field {
				v, found = f.Value, true
				break
			}
		}
		if !found {
			return "", fmt.Errorf("%s: the item has no field %q", ref, field)
		}
	}
	if v == "" {
		return "", fmt.Errorf("%s: the field is empty", ref)
	}
	return v, nil
}

// Build contributes the bw store.
func (bwPlugin) Build(deps plugin.PluginDeps, dec plugin.Decoder) (plugin.Contribution, error) {
	c, ttl, err := checkConfig(dec)
	if err != nil {
		return plugin.Contribution{}, err
	}
	return plugin.Contribution{SecretStore: NewStore(c.URL, ttl, deps.Clock, nil), SecretTTL: ttl}, nil
}

// stringData reads the answer of a string object: bw serve wraps it as
// {"object":"string","data":"..."}; a bare JSON string is accepted too.
func stringData(data json.RawMessage) string {
	var wrapped struct {
		Data string `json:"data"`
	}
	if json.Unmarshal(data, &wrapped) == nil {
		return wrapped.Data
	}
	var bare string
	if json.Unmarshal(data, &bare) == nil {
		return bare
	}
	return ""
}
