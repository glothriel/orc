package core_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

func TestValidateCaches(t *testing.T) {
	nine := map[string]string{}
	for i := 0; i <= core.MaxCaches; i++ {
		nine[fmt.Sprintf("c%d", i)] = fmt.Sprintf("/p%d", i)
	}
	tests := []struct {
		name    string
		caches  map[string]string
		wantErr string
	}{
		{"none", nil, ""},
		{"all kinds", map[string]string{"cargo": "~/.cargo/registry", "docker": "/var/lib/docker", "target": "api/target"}, ""},
		{"home alone", map[string]string{"home": "~"}, ""},
		{"same names in other kinds do not overlap", map[string]string{"a": "/x", "b": "x", "c": "~/x"}, ""},
		{"siblings", map[string]string{"a": "/x/a", "b": "/x/ab"}, ""},
		{"bad name", map[string]string{"Bad": "/x"}, `cache "Bad" is not a cache name`},
		{"long name", map[string]string{"a23456789012345678901234567890123": "/x"}, "is not a cache name"},
		{"empty name", map[string]string{"": "/x"}, "is not a cache name"},
		{"empty path", map[string]string{"a": ""}, `cache "a": path is empty`},
		{"git component", map[string]string{"a": "/x/.git/hooks"}, `cache "a": path "/x/.git/hooks" has a .git component`},
		{"git relative", map[string]string{"a": ".git"}, "has a .git component"},
		{"git suffix is fine", map[string]string{"a": "/x/.gitx"}, ""},
		{"other user home", map[string]string{"a": "~root/x"}, "only ~"},
		{"leaves the workdir", map[string]string{"a": "../x"}, "leaves the working directory"},
		{"escapes after clean", map[string]string{"a": "a/../../x"}, "leaves the working directory"},
		{"workdir itself", map[string]string{"a": "./"}, "working directory itself"},
		{"duplicate", map[string]string{"a": "/x", "b": "/x/"}, `caches "a" and "b" have the same path`},
		{"duplicate after clean", map[string]string{"a": "t/x", "b": "./t//x"}, "same path"},
		{"overlap", map[string]string{"a": "/x", "b": "/x/y"}, `caches "a" and "b" overlap`},
		{"overlap home", map[string]string{"a": "~", "b": "~/.cargo"}, "overlap"},
		{"too many", nine, fmt.Sprintf("9 caches, the limit is %d", core.MaxCaches)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := core.ValidateCaches(tt.caches)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
	delete(nine, "c0")
	require.NoError(t, core.ValidateCaches(nine))
}
