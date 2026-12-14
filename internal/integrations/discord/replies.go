package discord

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"orc/internal/core"
)

const (
	// MessageLimit is the length Discord allows for a message, in characters.
	MessageLimit = 2000
	// lookback is how many messages are searched for the marker.
	lookback = 100
	// attachmentName is the file a body over the limit is posted as.
	attachmentName = "body.md"
	// threadNameLimit is the length Discord allows for a thread name.
	threadNameLimit = 100
	// bannerPrefix starts the role banner of the nodes.
	bannerPrefix = "**orc** · "
)

func markerLine(marker string) string { return "-# orc:" + marker }

// partsReserve is the room a part keeps for the suffix " k/N" of its marker
// line.
const partsReserve = len(" 99/99")

// post posts body and the marker line into a channel or thread and returns
// the first message. The limit counts body and marker line: above it the
// text goes as a body.md attachment with a lead-in carrying the marker; when
// Discord refuses the file, it is split on line boundaries and every part
// carries the marker line with its number ("-# orc:<marker> k/N"), so a retry
// after a failure midway finds the group incomplete and posts it again.
func post(ctx context.Context, c *Client, channel, body, marker string) (Message, error) {
	line := markerLine(marker)
	text := body + "\n\n" + line
	if utf8.RuneCountInString(text) <= MessageLimit {
		return c.PostMessage(ctx, channel, text)
	}
	m, err := c.PostFile(ctx, channel, "The message is attached as "+attachmentName+".\n"+line, attachmentName, []byte(body))
	if err == nil {
		return m, nil
	}
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != http.StatusForbidden {
		return Message{}, err
	}
	parts := split(body, line)
	var first Message
	for i, p := range parts {
		m, err := c.PostMessage(ctx, channel, fmt.Sprintf("%s\n\n%s %d/%d", p, line, i+1, len(parts)))
		if err != nil {
			return Message{}, err
		}
		if i == 0 {
			first = m
		}
	}
	return first, nil
}

// split cuts body into parts that fit the limit with the marker line and its
// part suffix, on line boundaries (a longer line is cut anywhere).
func split(body, line string) []string {
	room := MessageLimit - utf8.RuneCountInString(line) - partsReserve - 2
	var parts []string
	var cur []rune
	flush := func() {
		parts = append(parts, strings.TrimRight(string(cur), "\n"))
		cur = cur[:0]
	}
	for _, l := range strings.SplitAfter(body, "\n") {
		rs := []rune(l)
		if len(cur)+len(rs) > room && len(cur) > 0 {
			flush()
		}
		for len(rs) > room {
			cur = append(cur, rs[:room]...)
			rs = rs[room:]
			flush()
		}
		cur = append(cur, rs...)
	}
	if len(cur) > 0 {
		flush()
	}
	return parts
}

// find returns the message of the channel carrying the marker line: a
// single message, or the first part of a split body whose parts all exist.
func find(ctx context.Context, c *Client, channel, marker string) (Message, bool, error) {
	msgs, err := c.Messages(ctx, channel, "", lookback)
	if err != nil {
		return Message{}, false, err
	}
	line := markerLine(marker)
	parts := map[int]Message{} // newest message of each part number
	total := 0
	for _, m := range msgs {
		for _, l := range strings.Split(m.Content, "\n") {
			l = strings.TrimSpace(l)
			if l == line {
				return m, true, nil
			}
			var k, n int
			if rest, ok := strings.CutPrefix(l, line+" "); ok {
				if _, err := fmt.Sscanf(rest, "%d/%d", &k, &n); err == nil && k >= 1 && k <= n {
					if _, seen := parts[k]; !seen {
						parts[k] = m
					}
					total = n
				}
			}
		}
	}
	if total == 0 || len(parts) != total {
		return Message{}, false, nil
	}
	return parts[1], true, nil
}

func messageURL(guild, channel, message string) string {
	return "https://discord.com/channels/" + guild + "/" + channel + "/" + message
}

// Replies posts idempotent thread replies: the marker is a line of the first
// message.
type Replies struct {
	c *Client
}

// NewReplies returns the comment boundary of threads.
func NewReplies(c *Client) *Replies { return &Replies{c: c} }

// Upsert returns the message of the thread carrying the marker, or posts the
// body into the thread with the marker line. Target is "<guild>:<thread>"
// (or the subject); an existing message is returned unchanged.
func (r *Replies) Upsert(ctx context.Context, spec core.CommentSpec) (core.Comment, error) {
	guild, thread, err := ParseThread(spec.Target)
	if err != nil {
		return core.Comment{}, err
	}
	m, ok, err := find(ctx, r.c, thread, spec.Marker)
	if err != nil {
		return core.Comment{}, err
	}
	if !ok {
		if m, err = post(ctx, r.c, thread, spec.Body, spec.Marker); err != nil {
			return core.Comment{}, err
		}
	}
	return core.Comment{ID: m.ID, URL: messageURL(guild, thread, m.ID)}, nil
}

// Threads starts idempotent threads: the marker is a line of the first
// message, in the channel.
type Threads struct {
	c *Client
}

// NewThreads returns the thread-starting boundary.
func NewThreads(c *Client) *Threads { return &Threads{c: c} }

// Upsert returns the thread of the channel message carrying the marker, or
// posts the body into the channel with the marker line and opens a thread on
// it. Target is the channel id; the result ID is "<guild>:<thread>", the
// guild read from the channel.
func (t *Threads) Upsert(ctx context.Context, spec core.CommentSpec) (core.Comment, error) {
	if spec.Target == "" {
		return core.Comment{}, fmt.Errorf("discord channel: empty")
	}
	ch, err := t.c.Channel(ctx, spec.Target)
	if err != nil {
		return core.Comment{}, err
	}
	if ch.GuildID == "" {
		return core.Comment{}, fmt.Errorf("discord channel %s: not in a guild", spec.Target)
	}
	m, ok, err := find(ctx, t.c, ch.ID, spec.Marker)
	if err != nil {
		return core.Comment{}, err
	}
	if !ok {
		if m, err = post(ctx, t.c, ch.ID, spec.Body, spec.Marker); err != nil {
			return core.Comment{}, err
		}
	}
	// A thread started from a message has the ID of the message; one that
	// exists already (a retry) is not an error.
	if _, err := t.c.StartThread(ctx, ch.ID, m.ID, threadName(spec.Body)); err != nil {
		var ae *APIError
		if !errors.As(err, &ae) || ae.Code != ErrCodeThreadExists {
			return core.Comment{}, err
		}
	}
	return core.Comment{ID: FormatNodeKey(ch.GuildID, m.ID), URL: messageURL(ch.GuildID, m.ID, m.ID)}, nil
}

// threadName is the first line of the body below the banner, cut to the
// length Discord allows.
func threadName(body string) string {
	for _, l := range strings.Split(body, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, bannerPrefix) {
			continue
		}
		if rs := []rune(l); len(rs) > threadNameLimit {
			l = string(rs[:threadNameLimit])
		}
		return l
	}
	return "thread"
}
