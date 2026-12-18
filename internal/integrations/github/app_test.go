package github_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/integrations/github"
	"orc/internal/integrations/github/fake"
	sysmem "orc/internal/sys/memory"
)

// keyPEM encodes a test key; pkcs8 picks the encoding.
func keyPEM(t *testing.T, key *rsa.PrivateKey, pkcs8 bool) []byte {
	t.Helper()
	der := x509.MarshalPKCS1PrivateKey(key)
	typ := "RSA PRIVATE KEY"
	if pkcs8 {
		var err error
		der, err = x509.MarshalPKCS8PrivateKey(key)
		require.NoError(t, err)
		typ = "PRIVATE KEY"
	}
	return pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der})
}

func TestAppAuthentication(t *testing.T) {
	ctx := context.Background()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	for _, pkcs8 := range []bool{false, true} {
		creds, err := github.ParseAppCredentials("4242", keyPEM(t, key, pkcs8))
		require.NoError(t, err)
		require.Equal(t, "4242", creds.ID)
	}
	creds, err := github.ParseAppCredentials("4242", keyPEM(t, key, true))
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

func TestParseAppCredentialsErrors(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	good := keyPEM(t, key, false)
	for _, id := range []string{"", "abc", "0", "-3", "12.5"} {
		_, err = github.ParseAppCredentials(id, good)
		require.ErrorContains(t, err, "not a positive integer", id)
	}
	_, err = github.ParseAppCredentials("12", []byte("nope"))
	require.ErrorContains(t, err, "no PEM block")
	_, err = github.ParseAppCredentials("12", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("x")}))
	require.Error(t, err)
}

func TestAppScopedToken(t *testing.T) {
	ctx := context.Background()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	creds, err := github.ParseAppCredentials("4242", keyPEM(t, key, false))
	require.NoError(t, err)
	clock := sysmem.NewClock(t0())
	gh := fake.New(clock, "my-app[bot]", "inst-token")
	t.Cleanup(gh.Close)
	gh.SetApp(fake.App{ID: "4242", Slug: "my-app", Public: &key.PublicKey, InstallationID: 7, Repos: []string{"api", "web"}, Permissions: []string{"contents", "issues"}})
	app := github.NewApp(gh.Server().URL, creds, "org/api", clock, nil)

	scope := github.TokenScope{Repositories: []string{"web", "api"}, Permissions: map[string]string{"contents": "read"}}
	_, err = app.ScopedToken(ctx, scope)
	require.NoError(t, err)
	reqs := gh.AccessTokenRequests()
	require.Len(t, reqs, 1)
	require.JSONEq(t, `{"repositories":["web","api"],"permissions":{"contents":"read"}}`, reqs[0])

	// the same scope (any repository order) is cached; another scope is another token
	_, err = app.ScopedToken(ctx, github.TokenScope{Repositories: []string{"api", "web"}, Permissions: map[string]string{"contents": "read"}})
	require.NoError(t, err)
	require.Equal(t, 1, gh.AccessTokens())
	_, err = app.ScopedToken(ctx, github.TokenScope{Repositories: []string{"api"}, Permissions: map[string]string{"contents": "read"}})
	require.NoError(t, err)
	require.Equal(t, 2, gh.AccessTokens())
	_, err = app.Token(ctx)
	require.NoError(t, err)
	_, err = app.ScopedToken(ctx, github.TokenScope{})
	require.NoError(t, err)
	require.Equal(t, 3, gh.AccessTokens(), "no scope is the plain token, cached")
	require.JSONEq(t, `{}`, gh.AccessTokenRequests()[2])

	// renewed shortly before it expires
	clock.Advance(56 * time.Minute)
	_, err = app.ScopedToken(ctx, scope)
	require.NoError(t, err)
	require.Equal(t, 4, gh.AccessTokens())

	_, err = app.ScopedToken(ctx, github.TokenScope{Repositories: []string{"nope"}})
	require.ErrorContains(t, err, "nope")
	_, err = app.ScopedToken(ctx, github.TokenScope{Permissions: map[string]string{"deployments": "write"}})
	require.ErrorContains(t, err, "deployments")
}
