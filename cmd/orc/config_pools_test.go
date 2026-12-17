package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func writePoolsYAML(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "worker.yaml")
	require.NoError(t, os.WriteFile(p, []byte("id: w\n"+body), 0o600))
	return p
}

func TestWorkerConfigConcurrencyPools(t *testing.T) {
	c, err := loadWorkerConfig(writePoolsYAML(t, "concurrency_pools: {heavy: 3, gpu_1: 1}\n"))
	require.NoError(t, err)
	require.Equal(t, map[string]int{"heavy": 3, "gpu_1": 1}, c.ConcurrencyPools)

	_, err = loadWorkerConfig(writePoolsYAML(t, "concurrency_pools: {Bad-Name: 1}\n"))
	require.ErrorContains(t, err, `invalid pool name "Bad-Name"`)
}

func TestWorkerConfigMaxJobsStillLoads(t *testing.T) {
	c, err := loadWorkerConfig(writePoolsYAML(t, "max_jobs: 2\n"))
	require.NoError(t, err)
	require.Equal(t, 2, c.MaxJobs)
	require.Nil(t, c.ConcurrencyPools)
}
