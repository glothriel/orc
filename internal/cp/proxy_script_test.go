package cp_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/script"
	"orc/internal/secret"
)

// gitScript is the git push policy as a prepare script.
const gitScript = `
const repos = ["acme/app", "acme/lib"];
const same = (a, b) => a.toLowerCase() === b.toLowerCase();
const pushBranches = ["bot/", "release"];
const m = /^\/([A-Za-z0-9_.-]+)\/([A-Za-z0-9_.-]+?)(?:\.git)?\/(info\/refs|git-upload-pack|git-receive-pack)$/.exec(req.path);
if (!m) refuse(req.path + " is not a git smart HTTP path");
const repo = m[1] + "/" + m[2];
if (!repos.some(r => same(r, repo))) refuse("repository " + repo + " is not allowed");
const canPush = grant.push.some(p => same(p.repo, repo));
if (m[3] === "info/refs") {
  const svc = req.query.service;
  if (req.method !== "GET" || (svc !== "git-upload-pack" && svc !== "git-receive-pack")) refuse(req.method + " " + req.path);
  if (svc === "git-receive-pack" && !canPush) refuse("push to " + repo + ": this access is read only");
} else {
  if (req.method !== "POST") refuse(req.method + " " + req.path);
  if (m[3] === "git-receive-pack") {
    if (!canPush) refuse("push to " + repo + ": this access is read only");
    for (const ref of git.pushRefs(req)) {
      if (!ref.startsWith("refs/heads/")) refuse("push to " + repo + ": " + ref + " is not a branch");
      const b = ref.slice("refs/heads/".length);
      if (!pushBranches.some(p => p === b || (p.endsWith("/") && b.startsWith(p) && b.length > p.length)))
        refuse("push to " + repo + ": branch " + b + " is not among the push branches");
      if (!grant.push.some(p => same(p.repo, repo) && p.branch === b))
        refuse("push to " + repo + ": branch " + b + " is not this access's");
    }
  }
}
req.path = "/" + repo + ".git/" + m[3];
req.headers["Authorization"] = "Basic " + btoa("x-access-token:" + secret("env:TEST_GH_TOKEN"));
`

func scriptProxyAt(t *testing.T, name, body string, funcs map[string]cp.ScriptFunc, base *url.URL) *cp.ScriptProxy {
	t.Helper()
	s, err := script.Compile(name, cp.ScriptParams, body)
	require.NoError(t, err)
	return &cp.ScriptProxy{Name: name, Base: base, Script: s, Funcs: funcs, Secrets: secret.NewResolver(nil)}
}

func TestScriptGitPush(t *testing.T) {
	t.Setenv("TEST_GH_TOKEN", "gh-token")
	base, got := upstream(t)
	e := cp.NewEgress(map[string]cp.Proxy{"git": scriptProxyAt(t, "git", gitScript, nil, base)}, nil, nil)
	pusher := core.JobGrant{Job: "i/n/1", Push: []core.PushRef{{Repo: "acme/app", Branch: "bot/1"}, {Repo: "acme/app", Branch: "main"}}}
	update := func(ref string) string { return zero + " " + oid + " " + ref }
	push := pkt(update("refs/heads/bot/1")+"\x00report-status\n") + "0000" + "PACKDATA"

	code, _ := call(t, e, "git", http.MethodGet, "/Acme/App/info/refs?service=git-upload-pack", "", map[string]string{"Authorization": "Basic c2FuZGJveA=="})
	require.Equal(t, http.StatusOK, code)
	r := <-got
	require.Equal(t, "/Acme/App.git/info/refs", r.URL.Path)
	require.Equal(t, "service=git-upload-pack", r.URL.RawQuery)
	require.Equal(t, "Basic eC1hY2Nlc3MtdG9rZW46Z2gtdG9rZW4=", r.Header.Get("Authorization"))

	// read only
	code, body := call(t, e, "git", http.MethodGet, "/acme/app.git/info/refs?service=git-receive-pack", "", nil)
	require.Equal(t, http.StatusForbidden, code)
	require.Contains(t, body, "read only")
	code, _ = call(t, e, "git", http.MethodPost, "/acme/app.git/git-receive-pack", push, nil)
	require.Equal(t, http.StatusForbidden, code)
	require.Empty(t, got)

	// the access's branch, body whole
	code, body = callAs(t, e, pusher, "git", http.MethodPost, "/acme/app.git/git-receive-pack", push, nil)
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, "ok:"+push, body)
	<-got

	for _, c := range []struct{ name, repo, body, want string }{
		{"other branch", "acme/app", pkt(update("refs/heads/bot/2")+"\x00caps") + "0000", "not this access's"},
		{"one bad among good", "acme/app", pkt(update("refs/heads/bot/1")+"\x00caps") + pkt(update("refs/heads/bot/2")) + "0000", "bot/2"},
		{"granted but not a push branch", "acme/app", pkt(update("refs/heads/main")+"\x00caps") + "0000", "push branches"},
		{"tag", "acme/app", pkt(update("refs/tags/v1")+"\x00caps") + "0000", "not a branch"},
		{"other repository", "acme/lib", pkt(update("refs/heads/bot/1")+"\x00caps") + "0000", "read only"},
		{"repository not allowed", "acme/other", "0000", "not allowed"},
		{"no commands", "acme/app", "0000", "no ref updates"},
		{"garbage", "acme/app", "zzzz", "pkt-line length"},
		{"truncated", "acme/app", "0040abc", "malformed"},
	} {
		code, body := callAs(t, e, pusher, "git", http.MethodPost, "/"+c.repo+".git/git-receive-pack", c.body, nil)
		require.Equal(t, http.StatusForbidden, code, c.name)
		require.Contains(t, body, c.want, c.name)
	}
	code, body = callAs(t, e, pusher, "git", http.MethodPost, "/acme/app.git/git-receive-pack", push, map[string]string{"Content-Encoding": "gzip"})
	require.Equal(t, http.StatusForbidden, code)
	require.Contains(t, body, "Content-Encoding")
	require.Empty(t, got)
}

