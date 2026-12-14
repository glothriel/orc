//go:build integration

package worker_test

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"orc/internal/core"
	"orc/internal/sys"
	grpctransport "orc/internal/transport/grpc"
)

// grpcTransport runs the CP server on a fixed loopback address so it can
// be restarted on the same address.
func grpcTransport(t *testing.T) transport {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := lis.Addr().String()
	require.NoError(t, lis.Close())
	tokens := map[string]string{"e1": "secret"}
	return transport{
		name: "grpc",
		newServer: func(*testing.T) core.WorkerServer {
			return grpctransport.NewServer(addr, []string{"e1"}, func(context.Context, string) (string, error) { return tokens["e1"], nil }, sys.NewClock(), nil)
		},
		newClient: func() core.CPClient { return grpctransport.NewClient(addr, "secret") },
	}
}

// TestWorkerGRPC runs the worker scenarios on the gRPC transport.
func TestWorkerGRPC(t *testing.T) {
	for name, fn := range workerTests() {
		t.Run(name, func(t *testing.T) { fn(t, grpcTransport(t)) })
	}
}

// TestGRPCConnectionDropDuringJob: the connection drops while a job runs;
// the job finishes and its result reaches the CP after the reconnect.
func TestGRPCConnectionDropDuringJob(t *testing.T) {
	e := newEnv(t, grpcTransport(t))
	job := testJob()
	e.cp.pending = []core.Job{job}
	started, unblock := make(chan struct{}), make(chan struct{})
	e.handler.EXPECT().Handle(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(context.Context, core.Job, core.WorkspaceDir, core.ProgressSink) (core.JobResult, error) {
			close(started)
			<-unblock
			return core.JobResult{Status: core.JobOK, Port: "pass"}, nil
		}).Times(1)
	stop := e.start()
	defer stop()
	<-started
	e.clock.BlockUntil(1) // heartbeat
	e.stopHub()
	e.clock.BlockUntil(2) // reconnect backoff
	close(unblock)
	e.serve()
	e.clock.Advance(time.Second)
	require.Equal(t, "e1", <-e.cp.connected)
	require.Equal(t, core.JobOK, e.cp.result(t).Result.Status)
}
