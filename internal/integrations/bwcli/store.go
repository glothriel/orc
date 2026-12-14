package bwcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"orc/internal/bwitem"
	"orc/internal/core"
	"orc/internal/secret"
)

// StoreConfig is what a Store needs; the refs are resolved at use.
type StoreConfig struct {
	PasswordFile    string
	ClientIDRef     string
	ClientSecretRef string
	Server          string
	// AppDataDir is BITWARDENCLI_APPDATA_DIR.
	AppDataDir string
	TTL        time.Duration
}

// Store reads fields of vault items by exec'ing bw.
type Store struct {
	cfg     StoreConfig
	resolve func(ctx context.Context, ref string) (string, error)
	clock   core.Clock
	run     runner

	renewMu sync.Mutex // one renewal at a time; waiters reuse its session

	mu       sync.Mutex
	sess     string
	lastSync time.Time
	synced   bool
	syncing  *syncCall
}

type syncCall struct {
	done chan struct{}
	err  error
}

func newStore(cfg StoreConfig, binary string, resolve func(context.Context, string) (string, error), clock core.Clock) *Store {
	if cfg.TTL <= 0 {
		cfg.TTL = secret.DefaultTTL
	}
	return &Store{cfg: cfg, resolve: resolve, clock: clock, run: commandRunner{binary: binary}}
}

// baseEnv copies the environment minus the variables bwcli sets itself.
func baseEnv() []string {
	var out []string
	for _, kv := range os.Environ() {
		switch strings.SplitN(kv, "=", 2)[0] {
		case "BW_SESSION", "BW_CLIENTID", "BW_CLIENTSECRET", "BW_PASSWORD", "BITWARDENCLI_APPDATA_DIR", "BW_NOINTERACTION":
			continue
		}
		out = append(out, kv)
	}
	return out
}

func (s *Store) env(extra ...string) []string {
	return append(baseEnv(), append([]string{"BITWARDENCLI_APPDATA_DIR=" + s.cfg.AppDataDir, "BW_NOINTERACTION=true"}, extra...)...)
}

func isAuth(err error) bool {
	var ce *cmdError
	return errors.As(err, &ce) && (ce.kind == kindLocked || ce.kind == kindNotLoggedIn)
}

func kindOf(err error) kind {
	var ce *cmdError
	if errors.As(err, &ce) {
		return ce.kind
	}
	return kindOther
}

// checkPasswordFile refuses a password file readable by group or others.
func (s *Store) checkPasswordFile() error {
	fi, err := os.Stat(s.cfg.PasswordFile)
	if err != nil {
		return errors.New("password_file cannot be read")
	}
	if !fi.Mode().IsRegular() {
		return errors.New("password_file is not a regular file")
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return errors.New("password_file is readable by group or others: chmod 600 it")
	}
	return nil
}

// login runs `bw login --apikey` with the credentials in its environment.
func (s *Store) login(ctx context.Context) error {
	id, err := s.resolve(ctx, s.cfg.ClientIDRef)
	if err != nil {
		return fmt.Errorf("client_id: %w", err)
	}
	sec, err := s.resolve(ctx, s.cfg.ClientSecretRef)
	if err != nil {
		return fmt.Errorf("client_secret: %w", err)
	}
	_, err = s.run.Run(ctx, s.env("BW_CLIENTID="+id, "BW_CLIENTSECRET="+sec), "login", "--apikey")
	return err
}

// renew logs in (when unauthenticated) and unlocks, and returns the new
// session. stale is the session the caller found unusable ("" at first
// use): when another caller has renewed meanwhile, its session is returned.
func (s *Store) renew(ctx context.Context, stale string) (string, error) {
	s.renewMu.Lock()
	defer s.renewMu.Unlock()
	s.mu.Lock()
	cur := s.sess
	s.mu.Unlock()
	if cur != "" && cur != stale {
		return cur, nil
	}
	sess, err := s.authenticate(ctx)
	s.mu.Lock()
	s.sess = sess
	s.mu.Unlock()
	return sess, err
}