func TestScriptGitReposCase(t *testing.T) {
	t.Setenv("TEST_GH_TOKEN", "gh-token")
	for _, c := range []struct {
		name, list, repo string
		want             int
	}{
		{"mixed-case list, lower-case request", "Acme/API", "acme/api", http.StatusOK},
		{"lower-case list, mixed-case request", "acme/api", "Acme/API", http.StatusOK},
		{"unlisted repository", "Acme/API", "acme/other", http.StatusForbidden},
	} {
		t.Run(c.name, func(t *testing.T) {
			base, got := upstream(t)
			body := strings.Replace(gitScript, `["acme/app", "acme/lib"]`, `["`+c.list+`"]`, 1)
			e := cp.NewEgress(map[string]cp.Proxy{"git": scriptProxyAt(t, "git", body, nil, base)}, nil, nil)
			code, out := call(t, e, "git", http.MethodGet, "/"+c.repo+"/info/refs?service=git-upload-pack", "", nil)
			require.Equal(t, c.want, code, out)
			if c.want == http.StatusOK {
				<-got
			} else {
				require.Contains(t, out, "not allowed")
				require.Empty(t, got)
			}
		})
	}
}

func TestScriptFailures(t *testing.T) {
	base, got := upstream(t)
	hang := func(ctx context.Context, _ []any) (any, error) { <-ctx.Done(); return nil, ctx.Err() }
	mk := func(name, body string) *cp.ScriptProxy {
		return scriptProxyAt(t, name, body, map[string]cp.ScriptFunc{"p.hang": hang}, base)
	}
	timeout := mk("loop", `for(;;){}`)
	timeout.ScriptTimeout = 50 * time.Millisecond
	slow := mk("slow", `p.hang()`)
	slow.HelperTimeout = 50 * time.Millisecond
	e := cp.NewEgress(map[string]cp.Proxy{
		"refuse":  mk("refuse", `refuse("no way")`),
		"throw":   mk("throw", `throw new Error("boom")`),
		"loop":    timeout,
		"secret":  mk("secret", `secret("env:TEST_UNSET_SECRET_X")`),
		"bare":    mk("bare", `secret("TEST_UNSET_SECRET_X")`),
		"store":   mk("store", `secret("bad:k")`),
		"slow":    slow,
		"badpath": mk("badpath", `req.path = "x"`),
	}, nil, nil)
	for _, c := range []struct {
		svc  string
		code int
		want string
	}{
		{"refuse", http.StatusForbidden, "no way"},
		{"throw", http.StatusBadGateway, "boom"},
		{"loop", http.StatusBadGateway, "timed out"},
		{"secret", http.StatusBadGateway, "unset or empty"},
		{"bare", http.StatusBadGateway, "TEST_UNSET_SECRET_X"},
		{"store", http.StatusBadGateway, `no secret store "bad"`},
		{"slow", http.StatusBadGateway, "p.hang: timed out"},
		{"badpath", http.StatusBadGateway, "req.path"},
	} {
		code, body := call(t, e, c.svc, http.MethodGet, "/x", "", nil)
		require.Equal(t, c.code, code, c.svc)
		require.Contains(t, body, c.want, c.svc)
		if c.code == http.StatusBadGateway {
			require.Contains(t, body, "proxy "+c.svc, c.svc)
		}
	}
	require.Empty(t, got)
}

