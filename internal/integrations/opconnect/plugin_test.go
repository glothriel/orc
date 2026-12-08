package opconnect

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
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

const token = "tok-secret"

const itemBody = `{"id":"i1","sections":[{"id":"s1","label":"Prod"}],"fields":[
 {"id":"f1","label":"password","value":"pw-top"},
 {"id":"f2","label":"password","value":"pw-prod","section":{"id":"s1"}},
 {"id":"f3","label":"dup","value":"a"},{"id":"f4","label":"dup","value":"b"}]}`

func fake(t *testing.T, calls *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f := r.URL.Query().Get("filter")
		switch {
		case r.URL.Path == "/v1/vaults" && f == `name eq "Dev"`:
			_, _ = w.Write([]byte(`[{"id":"v1","name":"Dev"}]`))
		case r.URL.Path == "/v1/vaults" && f == `name eq "Twin"`:
			_, _ = w.Write([]byte(`[{"id":"v2","name":"Twin"},{"id":"v3","name":"Twin"}]`))
		case r.URL.Path == "/v1/vaults" && f == `name eq "Locked"`:
			w.WriteHeader(http.StatusForbidden)
		case r.URL.Path == "/v1/vaults":
			_, _ = w.Write([]byte(`[]`))
		case r.URL.Path == "/v1/vaults/v1":
			_, _ = w.Write([]byte(`{"id":"v1","name":"Dev"}`))
		case r.URL.Path == "/v1/vaults/v1/items" && f == `title eq "Db"`:
			_, _ = w.Write([]byte(`[{"id":"i1","title":"Db"}]`))
		case r.URL.Path == "/v1/vaults/v1/items":
			_, _ = w.Write([]byte(`[]`))
		case r.URL.Path == "/v1/vaults/v1/items/i1":
			_, _ = w.Write([]byte(itemBody))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newStore(url string, clock *sysmem.Clock, tok string) *Store {
	return NewStore(url, func(context.Context) (string, error) { return tok, nil }, clock, time.Minute, http.DefaultClient)
}

func TestResolve(t *testing.T) {
	var calls atomic.Int32
	s := newStore(fake(t, &calls).URL, sysmem.NewClock(time.Unix(0, 0)), token)
	for key, want := range map[string]string{
		"Dev/Db/password":      "pw-top",
		"v1/i1/password":       "pw-top",
		"Dev/Db/f1":            "pw-top",
		"Dev/Db/Prod/password": "pw-prod",
		"Dev/Db/s1/f2":         "pw-prod",
	} {
		v, err := s.Get(context.Background(), key)
		require.NoError(t, err, key)
		require.Equal(t, want, v, key)
	}
}

func TestErrors(t *testing.T) {
	var calls atomic.Int32
	srv := fake(t, &calls)
	s := newStore(srv.URL, sysmem.NewClock(time.Unix(0, 0)), token)
	for key, msg := range map[string]string{
		"Dev/Db/dup":            "matches 2 fields",
		"Dev/Db/nope":           "not found",
		"Dev/Db/Nosec/password": "section",
		"Twin/Db/f":             "matches 2 vaults",
		"Locked/Db/f":           "invalid or lacks access",
		"Dev/Missing/f":         "item",
		"Dev/Db":                "want",
	} {
		_, err := s.Get(context.Background(), key)
		require.ErrorContains(t, err, "opconnect:"+key, key)
		require.ErrorContains(t, err, msg, key)
	}
	_, err := newStore(srv.URL, sysmem.NewClock(time.Unix(0, 0)), "wrong-token").Get(context.Background(), "Dev/Db/password")
	require.ErrorContains(t, err, "invalid or lacks access")
	require.False(t, strings.Contains(err.Error(), "wrong-token"))
	_, err = s.Get(context.Background(), "Dev/Db/dup")
	require.False(t, strings.Contains(err.Error(), "a"+"\"") || strings.Contains(err.Error(), token))
}

func TestNotRunning(t *testing.T) {
	var calls atomic.Int32
	srv := fake(t, &calls)
	url := srv.URL
	srv.Close()
	_, err := newStore(url, sysmem.NewClock(time.Unix(0, 0)), token).Get(context.Background(), "Dev/Db/password")
	require.ErrorContains(t, err, "Connect is not running at "+url)
}

func TestCache(t *testing.T) {
	var calls atomic.Int32
	clock := sysmem.NewClock(time.Unix(0, 0))
	s := newStore(fake(t, &calls).URL, clock, token)
	_, err := s.Get(context.Background(), "Dev/Db/password")
	require.NoError(t, err)
	n := calls.Load()
	require.NotZero(t, n)
	_, err = s.Get(context.Background(), "Dev/Db/Prod/password")
	require.NoError(t, err)
	require.Equal(t, n, calls.Load())
	clock.Advance(2 * time.Minute)
	_, err = s.Get(context.Background(), "Dev/Db/password")
	require.NoError(t, err)
	require.Greater(t, calls.Load(), n)
}

func TestPluginContract(t *testing.T) {
	t.Setenv("OPC_TOKEN", "t")
	var calls atomic.Int32
	srv := fake(t, &calls)
	built, err := Plugin().Build(plugin.PluginDeps{Secrets: secret.NewResolver(sysmem.NewClock(time.Unix(0, 0)))},
		yamlDecoder("{url: '"+srv.URL+"', token: 'env:OPC_TOKEN', cache_ttl: 5m}"))
	require.NoError(t, err)
	require.Equal(t, 5*time.Minute, built.SecretTTL)
	require.Zero(t, calls.Load(), "Build makes no call")
	plugin.TestPlugin(t, Plugin(), built)
}

func TestBuildDoesNotResolveToken(t *testing.T) {
	_, err := Plugin().Build(plugin.PluginDeps{Secrets: secret.NewResolver(sysmem.NewClock(time.Unix(0, 0)))},
		yamlDecoder("{token: 'env:OPC_UNSET_TOKEN'}"))
	require.NoError(t, err)
}

func TestCheck(t *testing.T) {
	refs := secret.NewChecker([]string{"opconnect"}, []string{"opconnect"})
	require.NoError(t, Plugin().Check(yamlDecoder("{token: 'env:X'}"), refs))
	require.NoError(t, Plugin().Check(yamlDecoder("{token: 'env:X', url: 'http://c:8080', cache_ttl: 0s}"), refs))
	require.Error(t, Plugin().Check(yamlDecoder("{token: 'env:X', extra: 1}"), refs))
	require.Error(t, Plugin().Check(yamlDecoder("{token: 'bwserve:abc'}"), refs))
	require.Error(t, Plugin().Check(yamlDecoder("{token: X}"), refs))
	require.Error(t, Plugin().Check(yamlDecoder("{}"), refs))
	require.Error(t, Plugin().Check(yamlDecoder("{token: 'env:X', cache_ttl: soon}"), refs))
	require.Error(t, Plugin().Check(yamlDecoder("{token: 'env:X', cache_ttl: -1m}"), refs))
}
