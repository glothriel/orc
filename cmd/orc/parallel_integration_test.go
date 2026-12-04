//go:build integration

package main

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	ghfake "orc/internal/integrations/github/fake"
	"orc/internal/sys"
)

const (
	parallelRepo = "org/app"
	appBot       = "my-app[bot]"
)

// TestParallelSameRepo runs testdata/parallel (build, change) in orc dev
// wiring: a label on a GitHub issue starts a map whose changes a and b run
// at the same time in one repository and c after both. Each change opens a
// pull request into "feature" and syncs with the current "feature" right
// before its merge; a and b write the same file, so the one merged second
// meets a conflict there and its agent resolves it in its session. The
// fake GitHub is a GitHub App host (orc authenticates with a test key)
// whose merges move the remote's branches through git merge-tree.
func TestParallelSameRepo(t *testing.T) {
	t.Setenv("ORC_UI_PASSWORD", "pw")
	t.Setenv("PAR_GH_SECRET", "s3")
	f := newParallelFixture(t)
	n := f.gh.AddIssue(parallelRepo, "Build", "Three changes.")
	f.startCP()
	f.startEdge()
	f.gh.AddLabel(parallelRepo, n, ghfake.User{Login: "alice"}, "go")
	id := f.waitInstanceOf("build")
	require.Regexp(t, `^build/github:org/app#1/[0-9a-f]{8}$`, id)
	f.requireDone(id)

	a, b, c := id+"/build/a", id+"/build/b", id+"/build/c"
	ia, ib := f.lastRun(a, "implement"), f.lastRun(b, "implement")
	require.True(t, ia.StartedAt.Before(ib.FinishedAt) && ib.StartedAt.Before(ia.FinishedAt),
		"a [%s, %s] and b [%s, %s] did not overlap", ia.StartedAt, ia.FinishedAt, ib.StartedAt, ib.FinishedAt)
	startC := f.lastRun(c, "implement").StartedAt
	for _, child := range []string{a, b} {
		require.True(t, f.lastRun(child, "merge").FinishedAt.Before(startC), "c started before %s was merged", child)
	}

	var conflicted string
	var conflict core.NodeRun
	for _, child := range []string{a, b} {
		for _, r := range f.runs(child, "rebase") {
			if r.Port == "conflict" {
				conflicted, conflict = child, r
			}
		}
	}
	require.NotEmpty(t, conflicted, "no pre-merge rebase met the conflict")
	require.Equal(t, []any{"CONFLICT.txt"}, conflict.Output["conflicts"])
	require.Equal(t, "rebased", f.lastRun(conflicted, "rebase").Port, "the rebase continued after the resolution")
	require.Equal(t, f.lastRun(conflicted, "implement").Output["session_id"], f.lastRun(conflicted, "resolve").Output["session_id"])
	bare := f.bare(parallelRepo)
	require.Equal(t, "a\nb", gitRun(t, bare, "show", "feature:CONFLICT.txt"))
	require.Equal(t, "a\nb", gitRun(t, bare, "show", "feature:c.txt"), "c started from both merges")
	require.Equal(t, "init", gitRun(t, bare, "log", "-1", "--format=%s", "main"), "main is untouched")
	// linear: one commit per change on top of the feature branch, no merges
	require.Empty(t, gitRun(t, bare, "rev-list", "--merges", "main..feature"))
	subjects := strings.Fields(strings.ReplaceAll(gitRun(t, bare, "log", "--format=%s", "main..feature"), "change ", "change-"))
	require.ElementsMatch(t, []string{"change-a", "change-b", "change-c", "feature"}, subjects)
	for _, ch := range []string{"a", "b", "c"} {
		pr, ok := f.gh.PR(parallelRepo, f.prByHead("change/"+ch))
		require.True(t, ok)
		require.Equal(t, "feature", pr.Base, ch)
		require.True(t, pr.Merged, ch)
	}
	require.Equal(t, []string{"built: a, b, c"}, stripMarkers(f.gh.CommentsBy(parallelRepo, n, appBot)))
	require.Positive(t, f.gh.AccessTokens(), "orc used installation tokens of the app")
}

