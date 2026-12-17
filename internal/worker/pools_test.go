package worker_test

import (
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/worker"
)

func TestPoolSizesDefaults(t *testing.T) {
	heavy := max(runtime.NumCPU()/2, 2)
	for name, in := range map[string]map[string]int{
		"nil":      nil,
		"only gpu": {"gpu": 3},
		"zero":     {"heavy": 0, "light": -1},
	} {
		t.Run(name, func(t *testing.T) {
			got := worker.PoolSizes(in)
			require.Equal(t, heavy, got["heavy"])
			require.Equal(t, 10, got["light"])
			if name == "only gpu" {
				require.Equal(t, 3, got["gpu"])
			} else {
				require.Len(t, got, 2)
			}
		})
	}
	require.Equal(t, 1, worker.PoolSizes(map[string]int{"heavy": 1})["heavy"])
}