// TestScriptSlowHelpers: helpers slower than the script timeout, within
// their own deadline, do not fail the request.
func TestScriptSlowHelpers(t *testing.T) {
	base, got := upstream(t)
	slow := func(ctx context.Context, args []any) (any, error) {
		select {
		case <-time.After(200 * time.Millisecond):
			return "tok-" + args[0].(string), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	u := scriptProxyAt(t, "slow", `
req.headers["Authorization"] = "Bearer " + p.token("a");
if (git.pushRefs(req).length !== 1) refuse("refs");`, map[string]cp.ScriptFunc{"p.token": slow}, base)
	u.ScriptTimeout = 50 * time.Millisecond
	e := cp.NewEgress(map[string]cp.Proxy{"slow": u}, nil, nil)
	push := pkt(zero+" "+oid+" refs/heads/x") + "0000"
	code, body := call(t, e, "slow", http.MethodPost, "/git-receive-pack", push, map[string]string{"Authorization": "Bearer sandbox"})
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, "ok:"+push, body)
	require.Equal(t, "Bearer tok-a", (<-got).Header.Get("Authorization"))
}

func TestScriptHeaderCase(t *testing.T) {
	base, got := upstream(t)
	e := cp.NewEgress(map[string]cp.Proxy{
		"h": scriptProxyAt(t, "h", `
req.headers["X-GitHub-Api-Version"] = "2022-11-28";
delete req.headers["accept-encoding"];
req.headers["ANTHROPIC-BETA"] = req.headers["anthropic-beta"] + ",oauth";
`, nil, base),
	}, nil, nil)
	code, _ := call(t, e, "h", http.MethodGet, "/x", "", map[string]string{
		"X-Github-Api-Version": "old", "Accept-Encoding": "gzip", "Anthropic-Beta": "a",
	})
	require.Equal(t, http.StatusOK, code)
	r := <-got
	require.Equal(t, "2022-11-28", r.Header.Get("X-Github-Api-Version"))
	require.Empty(t, r.Header.Values("Accept-Encoding"))
	require.Equal(t, "a,oauth", r.Header.Get("Anthropic-Beta"))
}

func TestScriptSeesHost(t *testing.T) {
	base, got := upstream(t)
	body := `if (req.host !== "private.example.com") refuse("host: " + req.host); req.host = "evil";`
	e := cp.NewEgress(map[string]cp.Proxy{"h": scriptProxyAt(t, "h", body, nil, base)}, nil, nil)
	req := httptest.NewRequest(http.MethodGet, "http://private.example.com/x", nil)
	req.Host = "other"
	resp, err := e.Egress(context.Background(), "e1", "h", core.JobGrant{}, req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, base.Host, (<-got).Host)
}

func TestScriptRepeatedQuery(t *testing.T) {
	base, got := upstream(t)
	e := cp.NewEgress(map[string]cp.Proxy{"q": scriptProxyAt(t, "q", `req.query.service;`, nil, base)}, nil, nil)
	code, body := call(t, e, "q", http.MethodGet, "/x?service=a&service=b", "", nil)
	require.Equal(t, http.StatusForbidden, code)
	require.Contains(t, body, "repeated")
	require.Empty(t, got)
}

func TestScriptSeesEgressAndRepos(t *testing.T) {
	base, _ := upstream(t)
	body := `if (grant.access.git === undefined) refuse("no git egress: " + Object.keys(grant.access).join(","));
if (grant.access.git.read[0] !== "a/b") refuse("settings: " + JSON.stringify(grant.access.git));
if (grant.repos.join(",") !== "o/r,o/s") refuse("repos: " + grant.repos.join(","));`
	e := cp.NewEgress(map[string]cp.Proxy{"p": scriptProxyAt(t, "p", body, nil, base)}, nil, nil)

	granted := core.JobGrant{Access: map[string]map[string]any{"git": {"read": []any{"a/b"}}}, Repos: []string{"o/r", "o/s"}}
	code, msg := callAs(t, e, granted, "p", http.MethodGet, "/x", "", nil)
	require.Equal(t, http.StatusOK, code, msg)
	code, msg = callAs(t, e, core.JobGrant{Repos: []string{"o/r", "o/s"}}, "p", http.MethodGet, "/x", "", nil)
	require.Equal(t, http.StatusForbidden, code)
	require.Contains(t, msg, "no git egress")
	code, _ = call(t, e, "p", http.MethodGet, "/x", "", nil)
	require.Equal(t, http.StatusForbidden, code, "empty egress and repos are an empty object and array")
}

func TestRunScriptFuncDeadline(t *testing.T) {
	_, err := cp.RunScriptFunc(context.Background(), 20*time.Millisecond, "x.slow", func(ctx context.Context, _ []any) (any, error) {
		time.Sleep(time.Second)
		return nil, nil
	}, nil)
	require.ErrorContains(t, err, "x.slow: timed out after 20ms")
	v, err := cp.RunScriptFunc(context.Background(), 0, "x.ok", func(context.Context, []any) (any, error) { return 1, nil }, nil)
	require.NoError(t, err)
	require.Equal(t, 1, v)
}
