package main

import (
	"bytes"
	"io"
	"log/slog"
	"os"
	"strings"
	"unicode/utf8"

	"orc/internal/cp"
)

const (
	uiTitleMax     = 64
	uiIconMax      = 256 * 1024
	uiDefaultTitle = "orc"
)

// loadUIConfig reads ui.title and ui.icon once. Problems are warnings: the
// UI falls back to its defaults.
func loadUIConfig(cfg cpConfig, logger *slog.Logger) cp.UIConfig {
	var out cp.UIConfig
	title := strings.TrimSpace(cfg.UI.Title)
	if utf8.RuneCountInString(title) > uiTitleMax {
		logger.Warn("ui.title is too long, cut", "max", uiTitleMax)
		title = strings.TrimSpace(string([]rune(title)[:uiTitleMax]))
	}
	if title != uiDefaultTitle {
		out.Title = title
	}
	if cfg.UI.Icon == "" {
		return out
	}
	f, err := os.Open(cfg.UI.Icon)
	if err != nil {
		logger.Warn("ui.icon is not readable, using the default icon", "path", cfg.UI.Icon, "err", err)
		return out
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, uiIconMax+1))
	if err != nil {
		logger.Warn("ui.icon is not readable, using the default icon", "path", cfg.UI.Icon, "err", err)
		return out
	}
	if len(b) > uiIconMax {
		logger.Warn("ui.icon is over 256 KB, using the default icon", "path", cfg.UI.Icon)
		return out
	}
	typ := iconType(b)
	if typ == "" {
		logger.Warn("ui.icon is neither SVG nor PNG, using the default icon", "path", cfg.UI.Icon)
		return out
	}
	out.Icon, out.IconType = b, typ
	return out
}

// iconType detects the content type by content: PNG signature, or an
// <svg tag within the first bytes.
func iconType(b []byte) string {
	if bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")) {
		return "image/png"
	}
	head := b[:min(len(b), 1024)]
	if bytes.Contains(bytes.ToLower(head), []byte("<svg")) {
		return "image/svg+xml"
	}
	return ""
}
