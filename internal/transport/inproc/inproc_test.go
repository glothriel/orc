package inproc_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"orc/internal/core"
	"orc/internal/core/mocks"
	"orc/internal/transport/inproc"
)

func TestHubAndClient(t *testing.T) {
	ctx := context.Background()
	ctrl := gomock.NewController(t)
	h := mocks.NewMockWorkerHandler(ctrl)
	hub := inproc.NewHub()

	require.ErrorIs(t, hub.SendTo(ctx, "e1", core.CPMessage{Cancel: "x"}), core.ErrNotConnected)
	c := hub.Client()
	_, err := c.Recv(ctx)
	require.ErrorIs(t, err, core.ErrNotConnected)
	require.ErrorIs(t, c.Send(ctx, core.WorkerMessage{Accepted: "j"}), core.ErrNotConnected)

	// Connect waits until the hub serves.
	serveCtx, stopServe := context.WithCancel(ctx)
	served := make(chan struct{})
	connected := make(chan error, 1)
	h.EXPECT().Connected(gomock.Any(), core.WorkerInfo{ID: "e1", Connected: true}).
		DoAndReturn(func(ctx context.Context, _ core.WorkerInfo) error {
			// the handler may send right away
			return hub.SendTo(ctx, "e1", core.CPMessage{Cancel: "first"})
		})
	go func() { connected <- c.Connect(ctx, core.WorkerInfo{ID: "e1"}) }()
	go func() { _ = hub.Serve(serveCtx, h); close(served) }()
	require.NoError(t, <-connected)

	msg, err := c.Recv(ctx)
	require.NoError(t, err)
	require.Equal(t, "first", msg.Cancel)

	h.EXPECT().Message(gomock.Any(), "e1", core.WorkerMessage{Accepted: "j"}).Return(nil)
	require.NoError(t, c.Send(ctx, core.WorkerMessage{Accepted: "j"}))
	h.EXPECT().Message(gomock.Any(), "e1", gomock.Any()).Return(errors.New("bad"))
	require.Error(t, c.Send(ctx, core.WorkerMessage{Accepted: "k"}))

	// reconnect replaces the connection (Disconnected for the old one)
	h.EXPECT().Disconnected(gomock.Any(), "e1")
	h.EXPECT().Connected(gomock.Any(), gomock.Any()).Return(nil)
	require.NoError(t, c.Connect(ctx, core.WorkerInfo{ID: "e1"}))

	// a failing Connected handler leaves the client disconnected
	c2 := hub.Client()
	h.EXPECT().Connected(gomock.Any(), gomock.Any()).Return(errors.New("rejected"))
	h.EXPECT().Disconnected(gomock.Any(), "e2")
	require.Error(t, c2.Connect(ctx, core.WorkerInfo{ID: "e2"}))

	// stopping the hub disconnects clients
	stopServe()
	<-served
	_, err = c.Recv(ctx)
	require.ErrorIs(t, err, core.ErrNotConnected)
	require.NoError(t, c.Close())

	cctx, cancel := context.WithCancel(ctx)
	cancel()
	require.Error(t, c.Connect(cctx, core.WorkerInfo{ID: "e1"}), "not serving and cancelled")
}

func TestRecvCancelled(t *testing.T) {
	ctx := context.Background()
	ctrl := gomock.NewController(t)
	h := mocks.NewMockWorkerHandler(ctrl)
	h.EXPECT().Connected(gomock.Any(), gomock.Any()).Return(nil)
	h.EXPECT().Disconnected(gomock.Any(), "e1")
	hub := inproc.NewHub()
	serveCtx, stop := context.WithCancel(ctx)
	defer stop()
	go func() { _ = hub.Serve(serveCtx, h) }()
	c := hub.Client()
	require.NoError(t, c.Connect(ctx, core.WorkerInfo{ID: "e1"}))
	rctx, cancel := context.WithCancel(ctx)
	cancel()
	_, err := c.Recv(rctx)
	require.ErrorIs(t, err, context.Canceled)
	require.NoError(t, c.Close())
	require.NoError(t, c.Close())
}

type bundleFunc func(ctx context.Context, have map[string]string) ([]core.PluginBundle, error)

func (f bundleFunc) PluginBundles(ctx context.Context, have map[string]string) ([]core.PluginBundle, error) {
	return f(ctx, have)
}

func TestPluginBundles(t *testing.T) {
	ctx := context.Background()
	hub := inproc.NewHub()
	c := hub.Client()
	_, err := c.PluginBundles(ctx, nil)
	require.ErrorIs(t, err, core.ErrNotConnected, "the hub does not serve")

	hub.HandlePluginBundles(bundleFunc(func(_ context.Context, have map[string]string) ([]core.PluginBundle, error) {
		if have["bad"] != "" {
			return nil, errors.New("boom")
		}
		return []core.PluginBundle{{Name: "loki", Source: "src", SHA256: "h"}}, nil
	}))
	serveCtx, stop := context.WithCancel(ctx)
	served := make(chan struct{})
	go func() { _ = hub.Serve(serveCtx, mocks.NewMockWorkerHandler(gomock.NewController(t))); close(served) }()
	defer func() { stop(); <-served }()
	require.Eventually(t, func() bool { _, err := c.PluginBundles(ctx, nil); return err == nil }, time.Second, time.Millisecond)
	got, err := c.PluginBundles(ctx, map[string]string{"loki": ""})
	require.NoError(t, err)
	require.Equal(t, []core.PluginBundle{{Name: "loki", Source: "src", SHA256: "h"}}, got)
	_, err = c.PluginBundles(ctx, map[string]string{"bad": "x"})
	require.ErrorContains(t, err, "boom")
}
