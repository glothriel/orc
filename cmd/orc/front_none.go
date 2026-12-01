//go:build !embedfront

package main

import "io/fs"

// frontFS returns nil without the embedfront build tag (tests, go build
// without "make build"): the HTTP server then answers front paths with a
// hint to run make build.
func frontFS() fs.FS { return nil }
