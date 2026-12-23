package github

import (
	"context"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/cp"
)

// The ssh remote forms the sandbox meets (Cargo.toml git dependencies,
// .gitmodules) resolve to https, which HTTPS_PROXY carries.
func TestGitEnvRewritesSSHRemotes(t *testing.T) {
	env, err := gitEnv()
	require.NoError(t, err)
	require.Equal(t, "true", env["CARGO_NET_GIT_FETCH_WITH_CLI"])

	for _, remote := range []string{
		"https://github.com/acme/api.git",
		"git@github.com:acme/api.git",
		"ssh://git@github.com/acme/api.git",
	} {
		cmd := exec.Command("git", "ls-remote", "--get-url", remote)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "HOME="+t.TempDir())
		for k, v := range env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		out, err := cmd.Output()
		require.NoError(t, err, remote)
		require.Equal(t, "https://github.com/acme/api.git", strings.TrimSpace(string(out)), remote)
	}
}

func TestReadSettings(t *testing.T) {
	ok := func(m map[string]any) {
		_, err := readSettings(m)
		require.NoError(t, err)
	}
	bad := func(m map[string]any) {
		_, err := readSettings(m)
		require.Error(t, err)
	}
	ok(map[string]any{"read": []any{"org/a", "org/*"}, "permissions": map[string]any{"contents": "write"}})
	bad(map[string]any{"read": []any{"*/a"}})
	bad(map[string]any{"read": []any{"org/a*"}})
	bad(map[string]any{"permissions": map[string]any{"contents": "rw"}})
	bad(map[string]any{"permissions": map[string]any{"contents": 1}})
	bad(map[string]any{"permissions": []any{"contents"}})
	bad(map[string]any{"permissions": map[string]any{}})
}

// scopedTokens records the scope of each token it gives.
type scopedTokens struct {
	account string
	scopes  []TokenScope
}

func (s *scopedTokens) Token(ctx context.Context) (string, error) {
	return s.ScopedToken(ctx, TokenScope{})
}

func (s *scopedTokens) ScopedToken(_ context.Context, scope TokenScope) (string, error) {
	s.scopes = append(s.scopes, scope)
	return "inst", nil
}

func (s *scopedTokens) Account() string { return s.account }

func TestTokenScopes(t *testing.T) {
	src := &scopedTokens{account: "org"}
	git, err := url.Parse(gitUpstream)
	require.NoError(t, err)
	px := &gitProxyImpl{repos: []string{"org/*"}, tokens: src, base: git, api: git, raw: git}
	do := func(host, method, target string, settings map[string]any, repos ...string) error {
		req := httptest.NewRequest(method, target, nil)
		req.URL.Host = host
		return px.Prepare(context.Background(), "w", core.JobGrant{Access: map[string]map[string]any{"github": settings}, Repos: repos}, req)
	}
	last := func() TokenScope { return src.scopes[len(src.scopes)-1] }
	fetch := "/any/thing/info/refs?service=git-upload-pack"

	// no read: the whole installation, contents read
	require.NoError(t, do("github.com", "GET", fetch, nil))
	require.Empty(t, last().Repositories)
	require.Equal(t, map[string]string{"contents": "read"}, last().Permissions)

	// read: bare names of the installation's account, plus the workspace's own
	require.NoError(t, do("api.github.com", "GET", "/x", map[string]any{"read": []any{"org/b", "Org/a"}}, "org/own", "other/own"))
	require.Equal(t, []string{"a", "b", "own"}, last().Repositories)
	// owner/* of the account needs none
	require.NoError(t, do("raw.githubusercontent.com", "GET", "/x", map[string]any{"read": []any{"org/*", "org/a"}}))
	require.Empty(t, last().Repositories)
	// an owner the installation does not cover is refused naming it
	err = do("api.github.com", "GET", "/x", map[string]any{"read": []any{"foreign/a"}})
	require.ErrorIs(t, err, cp.ErrRefused)
	require.ErrorContains(t, err, "foreign")
	err = do("api.github.com", "GET", "/x", map[string]any{"read": []any{"foreign/*"}})
	require.ErrorContains(t, err, "foreign")

	// permissions as given; any method on the API for an App token
	perms := map[string]any{"permissions": map[string]any{"issues": "write"}}
	require.NoError(t, do("api.github.com", "POST", "/repos/org/a/issues", perms))
	require.Equal(t, map[string]string{"issues": "write"}, last().Permissions)

	// a push does not take write by itself
	push := map[string]any{"push": []any{map[string]any{"repo": "org/a", "branch": "b"}}}
	require.NoError(t, do("github.com", "GET", "/org/a/info/refs?service=git-receive-pack", push))
	require.Nil(t, last().Permissions)

	// permissions shape the fetch, API and raw tokens, never the push
	push["permissions"] = map[string]any{"contents": "read", "issues": "write"}
	require.NoError(t, do("github.com", "GET", "/org/a/info/refs?service=git-receive-pack", push))
	require.Nil(t, last().Permissions)
	require.Empty(t, last().Repositories)
}
