//go:build embedfront

package main

import (
	"embed"
	"io/fs"
)

// dist is the front built by "make build" (web/ -> cmd/orc/dist).
//
//go:embed all:dist
var dist embed.FS

// frontFS returns the embedded front.
func frontFS() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		return nil
	}
	return sub
}
