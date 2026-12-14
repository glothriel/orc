package main

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func uiCfg(title, icon string) cpConfig {
	var c cpConfig
	c.UI.Title, c.UI.Icon = title, icon
	return c
}

func TestLoadUIConfig(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, b []byte) string {
		p := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(p, b, 0o600))
		return p
	}
	svg := write("a.svg", []byte(`<?xml version="1.0"?><svg xmlns="x"/>`))
	png := write("a.png", append([]byte("\x89PNG\r\n\x1a\n"), 1, 2))
	txt := write("a.txt", []byte("hello"))
	big := write("big.svg", append([]byte("<svg>"), make([]byte, uiIconMax)...))

	tests := []struct {
		name, title, icon string
		wantTitle, wantTy string
		warn              bool
	}{
		{"none", "", "", "", "", false},
		{"trimmed", "  Acme ", "", "Acme", "", false},
		{"long", strings.Repeat("a", 70), "", strings.Repeat("a", 64), "", true},
		{"svg", "", svg, "", "image/svg+xml", false},
		{"png", "", png, "", "image/png", false},
		{"missing", "", filepath.Join(dir, "none.png"), "", "", true},
		{"not an image", "", txt, "", "", true},
		{"too big", "", big, "", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			got := loadUIConfig(uiCfg(tt.title, tt.icon), slog.New(slog.NewTextHandler(&buf, nil)))
			require.Equal(t, tt.wantTitle, got.Title)
			require.Equal(t, tt.wantTy, got.IconType)
			require.Equal(t, tt.wantTy != "", len(got.Icon) > 0)
			require.Equal(t, tt.warn, buf.Len() > 0, buf.String())
		})
	}
}

func TestCPConfigUI(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "orc.yaml")
	require.NoError(t, os.WriteFile(p, []byte("workflows_dir: w\nui: {title: T, icon: i.svg}\n"), 0o600))
	c, err := loadCPConfig(p)
	require.NoError(t, err)
	require.Equal(t, "T", c.UI.Title)
	require.Equal(t, filepath.Join(dir, "i.svg"), c.UI.Icon)

	require.NoError(t, os.WriteFile(p, []byte("workflows_dir: w\nui: {color: red}\n"), 0o600))
	_, err = loadCPConfig(p)
	require.Error(t, err)
}
