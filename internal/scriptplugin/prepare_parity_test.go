package scriptplugin

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/plugin"
	"orc/internal/script"
	"orc/internal/secret"
	sysmem "orc/internal/sys/memory"
)

// TestPrepareParity runs the same body as an orc.yaml prepare and as a script
// plugin prepare: it sees an equal req and grant and ends the same way.
func TestPrepareParity(t *testing.T) {
	const dump = `req.headers["x-out"] = JSON.stringify({m: req.method, p: req.path, q: req.query, a: grant.access.gate, j: grant.job, push: grant.push, repos: grant.repos});`
	cases := []struct {
		name   string
		body   string
		url    string
		header http.Header
		check  func(t *testing.T, req *http.Request, err error)
	}{
		{name: "query and grant", body: dump, url: "/x?service=git-upload-pack", check: func(t *testing.T, req *http.Request, err error) {
			require.NoError(t, err)
			require.JSONEq(t, `{"m":"GET","p":"/x","q":{"service":"git-upload-pack"},"a":{"use":true},"j":"job1","push":[{"repo":"a/b","branch":"c"}],"repos":["a/b"]}`, req.Header.Get("X-Out"))
		}},
		{name: "repeated parameter", body: dump, url: "/x?a=1&a=2", check: func(t *testing.T, _ *http.Request, err error) {
			require.ErrorIs(t, err, cp.ErrRefused)
			require.Contains(t, err.Error(), `query parameter "a" is repeated`)
		}},
		{name: "header spellings", body: `
			if (req.headers["AUTHORIZATION"] !== "old") refuse("read");
			req.headers["Authorization"] = "new";
			delete req.headers["X-DROP"];
			req.headers["x-Added"] = "1";
			req.path = "/y";`,
			url: "/x", header: http.Header{"Authorization": {"old"}, "X-Drop": {"1"}}, check: func(t *testing.T, req *http.Request, err error) {
				require.NoError(t, err)
				require.Equal(t, "new", req.Header.Get("authorization"))
				require.Empty(t, req.Header.Get("x-drop"))
				require.Equal(t, "1", req.Header.Get("X-Added"))
				require.Equal(t, "/y", req.URL.Path)
			}},
		{name: "bad header", body: `req.headers["x"] = 1;`, url: "/x", check: func(t *testing.T, _ *http.Request, err error) {
			require.ErrorIs(t, err, cp.ErrScript)
			require.Contains(t, err.Error(), "must be a string")
		}},
		{name: "refuse", body: `refuse("no")`, url: "/x", check: func(t *testing.T, _ *http.Request, err error) {
			require.ErrorIs(t, err, cp.ErrRefused)
		}},
	}
	grant := core.JobGrant{
		Job: "job1", Repos: []string{"a/b"}, Push: []core.PushRef{{Repo: "a/b", Branch: "c"}},
		Access: map[string]map[string]any{"gate": {"use": true}},
	}
	clock := sysmem.NewClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	for _, tc := range cases {
		newReq := func() *http.Request {
			req, err := http.NewRequest(http.MethodGet, "http://sandbox"+tc.url, nil)
			require.NoError(t, err)
			for k, v := range tc.header {
				req.Header[k] = v
			}
			return req
		}
		t.Run(tc.name+"/orc.yaml", func(t *testing.T) {
			s, err := script.Compile("gate", cp.ScriptParams, tc.body)
			require.NoError(t, err)
			base, _ := url.Parse("http://up.example")
			px := &cp.ScriptProxy{Name: "gate", Base: base, Script: s, Secrets: secret.NewResolver(clock)}
			req := newReq()
			tc.check(t, req, px.Prepare(context.Background(), "w", grant, req))
		})
		t.Run(tc.name+"/script plugin", func(t *testing.T) {
			src := `export const configSchema = {type: "object", additionalProperties: false, required: ["url"], properties: {url: {type: "string"}}};
export const proxies = { gate: { url: (cfg) => cfg.url, prepare(cfg, { req, grant, secret, refuse }) {` + tc.body + `} } };`
			ps, err := Load(writeDir(t, map[string]string{"gate.js": src}))
			require.NoError(t, err)
			c, err := ps[0].Build(plugin.PluginDeps{Clock: clock, Secrets: secret.NewResolver(clock)}, mapDecoder{"url": "http://up.example"})
			require.NoError(t, err)
			req := newReq()
			tc.check(t, req, c.Proxies["gate"].Prepare(context.Background(), "w", grant, req))
		})
	}
}
