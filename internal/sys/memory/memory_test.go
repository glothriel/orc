package memory_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/sys/memory"
)

func TestClock(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c := memory.NewClock(start)
	require.Equal(t, start, c.Now())

	immediate := c.After(0)
	require.Equal(t, start, <-immediate)

	a := c.After(time.Minute)
	b := c.After(time.Hour)
	c.BlockUntil(2)
	require.Equal(t, 2, c.Waiters())

	c.Advance(time.Minute)
	require.Equal(t, start.Add(time.Minute), <-a)
	require.Equal(t, 1, c.Waiters())
	select {
	case <-b:
		t.Fatal("b fired early")
	default:
	}
	done := make(chan struct{})
	go func() {
		c.BlockUntil(2)
		close(done)
	}()
	_ = c.After(time.Second)
	<-done
	c.Advance(time.Hour)
	require.Equal(t, start.Add(time.Minute+time.Hour), <-b)
}

func TestIDGen(t *testing.T) {
	g := memory.NewIDGen("id")
	require.Equal(t, "id-1", g.NewID())
	require.Equal(t, "id-2", g.NewID())
}
