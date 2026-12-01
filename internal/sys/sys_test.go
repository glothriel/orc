package sys_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/sys"
)

func TestClock(t *testing.T) {
	c := sys.NewClock()
	require.WithinDuration(t, time.Now(), c.Now(), time.Second)
	<-c.After(time.Nanosecond)
}

func TestIDGen(t *testing.T) {
	g := sys.NewIDGen()
	a, b := g.NewID(), g.NewID()
	require.Len(t, a, 32)
	require.NotEqual(t, a, b)
}
