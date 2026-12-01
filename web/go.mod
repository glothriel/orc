// This module only keeps web/ (and node_modules) out of the orc module:
// some npm packages ship .go files that would break "go ... ./...".
module orc/web

go 1.26
