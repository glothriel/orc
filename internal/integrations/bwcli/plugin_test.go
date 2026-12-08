package bwcli

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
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

var fakeBinary string //nolint:gochecknoglobals // set once by TestMain

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "fakebw")
	if err != nil {
		panic(err)
	}
	fakeBinary = filepath.Join(dir, "bw")
	if out, err := exec.Command("go", "build", "-o", fakeBinary, "./testdata/fakebw").CombinedOutput(); err != nil {
		panic(string(out))
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

type yamlDecoder string

func (d yamlDecoder) Decode(v any) error {
	return yaml.UnmarshalWithOptions([]byte(d), v, yaml.DisallowUnknownField())
}

const (
	masterPassword = "master-password-value"
	clientSecret   = "the-client-secret"
)

type env struct {
	t     *testing.T
	store *Store
	clock *sysmem.Clock
	state string
	log   string
	pwf   string
	data  string
}

//nolint:gochecknoglobals // read-only test data
var items = []map[string]any{
	{"id": "id-1", "name": "github", "notes": "n", "login": map[string]any{"username": "bot", "password": "p@ss"},
		"fields": []map[string]any{{"name": "token", "value": "tok"}}},
	{"id": "id-2", "name": "github/enterprise", "login": map[string]any{"password": "ent"}},
	{"id": "id-3", "name": "dup", "login": map[string]any{"password": "a"}},
	{"id": "id-4", "name": "dup", "login": map[string]any{"password": "b"}},
}

func newEnv(t *testing.T, mutate func(map[string]any)) *env {
	t.Helper()
	dir := t.TempDir()
	e := &env{t: t, state: filepath.Join(dir, "state.json"), log: filepath.Join(dir, "log"), pwf: filepath.Join(dir, "pw"), data: filepath.Join(dir, "data")}
	require.NoError(t, os.WriteFile(e.pwf, []byte(masterPassword), 0o600))
	st := map[string]any{"password": masterPassword, "totp": "123456", "items": items}
	if mutate != nil {
		mutate(st)
	}
	b, _ := json.Marshal(st)
	require.NoError(t, os.WriteFile(e.state, b, 0o600))
	t.Setenv("FAKEBW_STATE", e.state)
	t.Setenv("FAKEBW_LOG", e.log)
	t.Setenv("TEST_BW_ID", "the-client-id")
	t.Setenv("TEST_BW_SECRET", clientSecret)
	e.clock = sysmem.NewClock(time.Now())
	resolve := func(_ context.Context, ref string) (string, error) {
		return os.Getenv(strings.TrimPrefix(ref, "env:")), nil
	}
	e.store = newStore(StoreConfig{PasswordFile: e.pwf, ClientIDRef: "env:TEST_BW_ID", ClientSecretRef: "env:TEST_BW_SECRET",
		Server: "https://vault.example", AppDataDir: filepath.Join(e.data, "bwcli"), TTL: time.Minute}, fakeBinary, resolve, e.clock)
	return e
}

type call struct {
	Args         []string `json:"args"`
	Session      string   `json:"session"`
	Appdata      string   `json:"appdata"`
	ClientID     string   `json:"clientid"`
	ClientSecret string   `json:"clientsecret"`
}

func (e *env) calls() []call {
	b, _ := os.ReadFile(e.log)
	var out []call
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if l == "" {
			continue
		}
		var c call
		require.NoError(e.t, json.Unmarshal([]byte(l), &c))
		out = append(out, c)
	}
	return out
}

func (e *env) count(sub string) int {
	n := 0
	for _, c := range e.calls() {
		if strings.Join(c.Args, " ") == sub || c.Args[0] == sub {
			n++
		}
	}
	return n
}

func TestPluginContract(t *testing.T) {
	deps := plugin.PluginDeps{Clock: sysmem.NewClock(time.Now()), Secrets: secret.NewResolver(sysmem.NewClock(time.Now())), DataDir: t.TempDir()}
	built, err := Plugin().Build(deps, yamlDecoder("{password_file: /tmp/pw, client_id: 'env:A', client_secret: 'env:B', cache_ttl: 30s}"))
	require.NoError(t, err)
	require.NotNil(t, built.SecretStore)
	require.Equal(t, 30*time.Second, built.SecretTTL)
	plugin.TestPlugin(t, Plugin(), built)
}

