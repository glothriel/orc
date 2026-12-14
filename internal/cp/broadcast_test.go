package cp_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"orc/internal/core"
	"orc/internal/core/mocks"
	"orc/internal/cp"
)

func TestHub(t *testing.T) {
	h := cp.NewHub()
	a, cancelA := h.Subscribe("t")
	b, cancelB := h.Subscribe("t")
	other, cancelOther := h.Subscribe("u")
	defer cancelOther()
	h.Publish("t", cp.Message{Event: "x"})
	require.Equal(t, "x", (<-a).Event)
	require.Equal(t, "x", (<-b).Event)
	require.Empty(t, other)

	cancelA()
	cancelA() // idempotent
	_, ok := <-a
	require.False(t, ok, "cancel closes the channel")
	h.Publish("nobody", cp.Message{})

	// a subscriber that falls behind is dropped
	for range 300 {
		h.Publish("t", cp.Message{Event: "y"})
	}
	n := 0
	for range b {
		n++
	}
	require.Equal(t, 256, n)
	cancelB() // after the drop: no-op
}

func TestPublishingErrors(t *testing.T) {
	ctx := context.Background()
	boom := errors.New("boom")
	ctrl := gomock.NewController(t)
	hub := cp.NewHub()
	ch, cancel := hub.Subscribe(cp.WorkflowRunTopic("i"))
	defer cancel()
	jobCh, cancelJob := hub.Subscribe(cp.JobEventsTopic("j"))
	defer cancelJob()
	pub := cp.NewPublishing(hub, nil)

	runs := mocks.NewMockNodeRunStore(ctrl)
	runs.EXPECT().Upsert(gomock.Any(), gomock.Any()).Return(boom)
	runs.EXPECT().List(gomock.Any(), "i").Return(nil, nil)
	maps := mocks.NewMockMapStore(ctrl)
	maps.EXPECT().Upsert(gomock.Any(), gomock.Any()).Return(boom)
	maps.EXPECT().Get(gomock.Any(), "i", "n").Return(core.MapExpansion{}, core.ErrNotFound)
	maps.EXPECT().List(gomock.Any(), "i").Return(nil, nil)
	evs := mocks.NewMockJobEventStore(ctrl)
	evs.EXPECT().Append(gomock.Any(), gomock.Any()).Return(boom)
	evs.EXPECT().After(gomock.Any(), "j", int64(0)).Return(nil, nil)
	w := mocks.NewMockWorkflowRunWriter(ctrl)
	r := mocks.NewMockWorkflowRunReader(ctrl)
	w.EXPECT().Create(gomock.Any(), gomock.Any()).Return(boom)
	w.EXPECT().SaveState(gomock.Any(), gomock.Any()).Return(boom)
	w.EXPECT().Finish(gomock.Any(), "i", gomock.Any()).Return(boom)
	w.EXPECT().Finish(gomock.Any(), "i", gomock.Any()).Return(nil)
	r.EXPECT().Get(gomock.Any(), "i").Return(core.WorkflowRun{}, boom)

	require.ErrorIs(t, pub.NodeRuns(runs).Upsert(ctx, core.NodeRun{WorkflowRunID: "i"}), boom)
	_, err := pub.NodeRuns(runs).List(ctx, "i")
	require.NoError(t, err)
	require.ErrorIs(t, pub.Maps(maps).Upsert(ctx, core.MapExpansion{WorkflowRunID: "i"}), boom)
	_, err = pub.Maps(maps).Get(ctx, "i", "n")
	require.ErrorIs(t, err, core.ErrNotFound)
	_, err = pub.Maps(maps).List(ctx, "i")
	require.NoError(t, err)
	require.ErrorIs(t, pub.JobEvents(evs).Append(ctx, core.JobEvent{JobID: "j"}), boom)
	_, err = pub.JobEvents(evs).After(ctx, "j", 0)
	require.NoError(t, err)
	iw := pub.WorkflowRuns(w, r)
	require.ErrorIs(t, iw.Create(ctx, core.WorkflowRun{ID: "i"}), boom)
	require.ErrorIs(t, iw.SaveState(ctx, core.WorkflowRunState{WorkflowRunID: "i"}), boom)
	require.ErrorIs(t, iw.Finish(ctx, "i", core.WorkflowRunEnd{}), boom)
	require.NoError(t, iw.Finish(ctx, "i", core.WorkflowRunEnd{}), "a failed re-read is logged, not returned")
	require.Empty(t, ch, "nothing is published for failed writes")
	require.Empty(t, jobCh)
}