func (s *Store) authenticate(ctx context.Context) (string, error) {
	if err := s.checkPasswordFile(); err != nil {
		return "", err
	}
	if err := os.MkdirAll(s.cfg.AppDataDir, 0o700); err != nil {
		return "", errors.New("the bw data directory cannot be created")
	}
	if err := os.Chmod(s.cfg.AppDataDir, 0o700); err != nil {
		return "", errors.New("the bw data directory cannot be made private")
	}
	out, err := s.run.Run(ctx, s.env(), "status")
	if err != nil {
		return "", err
	}
	var st struct {
		Status string `json:"status"`
	}
	if json.Unmarshal(out, &st) != nil || st.Status == "" {
		return "", errors.New("bw status: unreadable answer")
	}
	if st.Status == "unauthenticated" {
		if s.cfg.Server != "" {
			if _, err := s.run.Run(ctx, s.env(), "config", "server", s.cfg.Server); err != nil {
				return "", err
			}
		}
		if err := s.login(ctx); err != nil {
			return "", err
		}
	}
	out, err = s.run.Run(ctx, s.env(), "unlock", "--passwordfile", s.cfg.PasswordFile, "--raw")
	if err != nil {
		return "", err
	}
	sess := strings.TrimSpace(string(out))
	if sess == "" {
		return "", errors.New("bw unlock: no session")
	}
	return sess, nil
}

func (s *Store) session(ctx context.Context) (string, error) {
	s.mu.Lock()
	sess := s.sess
	s.mu.Unlock()
	if sess != "" {
		return sess, nil
	}
	return s.renew(ctx, "")
}

// call runs a bw command with the session. A locked or not-logged-in answer
// renews the session and retries once.
func (s *Store) call(ctx context.Context, args ...string) ([]byte, error) {
	sess, err := s.session(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.run.Run(ctx, s.env("BW_SESSION="+sess), args...)
	if !isAuth(err) {
		return out, err
	}
	if sess, err = s.renew(ctx, sess); err != nil {
		return nil, err
	}
	return s.run.Run(ctx, s.env("BW_SESSION="+sess), args...)
}

// sync runs `bw sync` when the last one is older than the TTL; concurrent
// callers share one.
func (s *Store) sync(ctx context.Context) error {
	s.mu.Lock()
	if s.synced && s.clock.Now().Sub(s.lastSync) < s.cfg.TTL {
		s.mu.Unlock()
		return nil
	}
	call := s.syncing
	if call == nil {
		call = &syncCall{done: make(chan struct{})}
		s.syncing = call
		go func() {
			_, err := s.call(context.WithoutCancel(ctx), "sync")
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

func (s *Store) findItem(ctx context.Context, name string) (*bwitem.Item, error) {
	out, err := s.call(ctx, "get", "item", name)
	if err == nil {
		var it bwitem.Item
		// bw matches a name by substring: accept the item only on an exact
		// id or name.
		if json.Unmarshal(out, &it) == nil && it.ID != "" && (it.ID == name || it.Name == name) {
			return &it, nil
		}
	} else if k := kindOf(err); k != kindMultiple && k != kindNotFound {
		return nil, err
	}
	out, err = s.call(ctx, "list", "items", "--search", name)
	if err != nil {
		return nil, err
	}
	var items []bwitem.Item
	if json.Unmarshal(out, &items) != nil {
		return nil, errors.New("bw list items: unreadable answer")
	}
	return bwitem.PickByName(items, name)
}

// Get reads <item>/<field>.
func (s *Store) Get(ctx context.Context, key string) (string, error) {
	ref := Name + ":" + key
	name, field, err := bwitem.ParseKey(ref, key)
	if err != nil {
		return "", err
	}
	if err := s.sync(ctx); err != nil {
		return "", fmt.Errorf("%s: %w", ref, err)
	}
	it, err := s.findItem(ctx, name)
	if err != nil {
		return "", fmt.Errorf("%s: %w", ref, err)
	}
	return it.Value(ref, field, func() (string, bool, error) {
		out, err := s.call(ctx, "get", "totp", it.ID)
		if err != nil {
			if kindOf(err) == kindNotFound {
				return "", false, nil
			}
			return "", false, err
		}
		return strings.TrimSpace(string(out)), true, nil
	})
}