func TestBuildRunsNothing(t *testing.T) {
	deps := plugin.PluginDeps{Clock: sysmem.NewClock(time.Now()), Secrets: secret.NewResolver(sysmem.NewClock(time.Now())), DataDir: t.TempDir()}
	_, err := Plugin().Build(deps, yamlDecoder("{password_file: /nope, client_id: 'env:A', client_secret: 'env:B', binary: /does/not/exist}"))
	require.NoError(t, err)
	_, err = os.Stat(filepath.Join(deps.DataDir, "bwcli"))
	require.True(t, os.IsNotExist(err))
}

func TestCheck(t *testing.T) {
	refs := secret.NewChecker([]string{"op", "bwcli"}, []string{"op", "bwcli"})
	good := "password_file: /run/pw, client_id: 'env:A', client_secret: 'env:B'"
	require.NoError(t, Plugin().Check(yamlDecoder("{"+good+", server: 'https://x', binary: /usr/bin/bw, cache_ttl: 1m}"), refs))
	for name, cfg := range map[string]string{
		"relative":       "{password_file: pw, client_id: 'env:A', client_secret: 'env:B'}",
		"no file":        "{client_id: 'env:A', client_secret: 'env:B'}",
		"no id":          "{password_file: /pw, client_secret: 'env:B'}",
		"no secret":      "{password_file: /pw, client_id: 'env:A'}",
		"id from op":     "{password_file: /pw, client_id: 'op:v/i/f', client_secret: 'env:B'}",
		"secret from op": "{password_file: /pw, client_id: 'env:A', client_secret: 'op:v/i/f'}",
		"bare id":        "{password_file: /pw, client_id: A, client_secret: 'env:B'}",
		"unknown key":    "{" + good + ", foo: 1}",
		"bad ttl":        "{" + good + ", cache_ttl: soon}",
	} {
		require.Error(t, Plugin().Check(yamlDecoder(cfg), refs), name)
	}
}

func TestGetFields(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	for key, want := range map[string]string{
		"github/username": "bot", "github/password": "p@ss", "github/notes": "n", "github/token": "tok",
		"id-1/password": "p@ss", "github/enterprise/password": "ent", "github/totp": "123456",
	} {
		got, err := e.store.Get(ctx, key)
		require.NoError(t, err, key)
		require.Equal(t, want, got, key)
	}
	for key, msg := range map[string]string{
		"github": "want bwcli:<item>/<field>", "github/missing": "no field", "nothing/password": "no item",
		"dup/password": "2 items have that name",
	} {
		_, err := e.store.Get(ctx, key)
		require.ErrorContains(t, err, msg, key)
	}
}

func TestArgsAndEnvironment(t *testing.T) {
	e := newEnv(t, nil)
	_, err := e.store.Get(context.Background(), "github/password")
	require.NoError(t, err)
	var args []string
	for _, c := range e.calls() {
		args = append(args, strings.Join(c.Args, " "))
		require.Equal(t, filepath.Join(e.data, "bwcli"), c.Appdata)
		if c.Args[0] == "login" {
			require.Equal(t, "the-client-id", c.ClientID)
		} else {
			require.Empty(t, c.ClientID)
			require.Empty(t, c.ClientSecret)
		}
		if c.Args[0] != "status" && c.Args[0] != "config" && c.Args[0] != "login" && c.Args[0] != "unlock" {
			require.Equal(t, "sess-1", c.Session)
		} else {
			require.Empty(t, c.Session)
		}
	}
	require.Equal(t, []string{"status", "config server https://vault.example", "login --apikey",
		"unlock --passwordfile " + e.pwf + " --raw", "sync", "get item github", "list items --search github"}, args)
	fi, err := os.Stat(filepath.Join(e.data, "bwcli"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), fi.Mode().Perm())
}

func TestAlreadyLoggedIn(t *testing.T) {
	e := newEnv(t, func(s map[string]any) { s["logged_in"] = true })
	_, err := e.store.Get(context.Background(), "github/password")
	require.NoError(t, err)
	require.Zero(t, e.count("login"))
	require.Zero(t, e.count("config"))
	require.Equal(t, 1, e.count("unlock"))
}