// newParallelFixture creates the remote org/app (main, and feature one
// commit ahead), a GitHub App key and the configs with testdata/parallel
// as the definitions directory and webhooks from the fake. Both configs
// name the organization (org/*), not the repository: the App's
// installation, the poller, webhooks and the edge go by the pattern.
func newParallelFixture(t *testing.T) *demoFixture {
	t.Helper()
	f := newFlowFixture(t)
	f.gh = ghfake.New(sys.NewClock(), appBot, "gh-tok") // the app's bot account writes
	manifest := "description: app\nbase: main\nmerge: squash\nvalidate: [\"true\"]\n"
	bare := makeRemote(t, f.remotes, parallelRepo, map[string]string{".orc/repo.yaml": manifest, "README.md": "app\n"})
	commitBranch(t, bare, "feature", map[string]string{"FEATURE.md": "feature\n"})
	f.gh.SetFile(parallelRepo, ".orc/repo.yaml", manifest)
	f.gh.SetMerger(gitMerger(f.remotes))

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	appDir := filepath.Join(f.dir, "gh-app")
	require.NoError(t, os.MkdirAll(appDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(appDir, "private-key.pem"),
		pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(appDir, "config.json"), []byte(`{"app_id": 99}`), 0o600))
	f.gh.SetApp(ghfake.App{ID: "99", Slug: "my-app", Public: &key.PublicKey, InstallationID: 5})

	f.scenario = filepath.Join(f.dir, "scenario.json")
	b, err := os.ReadFile("testdata/parallel-scenario.json")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(f.scenario, b, 0o600))
	defs, err := filepath.Abs("testdata/parallel")
	require.NoError(t, err)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := lis.Addr().String()
	require.NoError(t, lis.Close())
	orcYAML := filepath.Join(f.dir, "orc.yaml")
	require.NoError(t, os.WriteFile(orcYAML, []byte(fmt.Sprintf(`data_dir: data
definitions_dir: %s
listen: { http: %q }
auth: { username: admin, password_env: ORC_UI_PASSWORD }
github: { api_url: %q, app_dir: gh-app, webhook_secret_env: PAR_GH_SECRET, repos: ["org/*"], poll_interval: 1h }
`, defs, addr, f.gh.Server().URL)), 0o600))
	edgeYAML := filepath.Join(f.dir, "edge.yaml")
	require.NoError(t, os.WriteFile(edgeYAML, []byte(fmt.Sprintf(`id: laptop
root: edge-root
max_jobs: 4
git_url: "file://%s/{repo}.git"
repos: ["org/*"]
runners:
  claude: { command: %s, args: [--scenario, %s] }
`, f.remotes, bin("fakeagent"), f.scenario)), 0o600))
	f.cpCfg, err = loadCPConfig(orcYAML)
	require.NoError(t, err)
	f.edgeCfg, err = loadEdgeConfig(edgeYAML)
	require.NoError(t, err)
	f.gh.SetWebhook("http://"+addr+"/hooks/github", "s3")
	return f
}

// commitBranch creates branch in a bare repository from main with one
// commit of files.
func commitBranch(t *testing.T, bare, branch string, files map[string]string) {
	t.Helper()
	work := filepath.Join(t.TempDir(), "work")
	gitRun(t, filepath.Dir(bare), "clone", "-q", bare, work)
	gitRun(t, work, "checkout", "-q", "-b", branch)
	writeFiles(t, work, files)
	gitRun(t, work, "add", "-A")
	gitRun(t, work, "commit", "-qm", branch)
	gitRun(t, work, "push", "-q", "origin", branch)
}

