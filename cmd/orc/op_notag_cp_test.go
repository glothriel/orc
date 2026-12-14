//go:build !op

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOpPluginNeedsBuildTag(t *testing.T) {
	path := filepath.Join(t.TempDir(), "orc.yaml")
	require.NoError(t, os.WriteFile(path, []byte("workflows_dir: d\nplugins: { op: {token: \"env:OPT\"} }\n"), 0o600))
	_, err := loadCPConfig(path)
	require.ErrorContains(t, err, "-tags op")
	require.NotContains(t, err.Error(), "unknown store")
}