func TestRenewOnceAndRetry(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	_, err := e.store.Get(ctx, "github/password")
	require.NoError(t, err)
	// the session expires: the next command is answered "locked"
	b, _ := os.ReadFile(e.state)
	var st map[string]any
	require.NoError(t, json.Unmarshal(b, &st))
	st["expire_next"] = true
	b, _ = json.Marshal(st)
	require.NoError(t, os.WriteFile(e.state, b, 0o600))
	e.clock.Advance(2 * time.Minute)
	got, err := e.store.Get(ctx, "github/password")
	require.NoError(t, err)
	require.Equal(t, "p@ss", got)
	require.Equal(t, 2, e.count("unlock"))
	require.Equal(t, 1, e.count("login"))
}

func TestLockedAnswerRetriesOnlyOnce(t *testing.T) {
	e := newEnv(t, func(s map[string]any) { s["always_locked"] = true })
	_, err := e.store.Get(context.Background(), "github/password")
	require.Error(t, err)
	require.Equal(t, 2, e.count("unlock"))
	require.Equal(t, 2, e.count("sync"))
}

func TestSyncSharedAndAfterTTL(t *testing.T) {
	e := newEnv(t, func(s map[string]any) { s["sync_delay_ms"] = 300 })
	ctx := context.Background()
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := e.store.Get(ctx, "github/password")
			require.NoError(t, err)
		}()
	}
	wg.Wait()
	require.Equal(t, 1, e.count("sync"))
	require.Equal(t, 1, e.count("unlock"))
	_, err := e.store.Get(ctx, "github/password")
	require.NoError(t, err)
	require.Equal(t, 1, e.count("sync"))
	e.clock.Advance(2 * time.Minute)
	_, err = e.store.Get(ctx, "github/password")
	require.NoError(t, err)
	require.Equal(t, 2, e.count("sync"))
}

func TestPasswordFilePermissions(t *testing.T) {
	for _, mode := range []os.FileMode{0o640, 0o604, 0o644, 0o660} {
		e := newEnv(t, nil)
		require.NoError(t, os.Chmod(e.pwf, mode))
		_, err := e.store.Get(context.Background(), "github/password")
		require.ErrorContains(t, err, "readable by group or others", mode.String())
		require.Zero(t, e.count("unlock"))
	}
	e := newEnv(t, nil)
	require.NoError(t, os.Chmod(e.pwf, 0o400))
	_, err := e.store.Get(context.Background(), "github/password")
	require.NoError(t, err)
}

func TestFailureFirstUseIsNotSticky(t *testing.T) {
	e := newEnv(t, nil)
	require.NoError(t, os.WriteFile(e.pwf, []byte("wrong"), 0o600))
	_, err := e.store.Get(context.Background(), "github/password")
	require.Error(t, err)
	require.NoError(t, os.WriteFile(e.pwf, []byte(masterPassword), 0o600))
	_, err = e.store.Get(context.Background(), "github/password")
	require.NoError(t, err)
}

func TestErrorsCarryNoSecret(t *testing.T) {
	// the fake bw echoes the session and the client secret on every failure
	for name, mutate := range map[string]func(*env){
		"wrong password": func(e *env) { require.NoError(t, os.WriteFile(e.pwf, []byte("wrong"), 0o600)) },
		"bad api key":    func(e *env) { t.Setenv("TEST_BW_SECRET", "the-wrong-secret") },
		"locked":         func(e *env) { e.store.cfg.Server = "" },
	} {
		e := newEnv(t, func(s map[string]any) {
			if name == "locked" {
				s["always_locked"] = true
			}
		})
		mutate(e)
		_, err := e.store.Get(context.Background(), "github/password")
		require.Error(t, err, name)
		for _, secretValue := range []string{masterPassword, clientSecret, "the-wrong-secret", "sess-", "wrong", "Invalid", "p@ss"} {
			require.NotContains(t, err.Error(), secretValue, name)
		}
		require.Contains(t, err.Error(), "bw ", name)
	}
}

func TestMissingBinary(t *testing.T) {
	e := newEnv(t, nil)
	e.store.run = commandRunner{binary: "/does/not/exist"}
	_, err := e.store.Get(context.Background(), "github/password")
	require.ErrorContains(t, err, "bw status: the command could not be run")
}
