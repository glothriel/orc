package github

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Every GitHub remote form the sandbox meets (clone URLs, Cargo.toml git
// dependencies, .gitmodules) resolves to the gateway.
func TestGitEnvRewritesEveryGitHubRemoteForm(t *testing.T) {
	env, err := gitEnv("http://127.0.0.1:5000", "job-token")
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
		require.Equal(t, "http://x-access-token:job-token@127.0.0.1:5000/acme/api.git", strings.TrimSpace(string(out)), remote)
	}
}
