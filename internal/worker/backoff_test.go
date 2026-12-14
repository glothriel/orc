package worker

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestNextBackoff(t *testing.T) {
	tests := []struct {
		prev      time.Duration
		connected bool
		want      time.Duration
	}{
		{0, false, time.Second},
		{0, true, time.Second},
		{time.Second, false, 2 * time.Second},
		{8 * time.Second, false, 16 * time.Second},
		{16 * time.Second, false, 30 * time.Second},
		{30 * time.Second, false, 30 * time.Second},
		{30 * time.Second, true, time.Second},
	}
	for _, tt := range tests {
		require.Equal(t, tt.want, nextBackoff(tt.prev, tt.connected), "prev %s connected %v", tt.prev, tt.connected)
	}
}
