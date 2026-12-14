// Package fake is an in-memory Slack workspace: it serves the Web API
// methods orc uses (auth.test, users.info, conversations.replies,
// chat.postMessage) and a small web page, delivers signed Events API
// webhooks, and offers a Go API for tests. It does not import the
// integration package: signature and wire shapes are written out again.
package fake

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"

	"orc/internal/core"
)

// Metadata is the metadata of a message, kept as posted.
type Metadata struct {
	EventType    string         `json:"event_type"`
	EventPayload map[string]any `json:"event_payload,omitempty"`
}

// Message is a message of a channel; ThreadTS is the ts of the root of its
// thread (its own ts for a top-level message).
type Message struct {
	TS       string
	ThreadTS string
	User     string
	Text     string
	Bot      bool
	Metadata *Metadata
	// Reactions are the emoji names the bot put on the message.
	Reactions []string
}

// User is a workspace member; Email may be empty.
type User struct {
	ID, Name, Email string
}

// Channel is a channel with its messages in posting order.
type Channel struct {
	ID, Name string
	Messages []Message
}

// Slack is the fake.
type Slack struct {
	mu       sync.Mutex
	clock    core.Clock
	botID    string
	token    string
	secret   string
	seq      int
	users    map[string]User
	channels map[string]*Channel
	srv      *httptest.Server
	hookURL  string
	hooks    sync.WaitGroup
	denied   map[string]bool
}

// New returns an empty workspace; botUserID is the bot's user id, botToken
// (when set) is required by the API, signingSecret signs the webhooks.
func New(clock core.Clock, botUserID, botToken, signingSecret string) *Slack {
	return &Slack{clock: clock, botID: botUserID, token: botToken, secret: signingSecret,
		users: map[string]User{}, channels: map[string]*Channel{}}
}

// AddUser adds a member; an empty email hides the e-mail from users.info.
func (s *Slack) AddUser(id, name, email string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.users[id] = User{ID: id, Name: name, Email: email}
}

// AddChannel adds a channel.
func (s *Slack) AddChannel(id, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.channels[id] = &Channel{ID: id, Name: name}
}

// Post posts a message by a user into a channel, as a reply when threadTS
// is set, and returns its ts. It returns "" when the channel or the thread
// does not exist. A signed webhook is delivered for it.
func (s *Slack) Post(channel, userID, text, threadTS string) string {
	ts, err := s.post(channel, userID, text, threadTS, nil)
	if err != "" {
		return ""
	}
	return ts
}

// post appends a message and queues its webhooks; err is a Slack error code.
func (s *Slack) post(channel, userID, text, threadTS string, md *Metadata) (string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.postHeld(channel, userID, text, threadTS, md)
}

// postHeld is post with s.mu held.
func (s *Slack) postHeld(channel, userID, text, threadTS string, md *Metadata) (string, string) {
	ch, ok := s.channels[channel]
	if !ok {
		return "", "channel_not_found"
	}
	if threadTS != "" && !hasRoot(ch, threadTS) {
		return "", "thread_not_found"
	}
	s.seq++
	ts := fmt.Sprintf("%d.%06d", s.clock.Now().Unix(), s.seq)
	root := threadTS
	if root == "" {
		root = ts
	}
	m := Message{TS: ts, ThreadTS: root, User: userID, Text: text, Bot: userID == s.botID, Metadata: md}
	ch.Messages = append(ch.Messages, m)
	s.deliverLocked(channel, m, threadTS != "")
	return ts, ""
}

func hasRoot(ch *Channel, ts string) bool {
	for _, m := range ch.Messages {
		if m.TS == ts && m.ThreadTS == m.TS {
			return true
		}
	}
	return false
}

// Thread returns the messages of a thread, the root first; false when the
// channel or the thread does not exist.
func (s *Slack) Thread(channel, threadTS string) ([]Message, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.threadLocked(channel, threadTS)
}

func (s *Slack) threadLocked(channel, threadTS string) ([]Message, bool) {
	ch, ok := s.channels[channel]
	if !ok || !hasRoot(ch, threadTS) {
		return nil, false
	}
	var out []Message
	for _, m := range ch.Messages {
		if m.ThreadTS == threadTS {
			out = append(out, m)
		}
	}
	return out, true
}

func (s *Slack) channelsLocked() []*Channel {
	out := make([]*Channel, 0, len(s.channels))
	for _, c := range s.channels {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (s *Slack) mention() string { return "<@" + s.botID + ">" }

func (s *Slack) mentions(text string) bool { return strings.Contains(text, s.mention()) }

// Server returns the HTTP server of the fake (started on first use).
func (s *Slack) Server() *httptest.Server {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.srv == nil {
		s.srv = httptest.NewServer(s.handler())
	}
	return s.srv
}

// Close stops the server and waits for webhook deliveries.
func (s *Slack) Close() {
	s.mu.Lock()
	srv := s.srv
	s.srv = nil
	s.mu.Unlock()
	if srv != nil {
		srv.Close()
	}
	s.hooks.Wait()
}

// Handler returns the HTTP handler of the fake (for a server on a fixed
// address; Server starts one on a random port). baseURL is the address the
// server is reachable at; the Web API is served under /api and, as a
// convenience, at the root.
func (s *Slack) Handler(_ string) http.Handler { return s.handler() }

func sortUsers(us []User) {
	sort.Slice(us, func(i, j int) bool { return us[i].ID < us[j].ID })
}

// Reactions returns the emoji of the bot on a message, in the order added.
func (s *Slack) Reactions(channel, ts string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ch, ok := s.channels[channel]; ok {
		for _, m := range ch.Messages {
			if m.TS == ts {
				return append([]string(nil), m.Reactions...)
			}
		}
	}
	return nil
}

// DenyScope makes an API method (for example "reactions.add") answer
// missing_scope.
func (s *Slack) DenyScope(method string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.denied == nil {
		s.denied = map[string]bool{}
	}
	s.denied[method] = true
}
