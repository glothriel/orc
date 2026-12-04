package manifests

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDir(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "org"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "org", "api.yaml"), []byte("base: main\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "org", "notes.txt"), nil, 0o600))
	d := NewDir(root)
	ctx := context.Background()

	src, found, err := d.Read(ctx, "org/api")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "base: main\n", string(src))

	_, found, err = d.Read(ctx, "org/web")
	require.NoError(t, err)
	require.False(t, found)
	_, found, err = d.Read(ctx, "other/api")
	require.NoError(t, err)
	require.False(t, found)
	_, found, err = NewDir(filepath.Join(root, "missing")).Read(ctx, "org/api")
	require.NoError(t, err)
	require.False(t, found)

	for _, bad := range []string{"", "api", "org/", "/api", "org/a/b", "../api", "org/..", "org/*", "*/api"} {
		_, _, err = d.Read(ctx, bad)
		require.Error(t, err, bad)
	}

	list, err := d.List()
	require.NoError(t, err)
	require.Equal(t, []string{"org/api"}, list)
	list, err = NewDir(filepath.Join(root, "missing")).List()
	require.NoError(t, err)
	require.Empty(t, list)
}
