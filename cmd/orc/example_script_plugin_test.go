package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/expr"
	"orc/internal/plugin"
	"orc/internal/scriptplugin"
	"orc/internal/secret"
	sysmem "orc/internal/sys/memory"
)

const lokiExample = "../../examples/script-plugin-loki"

// stepRecorder is a core.Durable that runs every step once.
type stepRecorder struct{}

func (stepRecorder) Step(ctx context.Context, _ string, fn core.StepFunc, out any) error {
	v, err := fn(ctx)
	if err != nil || out == nil {
		return err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}
func (stepRecorder) Recv(context.Context, string, time.Duration, any) (bool, error) {
	return false, nil
}
func (stepRecorder) Send(context.Context, string, string, any) error { return nil }
func (stepRecorder) StartChild(context.Context, core.RunInput) error { return nil }

// lokiTunnel answers the tunnel.fetch of the worker file.
type lokiTunnel struct {
	mu   sync.Mutex
	reqs []string
}

func (l *lokiTunnel) RoundTrip(_ context.Context, proxy string, _ core.SandboxAccess, req *http.Request) (*http.Response, error) {
	l.mu.Lock()
	l.reqs = append(l.reqs, proxy+" "+req.URL.RequestURI())
	l.mu.Unlock()
	body := `{"data":{"result":[{"values":[["1","l1"],["2","l2"],["3","l3"]]}]}}`
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

// workerClient serves the worker file of the example as the control plane.
type workerClient struct {
	core.CPClient
	handler core.PluginBundleHandler
}

func (c workerClient) PluginBundles(ctx context.Context, have map[string]string) ([]core.PluginBundle, error) {
	return c.handler.PluginBundles(ctx, have)
}

func TestScriptPluginLokiExample(t *testing.T) {
	scripts, err := loadScriptPlugins(lokiExample + "/plugins")
	require.NoError(t, err)
	require.Len(t, scripts, 1)
	p := scripts[0]
	require.Equal(t, "loki", p.Name())

	alerts := `{"data":{"alerts":[{"labels":{"alertname":"HighErrorRate","service":"api"},"state":"firing","activeAt":"t1"}]}}`
	var mu sync.Mutex
	loki := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/prometheus/") {
			_, _ = w.Write([]byte(alerts))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"result":[{"values":[["1","boom"],["2","bang"]]}]}}`))
	}))
	defer loki.Close()

	cfg := map[string]any{"url": loki.URL, "api_key": "env:LOKI_API_KEY", "webhook_secret": "env:LOKI_HOOK_SECRET"}
	clock := sysmem.NewClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	secrets := secret.NewResolver(clock)
	t.Setenv("LOKI_API_KEY", "k")
	t.Setenv("LOKI_HOOK_SECRET", "s3cret")
	built, err := p.Build(plugin.PluginDeps{Clock: clock, Secrets: secrets}, nodeDecoder("loki", cfg))
	require.NoError(t, err)
	plugin.TestPluginWith(t, p, nodeDecoder("loki", cfg), built)

	ctx := context.Background()
	t.Run("hook", func(t *testing.T) {
		body := []byte(`{"labels":{"alertname":"HighErrorRate","service":"api"}}`)
		mac := hmac.New(sha256.New, []byte("s3cret"))
		mac.Write(body)
		refs, err := built.Source.Webhook(ctx, map[string][]string{"X-Signature": {hex.EncodeToString(mac.Sum(nil))}}, body)
		require.NoError(t, err)
		require.Equal(t, []core.EntityRef{{Source: "loki", Kind: "alert", ID: "HighErrorRate:api"}}, refs)

		_, err = built.Source.Webhook(ctx, map[string][]string{"X-Signature": {"bad"}}, body)
		require.ErrorIs(t, err, core.ErrUnauthorized)
	})

	t.Run("node", func(t *testing.T) {
		spec := core.NodeSpec{ID: "first-look", Type: "loki.query", Attrs: map[string]any{"logql": `{service="api"}`}}
		x := core.ExecContext{Node: "first-look", Number: 1, Prefix: "first-look#1", Durable: stepRecorder{}, Eval: expr.New(0)}
		nt := built.NodeTypes["loki.query"]
		require.Equal(t, []string{"found", "empty"}, nt.Ports(spec))
		out, err := nt.Execute(ctx, x, spec)
		require.NoError(t, err)
		require.Equal(t, "found", out.Port)
		require.Equal(t, map[string]any{"lines": []any{"boom", "bang"}}, out.Output)
	})

	t.Run("poll and diff", func(t *testing.T) {
		refs, _, err := built.Source.Changed(ctx, core.PollCursor{Name: "poll:loki"})
		require.NoError(t, err)
		require.Len(t, refs, 1)
		snap, err := built.Source.Fetch(ctx, refs[0])
		require.NoError(t, err)
		evs, err := built.Differ.Diff(nil, snap)
		require.NoError(t, err)
		require.Len(t, evs, 1)
		require.Equal(t, "loki.alert", evs[0].Type)
		require.Equal(t, "loki:api", evs[0].Subject)

		same, err := built.Differ.Diff(&snap, snap)
		require.NoError(t, err)
		require.Empty(t, same)

		// the alert resolved and fired again: the snapshot says "firing"
		// both times, only activeAt differs
		mu.Lock()
		alerts = strings.ReplaceAll(alerts, `"t1"`, `"t2"`)
		mu.Unlock()
		refs, _, err = built.Source.Changed(ctx, core.PollCursor{Name: "poll:loki"})
		require.NoError(t, err)
		again, err := built.Source.Fetch(ctx, refs[0])
		require.NoError(t, err)
		evs, err = built.Differ.Diff(&snap, again)
		require.NoError(t, err)
		require.Len(t, evs, 1)
		require.Equal(t, "HighErrorRate:api@t2", evs[0].DedupeKey)
	})

	t.Run("tool", func(t *testing.T) {
		tun := &lokiTunnel{}
		set := scriptplugin.NewWorkerSet(tun, map[string]any{"loki": map[string]any{"max_lines": 2}}, isBundled, nil)
		require.NoError(t, set.Sync(ctx, workerClient{handler: scriptplugin.Bundles(scripts, nil)}))
		require.Equal(t, []string{"loki"}, set.Proxies())
		capab, err := set.Capability("loki.logs")
		require.NoError(t, err)
		tools, err := capab.Tools(json.RawMessage(`{"service":"api"}`))
		require.NoError(t, err)
		require.Len(t, tools, 1)
		require.Equal(t, "query_logs", tools[0].Name)
		out, err := tools[0].Call(ctx, json.RawMessage(`{"minutes":5}`))
		require.NoError(t, err)
		require.Equal(t, "l2\nl3", out, "max_lines is 2")
		require.Len(t, tun.reqs, 1)
		require.True(t, strings.HasPrefix(tun.reqs[0], "loki /loki/api/v1/query_range?query="), tun.reqs[0])
		require.Contains(t, tun.reqs[0], "since=5m")
	})
}

func TestScriptPluginLokiExampleValidates(t *testing.T) {
	var out, errOut bytes.Buffer
	code := run([]string{"orc", "validate", "--config", lokiExample + "/orc.yaml", "--worker", lokiExample + "/worker.yaml", lokiExample + "/workflows"}, &out, &errOut)
	require.Equal(t, 0, code, out.String()+errOut.String())
}

func TestValidateChecksWorkerPluginConfig(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := dir + "/" + name
		require.NoError(t, os.WriteFile(p, []byte(body), 0o600))
		return p
	}
	plugins, err := filepath.Abs(lokiExample + "/plugins")
	require.NoError(t, err)
	cfg := write("orc.yaml", "workflows_dir: wf\nplugins_dir: "+plugins+"\nplugins:\n  loki: { url: 'https://l', api_key: 'env:K' }\n")
	good := write("good.yaml", "id: w\nplugins:\n  loki: { max_lines: 5 }\n")
	bad := write("bad.yaml", "id: w\nplugins:\n  loki: { max_lines: many }\n")
	other := write("other.yaml", "id: w\nplugins:\n  elsewhere: { anything: 1 }\n")
	wf := t.TempDir()
	validate := func(worker string) (int, string) {
		var out, errOut bytes.Buffer
		args := []string{"orc", "validate", "--config", cfg}
		if worker != "" {
			args = append(args, "--worker", worker)
		}
		code := run(append(args, wf), &out, &errOut)
		return code, errOut.String()
	}
	code, out := validate(good)
	require.Equal(t, 0, code, out)
	code, out = validate(bad)
	require.Equal(t, 1, code)
	require.Contains(t, out, "plugins.loki")
	code, out = validate(other) // no worker file for it here: skipped
	require.Equal(t, 0, code, out)
	code, out = validate("") // no worker.yaml: skipped
	require.Equal(t, 0, code, out)
}
