package cp_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"orc/internal/core"
	"orc/internal/core/mocks"
	"orc/internal/cp"
	storemem "orc/internal/store/memory"
	sysmem "orc/internal/sys/memory"
)

func TestReleasingWorkflowRuns(t *testing.T) {
	ctx := context.Background()
	ctrl := gomock.NewController(t)
	inner := mocks.NewMockWorkflowRunWriter(ctrl)
	server := mocks.NewMockWorkerServer(ctrl)
	aff := storemem.NewAffinity()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	w := cp.NewReleasingWorkflowRuns(inner, cp.ReleaseDeps{Affinity: aff, Server: server, Clock: sysmem.NewClock(at)})
	require.NoError(t, aff.Put(ctx, "i", "org/api", "e1"))
	require.NoError(t, aff.Put(ctx, "i", "org/web", "e2"))
	require.NoError(t, aff.Put(ctx, "i", "org/api,org/web", "e1"))
	require.NoError(t, aff.Put(ctx, "other", "org/api", "e3"))

	inner.EXPECT().Create(ctx, core.WorkflowRun{ID: "i"}).Return(nil)
	require.NoError(t, w.Create(ctx, core.WorkflowRun{ID: "i"}))
	inner.EXPECT().SaveState(ctx, core.WorkflowRunState{WorkflowRunID: "i"}).Return(nil)
	require.NoError(t, w.SaveState(ctx, core.WorkflowRunState{WorkflowRunID: "i"}))

	end := core.WorkflowRunEnd{Status: core.WorkflowRunSuccess}
	inner.EXPECT().Finish(ctx, "i", end).Return(nil)
	for _, worker := range []string{"e1", "e2"} {
		want := core.Job{ID: "i/workspace.release", WorkflowRunID: "i", Kind: "workspace.release", Outcome: core.WorkflowRunSuccess, Worker: worker, ConcurrencyPool: core.PoolLight, CreatedAt: at}
		server.EXPECT().SendTo(ctx, worker, core.CPMessage{Job: &want}).Return(nil)
	}
	require.NoError(t, w.Finish(ctx, "i", end))

	// a disconnected worker or a send error does not fail Finish
	failed := core.WorkflowRunEnd{Status: core.WorkflowRunFailed}
	inner.EXPECT().Finish(ctx, "i", failed).Return(nil)
	server.EXPECT().SendTo(ctx, "e1", gomock.Any()).DoAndReturn(func(_ context.Context, _ string, m core.CPMessage) error {
		require.Equal(t, core.WorkflowRunFailed, m.Job.Outcome, "the release job carries the final status")
		return core.ErrNotConnected
	})
	server.EXPECT().SendTo(ctx, "e2", gomock.Any()).Return(errors.New("boom"))
	require.NoError(t, w.Finish(ctx, "i", failed))

	// no affinity: nothing to release
	inner.EXPECT().Finish(ctx, "none", end).Return(nil)
	require.NoError(t, w.Finish(ctx, "none", end))
	// not a terminal status: nothing to release
	inner.EXPECT().Finish(ctx, "i", core.WorkflowRunEnd{Status: core.WorkflowRunRunning}).Return(nil)
	require.NoError(t, w.Finish(ctx, "i", core.WorkflowRunEnd{Status: core.WorkflowRunRunning}))

	boom := errors.New("boom")
	inner.EXPECT().Finish(ctx, "i", end).Return(boom)
	require.ErrorIs(t, w.Finish(ctx, "i", end), boom)

	// a child that shares its parent's sandbox: the release job names the owner
	reader := mocks.NewMockWorkflowRunReader(ctrl)
	w = cp.NewReleasingWorkflowRuns(inner, cp.ReleaseDeps{Affinity: aff, Reader: reader, Server: server, Clock: sysmem.NewClock(at)})
	inner.EXPECT().Finish(ctx, "i", end).Return(nil)
	reader.EXPECT().Get(ctx, "i").Return(core.WorkflowRun{ID: "i", SandboxRunID: "root"}, nil)
	for _, worker := range []string{"e1", "e2"} {
		want := core.Job{ID: "i/workspace.release", WorkflowRunID: "i", SandboxRunID: "root", Kind: "workspace.release", Outcome: core.WorkflowRunSuccess, Worker: worker, ConcurrencyPool: core.PoolLight, CreatedAt: at}
		server.EXPECT().SendTo(ctx, worker, core.CPMessage{Job: &want}).Return(nil)
	}
	require.NoError(t, w.Finish(ctx, "i", end))

	affMock := mocks.NewMockAffinityStore(ctrl)
	w = cp.NewReleasingWorkflowRuns(inner, cp.ReleaseDeps{Affinity: affMock, Server: server, Clock: sysmem.NewClock(at)})
	inner.EXPECT().Finish(ctx, "i", end).Return(nil)
	affMock.EXPECT().Workers(ctx, "i").Return(nil, boom)
	require.NoError(t, w.Finish(ctx, "i", end))
}
