package scriptplugin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/expr"
	"orc/internal/plugin"
	"orc/internal/secret"
	sysmem "orc/internal/sys/memory"
)

const slowJS = `
export const configSchema = {
  type: "object", additionalProperties: false, required: ["url"],
  properties: { url: { type: "string" } },
};
export const eventTypes = { ping: { summary: "x" } };
export const proxies = { slowy: { url: (cfg) => cfg.url, prepare(cfg, { req }) { req.headers["x-p"] = "1"; } } };
export const nodes = {
  wait: {
    params: { type: "object", additionalProperties: false },
    async run(cfg, params, { fetch }) { const r = await fetch("slowy", "/hang"); return { output: { s: r.status } }; },
  },
};
export function hook(cfg, { body }) {
  return { events: [{ type: "ping", subject: "slowy:x", data: { n: body.length } }] };
}
`

// A node whose fetch hangs does not hold up a webhook of the same plugin.
func TestSlowNodeFetchDoesNotBlockHook(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		<-release
	}))
	defer up.Close()
	defer close(release)

	ps, err := Load(writeDir(t, map[string]string{"slowy.js": slowJS}))
	require.NoError(t, err)
	clock := sysmem.NewClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	c, err := ps[0].Build(plugin.PluginDeps{Clock: clock, Secrets: secret.NewResolver(clock)}, mapDecoder{"url": up.URL})
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() {
		_, err := exec2(c.NodeTypes["slowy.wait"], "slowy.wait")
		done <- err
	}()
	<-started

	answered := make(chan core.HookResult, 1)
	go func() {
		r := httptest.NewRequest(http.MethodPost, "/hooks/slowy", strings.NewReader("{}"))
		answered <- c.Hook.ServeHook(httptest.NewRecorder(), r, "")
	}()
	select {
	case res := <-answered:
		require.Len(t, res.Events, 1)
	case <-time.After(5 * time.Second):
		t.Fatal("the webhook waited for the node's fetch")
	}
	select {
	case err := <-done:
		t.Fatalf("the node ended while its fetch hangs: %v", err)
	default:
	}
}

func exec2(nt core.NodeType, typ string) (core.Outcome, error) {
	spec := core.NodeSpec{ID: "n", Type: typ, Attrs: map[string]any{}}
	x := core.ExecContext{Node: "n", Number: 1, Prefix: "n#1", Durable: &recorder{steps: map[string][]byte{}}, Eval: expr.New(0)}
	return nt.Execute(context.Background(), x, spec)
}

// blockingTunnel hangs the requests of the path /hang until released.
type blockingTunnel struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingTunnel) RoundTrip(ctx context.Context, proxy string, access core.JobGrant, req *http.Request) (*http.Response, error) {
	if strings.HasPrefix(req.URL.Path, "/hang") {
		b.once.Do(func() { close(b.started) })
		select {
		case <-b.release:
		case <-ctx.Done():
		}
	}
	return (&fakeTunnel{}).RoundTrip(ctx, proxy, access, req)
}

func (b *blockingTunnel) ToolRoundTrip(ctx context.Context, proxy string, req *http.Request) (*http.Response, error) {
	return b.RoundTrip(ctx, proxy, core.JobGrant{}, req)
}

// A tool call whose tunnel.fetch hangs does not hold up the tool call of
// another workflow run.
func TestSlowToolCallDoesNotBlockOthers(t *testing.T) {
	tun := &blockingTunnel{started: make(chan struct{}), release: make(chan struct{})}
	defer close(tun.release)
	worker := strings.Replace(lokiWorker, `"/q?svc="`, `(minutes === 99 ? "/hang" : "/q") + "?svc="`, 1)
	set := newSet(tun, map[string]any{"loki": map[string]any{}})
	require.NoError(t, set.Sync(context.Background(), &fakeClient{files: map[string]string{"loki": worker}}))
	c, err := set.Tool("loki.logs")
	require.NoError(t, err)
	tools, err := c.MCPTools(json.RawMessage(`{"service":"api"}`))
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() {
		_, err := tools[0].Call(context.Background(), json.RawMessage(`{"minutes":99}`))
		done <- err
	}()
	<-tun.started

	got := make(chan string, 1)
	go func() {
		out, err := tools[0].Call(context.Background(), json.RawMessage(`{"minutes":5}`))
		if err != nil {
			out = err.Error()
		}
		got <- out
	}()
	select {
	case out := <-got:
		require.Equal(t, "b\nc|200|yes", out)
	case <-time.After(5 * time.Second):
		t.Fatal("a tool call waited for another one's tunnel.fetch")
	}
	select {
	case err := <-done:
		t.Fatalf("the hanging call ended: %v", err)
	default:
	}
}
