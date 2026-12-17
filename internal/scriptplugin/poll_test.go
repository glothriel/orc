package scriptplugin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/plugin"
	"orc/internal/secret"
	sysmem "orc/internal/sys/memory"
)

const pollJS = `
export const configSchema = {
  type: "object", additionalProperties: false, required: ["url"],
  properties: { url: { type: "string" }, every: { type: "string", default: "30s" } },
};
export const eventTypes = { alert: { summary: "An alert fired" } };
export const proxies = { pollee: { url: (cfg) => cfg.url } };
export const poll = {
  interval: (cfg) => cfg.every,
  async run(cfg, cursor, { fetch }) {
    if (cfg.url.endsWith("/bad")) throw new Error("upstream down");
    const r = await fetch("pollee", "/alerts");
    return { entities: r.json().alerts.map((a) => ({ kind: "alert", id: a.name, data: a })), cursor: (cursor || 0) + 1 };
  },
};
export function hook(cfg, { headers, body, hmacSha256 }) {
  if (headers["x-sig"] !== "ok") return { status: 401 };
  if (headers["x-events"]) return { events: [] };
  return { entities: [{ kind: "alert", id: JSON.parse(body).name }] };
}
export async function fetch(cfg, ref, { fetch }) {
  const r = await fetch("pollee", "/alerts");
  const a = r.json().alerts.find((x) => x.name === ref.id);
  return { data: a };
}
export function diff(prev, cur) {
  const isNew = !prev || prev.data.activeAt !== cur.data.activeAt;
  if (cur.data.state !== "firing" || !isNew) return [];
  if (cur.data.rogue) return [{ type: "other", subject: "pollee:x", data: {} }];
  return [{ type: "alert", subject: "pollee:" + cur.id, data: { name: cur.id } }];
}
`

func buildPoll(t *testing.T, files map[string]string, url string) (plugin.Contribution, error) {
	t.Helper()
	ps, err := Load(writeDir(t, files))
	require.NoError(t, err)
	clock := sysmem.NewClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	c, err := ps[0].Build(plugin.PluginDeps{Clock: clock, Secrets: secret.NewResolver(clock)}, mapDecoder{"url": url})
	if err != nil {
		return c, err
	}
	return plugin.Check(ps[0].Name(), c)
}

func alertServer(alerts *string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(*alerts))
	}))
}

func TestPollSourceAndDiff(t *testing.T) {
	alerts := `{"alerts":[{"name":"a","state":"firing","activeAt":"t1"},{"name":"b","state":"pending","activeAt":"t1"}]}`
	srv := alertServer(&alerts)
	defer srv.Close()
	c, err := buildPoll(t, map[string]string{"pollee.js": pollJS}, srv.URL)
	require.NoError(t, err)
	require.Equal(t, 30*time.Second, c.PollInterval)
	require.NotNil(t, c.Source)
	require.Nil(t, c.Hook)
	ctx := context.Background()

	refs, cur, err := c.Source.Changed(ctx, core.PollCursor{Name: "poll:pollee"})
	require.NoError(t, err)
	require.Equal(t, "poll:pollee", cur.Name)
	require.Equal(t, []core.EntityRef{{Source: "pollee", Kind: "alert", ID: "a"}, {Source: "pollee", Kind: "alert", ID: "b"}}, refs)

	a, err := c.Source.Fetch(ctx, refs[0])
	require.NoError(t, err)
	require.Equal(t, "firing", a.Data["state"])
	evs, err := c.Differ.Diff(nil, a)
	require.NoError(t, err)
	require.Len(t, evs, 1)
	require.Equal(t, "pollee.alert", evs[0].Type)
	require.Equal(t, "pollee:a", evs[0].Subject)
	require.Equal(t, "pollee:alert:a:alert", evs[0].DedupeKey)

	// the same activeAt is no new event; a new one is a re-fire
	evs, err = c.Differ.Diff(&a, a)
	require.NoError(t, err)
	require.Empty(t, evs)
	again := a
	again.Data = map[string]any{"name": "a", "state": "firing", "activeAt": "t2"}
	evs, err = c.Differ.Diff(&a, again)
	require.NoError(t, err)
	require.Len(t, evs, 1)

	// a webhook ref of a polled entity ends in the same event key
	refs, err = c.Source.Webhook(ctx, map[string][]string{"X-Sig": {"ok"}}, []byte(`{"name":"a"}`))
	require.NoError(t, err)
	require.Equal(t, []core.EntityRef{{Source: "pollee", Kind: "alert", ID: "a"}}, refs)
	snap, err := c.Source.Fetch(ctx, refs[0])
	require.NoError(t, err)
	evs2, err := c.Differ.Diff(nil, snap)
	require.NoError(t, err)
	require.Equal(t, "pollee:alert:a:alert", evs2[0].DedupeKey)

	_, err = c.Source.Webhook(ctx, map[string][]string{}, []byte(`{}`))
	require.ErrorIs(t, err, core.ErrUnauthorized)
	_, err = c.Source.Webhook(ctx, map[string][]string{"X-Sig": {"ok"}, "X-Events": {"1"}}, []byte(`{}`))
	require.ErrorContains(t, err, "returned events")

	rogue := a
	rogue.Data = map[string]any{"state": "firing", "activeAt": "t9", "rogue": true}
	_, err = c.Differ.Diff(nil, rogue)
	require.ErrorContains(t, err, "undeclared event type")
}

func TestPollThrowKeepsCursor(t *testing.T) {
	alerts := `{"alerts":[]}`
	srv := alertServer(&alerts)
	defer srv.Close()
	c, err := buildPoll(t, map[string]string{"pollee.js": pollJS}, srv.URL)
	require.NoError(t, err)
	_, _, err = c.Source.Changed(context.Background(), core.PollCursor{Name: "k"})
	require.NoError(t, err)

	bad, err := buildPoll(t, map[string]string{"pollee.js": pollJS}, srv.URL+"/bad")
	require.NoError(t, err)
	since := core.PollCursor{Name: "k", At: time.Unix(5, 0)}
	_, got, err := bad.Source.Changed(context.Background(), since)
	require.ErrorContains(t, err, "upstream down")
	require.Equal(t, since, got)
}

func TestPollLoadErrors(t *testing.T) {
	for name, src := range map[string]string{
		"no diff":        `export const poll = {interval: "30s", run() { return {entities: []}; }};`,
		"short interval": `export const poll = {interval: "5s", run() {}}; export function diff() {}`,
		"bad interval":   `export const poll = {interval: "soon", run() {}}; export function diff() {}`,
		"hook no fetch":  `export const poll = {interval: "30s", run() {}}; export function diff() {} export function hook() {}`,
		"diff alone":     `export function diff() {}`,
		"no run":         `export const poll = {interval: "30s"}; export function diff() {}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(writeDir(t, map[string]string{"pp.js": src}))
			require.Error(t, err)
		})
	}
}

func TestPollIntervalFunctionUnderMinimum(t *testing.T) {
	srv := alertServer(new(string))
	defer srv.Close()
	src := `export const configSchema = {type: "object", additionalProperties: false, properties: {url: {type: "string"}}};
export const poll = {interval: () => "1s", run() { return {entities: []}; }};
export function diff() { return []; }`
	_, err := buildPoll(t, map[string]string{"pp.js": src}, srv.URL)
	require.ErrorContains(t, err, "minimum")
}
