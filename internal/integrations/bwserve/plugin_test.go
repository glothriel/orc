package bwserve

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/goccy/go-yaml"
	"github.com/stretchr/testify/require"

	"orc/internal/plugin"
	"orc/internal/secret"
	sysmem "orc/internal/sys/memory"
)

type yamlDecoder string

func (d yamlDecoder) Decode(v any) error {
	return yaml.UnmarshalWithOptions([]byte(d), v, yaml.DisallowUnknownField())
}

func TestPluginContract(t *testing.T) {
	deps := plugin.PluginDeps{Clock: sysmem.NewClock(time.Now()), Secrets: secret.NewResolver(sysmem.NewClock(time.Now()))}
	built, err := Plugin().Build(deps, yamlDecoder("{url: 'http://127.0.0.1:1', cache_ttl: 30s}"))
	require.NoError(t, err)
	require.NotNil(t, built.SecretStore)
	require.Equal(t, 30*time.Second, built.SecretTTL)
	plugin.TestPlugin(t, Plugin(), built)
}

func TestCheckConfig(t *testing.T) {
	for name, cfg := range map[string]string{
		"token":       "{access_token: 'env:X'}",
		"bad url":     "{url: 'nope'}",
		"unknown key": "{foo: 1}",
		"bad ttl":     "{cache_ttl: soon}",
		"zero ttl":    "{cache_ttl: 0s}",
	} {
		require.Error(t, Plugin().Check(yamlDecoder(cfg), nil), name)
	}
	require.NoError(t, Plugin().Check(yamlDecoder("{}"), nil))
	require.NoError(t, Plugin().Check(yamlDecoder("{url: 'http://127.0.0.1:9', cache_ttl: 1m}"), nil))
}

type fakeBW struct {
	mu     sync.Mutex
	status string
	items  []map[string]any
	syncs  int
	syncOK bool
}

func (f *fakeBW) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	reply := func(ok bool, data any) {
		_ = json.NewEncoder(w).Encode(map[string]any{"success": ok, "data": data})
	}
	p := r.URL.Path
	switch {
	case p == "/status":
		reply(true, map[string]any{"template": map[string]any{"status": f.status}})
	case p == "/sync":
		f.syncs++
		if !f.syncOK {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		reply(true, nil)
	case strings.HasPrefix(p, "/object/item/"):
		for _, it := range f.items {
			if it["id"] == strings.TrimPrefix(p, "/object/item/") {
				reply(true, it)
				return
			}
		}
		reply(false, nil)
	case strings.HasPrefix(p, "/object/totp/"):
		reply(true, map[string]any{"object": "string", "data": "123456"})
	case p == "/list/object/items":
		q := r.URL.Query().Get("search")
		var out []map[string]any
		for _, it := range f.items {
			if strings.Contains(it["name"].(string), q) {
				out = append(out, it)
			}
		}
		reply(true, map[string]any{"object": "list", "data": out})
	default:
		http.NotFound(w, r)
	}
}

func newItem(id, name string) map[string]any {
	return map[string]any{
		"id": id, "name": name, "notes": "the notes",
		"login":  map[string]any{"username": "u", "password": "p@ss"},
		"fields": []map[string]any{{"name": "api-key", "value": "k"}},
	}
}

func setup(t *testing.T) (*fakeBW, *Store, *sysmem.Clock) {
	f := &fakeBW{status: "unlocked", syncOK: true, items: []map[string]any{
		newItem("id-1", "github"), newItem("id-2", "dup"), newItem("id-3", "dup"), newItem("id-4", "team/slack"),
		newItem("id-5", "githubber"),
	}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	clock := sysmem.NewClock(time.Now())
	return f, NewStore(srv.URL, time.Minute, clock, nil), clock
}

func TestLookup(t *testing.T) {
	_, s, _ := setup(t)
	ctx := context.Background()
	for key, want := range map[string]string{
		"id-1/password":       "p@ss",
		"github/username":     "u",
		"github/notes":        "the notes",
		"github/totp":         "123456",
		"github/api-key":      "k",
		"team/slack/password": "p@ss", // name with a slash
	} {
		v, err := s.Get(ctx, key)
		require.NoError(t, err, key)
		require.Equal(t, want, v, key)
	}
	for key, msg := range map[string]string{
		"nothing/password": "bwserve:nothing/password",
		"dup/password":     "bwserve:dup/password",
		"github/missing":   "bwserve:github/missing",
		"noslash":          "bwserve:noslash",
	} {
		_, err := s.Get(ctx, key)
		require.ErrorContains(t, err, msg)
		require.NotContains(t, err.Error(), "p@ss")
	}
}

func TestSyncAfterTTL(t *testing.T) {
	f, s, clock := setup(t)
	ctx := context.Background()
	_, err := s.Get(ctx, "github/password")
	require.NoError(t, err)
	_, err = s.Get(ctx, "github/password")
	require.NoError(t, err)
	require.Equal(t, 1, f.syncs)
	clock.Advance(2 * time.Minute)
	_, err = s.Get(ctx, "github/password")
	require.NoError(t, err)
	require.Equal(t, 2, f.syncs)
}

func TestFailedSync(t *testing.T) {
	f, s, _ := setup(t)
	f.syncOK = false
	_, err := s.Get(context.Background(), "github/password")
	require.ErrorContains(t, err, "sync")
	require.ErrorContains(t, err, "bwserve:github/password")
	f.syncOK = true
	_, err = s.Get(context.Background(), "github/password")
	require.NoError(t, err)
}

func TestLockedVault(t *testing.T) {
	f, s, _ := setup(t)
	f.status = "locked"
	_, err := s.Get(context.Background(), "github/password")
	require.ErrorContains(t, err, "locked")
	require.ErrorContains(t, err, "unlock")
	require.Equal(t, 0, f.syncs)
}

func TestNotRunning(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := l.Addr().String()
	require.NoError(t, l.Close())
	s := NewStore("http://"+addr, time.Minute, sysmem.NewClock(time.Now()), nil)
	_, err = s.Get(context.Background(), "github/password")
	require.ErrorContains(t, err, "bw serve is not running at http://"+addr)
}
