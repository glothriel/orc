package worker_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	sysmem "orc/internal/sys/memory"
	"orc/internal/transport/inproc"
	"orc/internal/worker"
)

// orderCP records what the worker does, in order.
type orderCP struct {
	mu     *sync.Mutex
	infos  chan core.WorkerInfo
	events *[]string
}

func (o *orderCP) Connected(_ context.Context, info core.WorkerInfo) error {
	o.mu.Lock()
	*o.events = append(*o.events, "connect")
	o.mu.Unlock()
	o.infos <- info
	return nil
}
func (o *orderCP) Message(context.Context, string, core.WorkerMessage) error { return nil }
func (o *orderCP) Disconnected(context.Context, string)                      {}

// fakePlugins fails the first failures syncs.
type fakePlugins struct {
	mu       *sync.Mutex
	events   *[]string
	failures int
}

func (f *fakePlugins) Sync(context.Context, core.CPClient) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	*f.events = append(*f.events, "sync")
	if f.failures > 0 {
		f.failures--
		return errors.New("control plane is down")
	}
	return nil
}

func (f *fakePlugins) Proxies() []string { return []string{"loki"} }

func (f *fakePlugins) ToolProxies() map[string][]string {
	return map[string][]string{"loki.logs": {"loki"}}
}

func runWithPlugins(t *testing.T, failures int) (infos chan core.WorkerInfo, events func() []string, clock *sysmem.Clock) {
	t.Helper()
	var mu sync.Mutex
	var log []string
	hub := inproc.NewHub()
	cp := &orderCP{mu: &mu, infos: make(chan core.WorkerInfo, 4), events: &log}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = hub.Serve(ctx, cp); close(done) }()
	clock = sysmem.NewClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	plugins := &fakePlugins{mu: &mu, events: &log, failures: failures}
	w := worker.New(worker.Config{ID: "e1", Root: t.TempDir(), Proxies: []string{"git"}},
		worker.Deps{Client: hub.Client(), Plugins: plugins, Handlers: core.NewRegistry[core.JobHandler](), Clock: clock})
	wctx, wcancel := context.WithCancel(ctx)
	wdone := make(chan struct{})
	go func() { _ = w.Run(wctx); close(wdone) }()
	t.Cleanup(func() { wcancel(); <-wdone; cancel(); <-done })
	return cp.infos, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), log...)
	}, clock
}

func TestWorkerSyncsPluginsBeforeConnect(t *testing.T) {
	infos, events, _ := runWithPlugins(t, 0)
	info := <-infos
	require.Equal(t, []string{"git", "loki"}, info.Proxies)
	require.Equal(t, []string{"sync", "connect"}, events())
}

func TestWorkerFailedSyncFailsTheAttempt(t *testing.T) {
	infos, events, clock := runWithPlugins(t, 1)
	clock.BlockUntil(1) // the backoff after the failed attempt
	require.Equal(t, []string{"sync"}, events())
	clock.Advance(time.Second)
	info := <-infos
	require.Equal(t, []string{"git", "loki"}, info.Proxies)
	require.Equal(t, []string{"sync", "sync", "connect"}, events())
}
