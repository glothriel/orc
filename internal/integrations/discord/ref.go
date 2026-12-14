// Package discord is the Discord integration: a REST client and the
// references of Discord threads.
package discord

import (
	"errors"
	"fmt"
	"strings"
)

// SourceName is the name of the source and EntityRef.Source.
const SourceName = "discord"

// DefaultAPIURL is the Discord REST API.
const DefaultAPIURL = "https://discord.com/api/v10"

// errBadThread is returned for a malformed thread reference.
var errBadThread = errors.New("malformed discord thread reference")

// FormatThread returns the subject of a thread: discord:<guild>:<thread>.
func FormatThread(guild, thread string) string {
	return SourceName + ":" + FormatNodeKey(guild, thread)
}

// FormatNodeKey returns the node key of a thread: <guild>:<thread>.
func FormatNodeKey(guild, thread string) string {
	return guild + ":" + thread
}

// ParseThread parses a subject (discord:<guild>:<thread>) or a node key
// (<guild>:<thread>) into guild and thread IDs, which are decimal snowflakes.
func ParseThread(s string) (guild, thread string, err error) {
	rest := strings.TrimPrefix(s, SourceName+":")
	guild, thread, ok := strings.Cut(rest, ":")
	if !ok || !snowflake(guild) || !snowflake(thread) {
		return "", "", fmt.Errorf("%w: %q", errBadThread, s)
	}
	return guild, thread, nil
}

func snowflake(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
