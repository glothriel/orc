package github_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/integrations/github"
	"orc/internal/integrations/github/fake"
	sysmem "orc/internal/sys/memory"
)

// appDir writes a GitHub App directory (config.json, private-key.pem)
// with a fresh test key; pkcs8 picks the key encoding.
func appDir(t *testing.T, key *rsa.PrivateKey, pkcs8 bool) string {
	t.Helper()
	dir := t.TempDir()
	der := x509.MarshalPKCS1PrivateKey(key)
	typ := "RSA PRIVATE KEY"
	if pkcs8 {
		var err error
		der, err = x509.MarshalPKCS8PrivateKey(key)
		require.NoError(t, err)
		typ = "PRIVATE KEY"
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "private-key.pem"), pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der}), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"app_id": 4242, "other": "x"}`), 0o600))
	return dir
}

func TestAppAuthentication(t *testing.T) {
	ctx := context.Background()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	for _, pkcs8 := range []bool{false, true} {
		creds, err := github.LoadAppDir(appDir(t, key, pkcs8))
		require.NoError(t, err)
		require.Equal(t, "4242", creds.ID)
	}
	creds, err := github.LoadAppDir(appDir(t, key, true))
	require.NoError(t, err)

	clock := sysmem.NewClock(t0())
	gh := fake.New(clock, "my-app[bot]", "inst-token")
	t.Cleanup(gh.Close)
	gh.SetApp(fake.App{ID: "4242", Slug: "my-app", Public: &key.PublicKey, InstallationID: 7})
	app := github.NewApp(gh.Server().URL, creds, "org/api", clock, nil)
	login, err := app.BotLogin(ctx)
	require.NoError(t, err)
	require.Equal(t, "my-app[bot]", login)

	c := github.NewClientWithTokens(gh.Server().URL, app, nil)
	gh.SetFile("org/api", ".orc/repo.yaml", "base: main\n")
	files := github.NewRepoFiles(c)
	for range 3 {
		_, err = files.Read(ctx, "org/api", "", ".orc/repo.yaml")
		require.NoError(t, err)
	}
	require.Equal(t, 1, gh.AccessTokens(), "the installation token is cached")
	clock.Advance(50 * time.Minute)
	_, err = files.Read(ctx, "org/api", "", ".orc/repo.yaml")
	require.NoError(t, err)
	require.Equal(t, 1, gh.AccessTokens(), "still valid for more than 5 minutes")
	clock.Advance(6 * time.Minute)
	_, err = files.Read(ctx, "org/api", "", ".orc/repo.yaml")
	require.NoError(t, err)
	require.Equal(t, 2, gh.AccessTokens(), "renewed shortly before it expires")

	// org/*: the organization's installation
	orgApp := github.NewApp(gh.Server().URL, creds, "org/*", clock, nil)
	tok, err := orgApp.Token(ctx)
	require.NoError(t, err)
	require.Equal(t, "inst-token", tok)

	// a key the app does not know is rejected
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	bad := github.NewApp(gh.Server().URL, github.AppCredentials{ID: "4242", Key: other}, "org/api", clock, nil)
	_, err = bad.Token(ctx)
	require.ErrorIs(t, err, core.ErrUnauthorized)
	_, err = github.NewApp(gh.Server().URL, github.AppCredentials{ID: "1", Key: key}, "org/api", clock, nil).BotLogin(ctx)
	require.ErrorIs(t, err, core.ErrUnauthorized, "iss must be the app")
}

func TestLoadAppDirErrors(t *testing.T) {
	dir := t.TempDir()
	_, err := github.LoadAppDir(dir)
	require.Error(t, err, "no config.json")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{}`), 0o600))
	_, err = github.LoadAppDir(dir)
	require.ErrorContains(t, err, "app_id")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"app_id": "12"}`), 0o600))
	_, err = github.LoadAppDir(dir)
	require.Error(t, err, "no key")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "private-key.pem"), []byte("nope"), 0o600))
	_, err = github.LoadAppDir(dir)
	require.ErrorContains(t, err, "no PEM block")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "private-key.pem"), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("x")}), 0o600))
	_, err = github.LoadAppDir(dir)
	require.Error(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{`), 0o600))
	_, err = github.LoadAppDir(dir)
	require.Error(t, err)
}