// gitMerger merges a pull request in its bare remote like GitHub: a
// squash commit, a merge commit (method merge) or the head's commits
// replayed onto the base (method rebase); conflicts are an error.
func gitMerger(remotes string) ghfake.Merger {
	return func(pr ghfake.PR, method string) error {
		bare := filepath.Join(remotes, pr.Repo+".git")
		git := func(args ...string) (string, error) {
			cmd := exec.Command("git", append([]string{"-C", bare}, args...)...)
			cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=gh", "GIT_AUTHOR_EMAIL=gh@x", "GIT_COMMITTER_NAME=gh", "GIT_COMMITTER_EMAIL=gh@x")
			out, err := cmd.Output()
			return strings.TrimSpace(string(out)), err
		}
		base, err := git("rev-parse", "refs/heads/"+pr.Base)
		if err != nil {
			return fmt.Errorf("base %s: %w", pr.Base, err)
		}
		head := "refs/heads/" + pr.Head
		tip := base
		if method == "rebase" {
			// replay the head's own commits onto the base, one by one
			mb, err := git("merge-base", base, head)
			if err != nil {
				return fmt.Errorf("merge-base: %w", err)
			}
			list, err := git("rev-list", "--reverse", mb+".."+head)
			if err != nil {
				return fmt.Errorf("rev-list: %w", err)
			}
			for _, c := range strings.Fields(list) {
				tree, err := git("merge-tree", "--write-tree", "--merge-base", c+"^", tip, c)
				if err != nil {
					return errors.New("merge conflict")
				}
				msg, err := git("log", "-1", "--format=%B", c)
				if err != nil {
					return fmt.Errorf("message: %w", err)
				}
				if tip, err = git("commit-tree", strings.Split(tree, "\n")[0], "-p", tip, "-m", msg); err != nil {
					return fmt.Errorf("commit: %w", err)
				}
			}
		} else {
			tree, err := git("merge-tree", "--write-tree", "refs/heads/"+pr.Base, head)
			if err != nil {
				return errors.New("merge conflict")
			}
			args := []string{"commit-tree", strings.Split(tree, "\n")[0], "-p", base, "-m", pr.Title}
			if method == "merge" {
				args = append(args, "-p", head)
			}
			if tip, err = git(args...); err != nil {
				return fmt.Errorf("commit: %w", err)
			}
		}
		if _, err := git("update-ref", "refs/heads/"+pr.Base, tip, base); err != nil {
			return fmt.Errorf("update %s: %w", pr.Base, err)
		}
		return nil
	}
}

// waitInstanceOf waits for the one instance of a definition.
func (f *demoFixture) waitInstanceOf(def string) string {
	f.t.Helper()
	var id string
	require.Eventually(f.t, func() bool {
		list, err := f.db().db.Instances().List(f.ctx, core.InstanceFilter{Definition: def})
		require.NoError(f.t, err)
		if len(list) == 1 {
			id = list[0].ID
		}
		return id != ""
	}, 30*time.Second, 50*time.Millisecond)
	return id
}

// prByHead returns the number of the last pull request of a head branch.
func (f *demoFixture) prByHead(head string) int {
	f.t.Helper()
	found := 0
	for n := 1; n < 30; n++ {
		if pr, ok := f.gh.PR(parallelRepo, n); ok && pr.Head == head {
			found = n
		}
	}
	require.NotZero(f.t, found, "no pull request from %s", head)
	return found
}

// requireDone waits for an instance and requires it to succeed.
func (f *demoFixture) requireDone(id string) {
	f.t.Helper()
	inst := f.wait(id)
	require.Equal(f.t, core.InstanceSuccess, inst.Status, inst.Error)
}

// bare is the path of the local remote of repo.
func (f *demoFixture) bare(repo string) string {
	return filepath.Join(f.remotes, repo+".git")
}

// stripMarkers drops the trailing "<!-- orc:... -->" marker of every comment.
func stripMarkers(comments []string) []string {
	out := make([]string, len(comments))
	for i, c := range comments {
		if j := strings.LastIndex(c, "\n\n<!-- orc:"); j >= 0 {
			c = c[:j]
		}
		out[i] = c
	}
	return out
}
