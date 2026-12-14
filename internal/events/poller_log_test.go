package events_test

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
	"orc/internal/events"
	storemem "orc/internal/store/memory"
	sysmem "orc/internal/sys/memory"
)

type logLine struct {
	level slog.Level
	msg   string
}

type captureHandler struct {
	mu    sync.Mutex
	lines []logLine
}

func (h *captureHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *captureHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lines = append(h.lines, logLine{r.Level, r.Message})
	return nil
}
func (h *captureHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *captureHandler) WithGroup(string) slog.Handler      { return h }
func (h *captureHandler) take() []logLine {
	h.mu.Lock()
	defer h.mu.Unlock()
	l := h.lines
	h.lines = nil
	return l
}

type switchSource struct {
	*fakeSource
	mu  sync.Mutex
	err error
}

func (s *switchSource) setErr(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err = err
}

func (s *switchSource) Changed(ctx context.Context, c core.PollCursor) ([]core.EntityRef, core.PollCursor, error) {
	s.mu.Lock()
	err := s.err
	s.mu.Unlock()
	if err != nil {
		return nil, core.PollCursor{}, err
	}
	return s.fakeSource.Changed(ctx, c)
}

func TestPollerLogsFailureOnChange(t *testing.T) {
	clock := sysmem.NewClock(t0)
	src := &switchSource{fakeSource: newFakeSource(clock), err: errors.New("e1")}
	h := &captureHandler{}
	p := events.NewPoller("test", time.Minute, events.PollerDeps{Source: src, Cursors: storemem.NewCursors(), Queue: &recordingQueue{}, Clock: clock, Logger: slog.New(h)})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = p.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	// pass returns the lines of the poll that has just ended; before moving
	// the clock it applies before, so the next poll sees the change.
	pass := func(advance time.Duration, before ...func()) []logLine {
		clock.BlockUntil(1)
		got := h.take()
		for _, f := range before {
			f()
		}
		clock.Advance(advance)
		return got
	}
	step := time.Minute

	require.Equal(t, []logLine{{slog.LevelError, "poll failed"}}, pass(step), "first failure")
	require.Empty(t, pass(step), "same error within 30 minutes")
	require.Empty(t, pass(29*time.Minute-2*step+step), "still within 30 minutes")
	require.Equal(t, []logLine{{slog.LevelError, "poll failed"}}, pass(step, func() { src.setErr(errors.New("e2")) }), "same error after 30 minutes")
	require.Equal(t, []logLine{{slog.LevelError, "poll failed"}}, pass(step, func() { src.setErr(nil) }), "a different error at once")
	require.Equal(t, []logLine{{slog.LevelInfo, "poll recovered"}}, pass(step), "recovery")
	require.Empty(t, pass(step), "no recovery line without a failure")
}
