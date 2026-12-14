// Package fake is an in-memory Discord guild: it serves the REST API
// methods orc uses and offers a Go API for tests. It does not serve the
// Gateway and does not import the integration package.
package fake

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Message is a message of a channel or thread.
type Message struct {
	ID, Channel, Author, Content string
	Bot                          bool
	Mentions                     []string
	At                           time.Time
}

type channel struct {
	id, guild, parent, name string
	typ                     int
	msgs                    []Message
}

// Discord is the fake.
type Discord struct {
	mu       sync.Mutex
	botID    string
	token    string
	guild    string
	next     int
	channels map[string]*channel
	reacts   map[string]map[string]bool // channel/message -> emoji of the bot
	denied   bool
	srv      *httptest.Server
}

// New starts a fake of one guild, for the bot botID with the token. Close it
// with Close.
func New(guild, botID, token string) *Discord {
	d := &Discord{guild: guild, botID: botID, token: token, next: 1000, channels: map[string]*channel{}, reacts: map[string]map[string]bool{}}
	d.srv = httptest.NewServer(http.HandlerFunc(d.serve))
	return d
}

// URL is the base URL of the API.
func (d *Discord) URL() string { return d.srv.URL }

// Close stops the server.
func (d *Discord) Close() { d.srv.Close() }

func (d *Discord) id() string {
	d.next++
	return strconv.Itoa(d.next)
}

// AddChannel adds a text channel and returns its id.
func (d *Discord) AddChannel(name string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	id := d.id()
	d.channels[id] = &channel{id: id, guild: d.guild, name: name}
	return id
}

// Post adds a message by author (the bot when author is the bot id) and
// returns it. Mentions are user ids.
func (d *Discord) Post(ch, author, content string, mentions ...string) Message {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.post(ch, author, content, mentions)
}

func (d *Discord) post(ch, author, content string, mentions []string) Message {
	c := d.channels[ch]
	m := Message{ID: d.id(), Channel: ch, Author: author, Content: content, Mentions: mentions,
		Bot: author == d.botID, At: time.Now().UTC()}
	c.msgs = append(c.msgs, m)
	return m
}

// Messages returns the messages of a channel or thread in posting order.
func (d *Discord) Messages(ch string) []Message {
	d.mu.Lock()
	defer d.mu.Unlock()
	if c := d.channels[ch]; c != nil {
		return append([]Message(nil), c.msgs...)
	}
	return nil
}

// Thread starts a thread on a message of a channel, with the id of the message.
func (d *Discord) Thread(ch, message, name string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.channels[message] = &channel{id: message, guild: d.guild, parent: ch, name: name, typ: 11}
}

// Reactions returns the emoji of the bot on a message, sorted.
func (d *Discord) Reactions(ch, message string) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := []string{}
	for e := range d.reacts[ch+"/"+message] {
		out = append(out, e)
	}
	sort.Strings(out)
	return out
}

// DenyReactions makes adding and removing reactions answer Missing
// Permissions.
func (d *Discord) DenyReactions() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.denied = true
}

// react serves PUT and DELETE of a reaction of the bot.
func (d *Discord) react(w http.ResponseWriter, r *http.Request, p []string) {
	if d.denied {
		reply(w, http.StatusForbidden, map[string]any{"message": "Missing Permissions", "code": 50013})
		return
	}
	c := d.channels[p[1]]
	if c == nil {
		reply(w, http.StatusNotFound, map[string]any{"message": "Unknown Channel", "code": 10003})
		return
	}
	found := false
	for _, m := range c.msgs {
		found = found || m.ID == p[3]
	}
	if !found {
		reply(w, http.StatusNotFound, map[string]any{"message": "Unknown Message", "code": 10008})
		return
	}
	key, emoji := p[1]+"/"+p[3], p[5]
	if r.Method == http.MethodPut {
		if d.reacts[key] == nil {
			d.reacts[key] = map[string]bool{}
		}
		d.reacts[key][emoji] = true
	} else {
		if !d.reacts[key][emoji] {
			reply(w, http.StatusNotFound, map[string]any{"message": "Unknown Emoji", "code": 10014})
			return
		}
		delete(d.reacts[key], emoji)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (d *Discord) user(id string) map[string]any {
	return map[string]any{"id": id, "username": "u" + id, "bot": id == d.botID}
}

func (d *Discord) msgJSON(m Message) map[string]any {
	mentions := []map[string]any{}
	for _, id := range m.Mentions {
		mentions = append(mentions, d.user(id))
	}
	return map[string]any{"id": m.ID, "channel_id": m.Channel, "author": d.user(m.Author), "content": m.Content,
		"timestamp": m.At.Format(time.RFC3339Nano), "mentions": mentions, "attachments": []any{}}
}

func (d *Discord) chJSON(c *channel) map[string]any {
	return map[string]any{"id": c.id, "type": c.typ, "guild_id": c.guild, "parent_id": c.parent, "name": c.name}
}

func reply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (d *Discord) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bot "+d.token {
		reply(w, http.StatusUnauthorized, map[string]any{"message": "401: Unauthorized", "code": 0})
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	p := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	notFound := func() { reply(w, http.StatusNotFound, map[string]any{"message": "Unknown", "code": 10003}) }
	switch {
	case r.Method == http.MethodGet && len(p) == 2 && p[0] == "users" && p[1] == "@me":
		reply(w, 200, d.user(d.botID))
	case r.Method == http.MethodGet && len(p) == 2 && p[0] == "channels":
		if c := d.channels[p[1]]; c != nil {
			reply(w, 200, d.chJSON(c))
			return
		}
		notFound()
	case r.Method == http.MethodGet && len(p) == 3 && p[0] == "guilds" && p[2] == "channels":
		out := []map[string]any{}
		for _, c := range d.channels {
			if c.parent == "" && c.guild == p[1] {
				out = append(out, d.chJSON(c))
			}
		}
		reply(w, 200, out)
	case r.Method == http.MethodGet && len(p) == 4 && p[0] == "guilds" && p[2] == "threads":
		out := []map[string]any{}
		for _, c := range d.channels {
			if c.parent != "" && c.guild == p[1] {
				out = append(out, d.chJSON(c))
			}
		}
		reply(w, 200, map[string]any{"threads": out})
	case r.Method == http.MethodGet && len(p) == 3 && p[0] == "channels" && p[2] == "messages":
		c := d.channels[p[1]]
		if c == nil {
			notFound()
			return
		}
		d.list(w, r, c)
	case r.Method == http.MethodGet && len(p) == 4 && p[0] == "channels" && p[2] == "messages":
		if c := d.channels[p[1]]; c != nil {
			for _, m := range c.msgs {
				if m.ID == p[3] {
					reply(w, 200, d.msgJSON(m))
					return
				}
			}
		}
		notFound()
	case r.Method == http.MethodPost && len(p) == 3 && p[0] == "channels" && p[2] == "messages":
		var in struct {
			Content string `json:"content"`
		}
		if d.channels[p[1]] == nil {
			notFound()
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		reply(w, 200, d.msgJSON(d.post(p[1], d.botID, in.Content, nil)))
	case r.Method == http.MethodPost && len(p) == 5 && p[0] == "channels" && p[2] == "messages" && p[4] == "threads":
		var in struct {
			Name string `json:"name"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if _, ok := d.channels[p[3]]; ok {
			reply(w, http.StatusBadRequest, map[string]any{"message": "thread exists", "code": 160004})
			return
		}
		c := &channel{id: p[3], guild: d.guild, parent: p[1], name: in.Name, typ: 11}
		d.channels[p[3]] = c
		reply(w, 200, d.chJSON(c))
	case (r.Method == http.MethodPut || r.Method == http.MethodDelete) && len(p) == 7 && p[0] == "channels" && p[2] == "messages" && p[4] == "reactions" && p[6] == "@me":
		d.react(w, r, p)
	default:
		notFound()
	}
}

// list answers messages newest first, older than ?before, up to ?limit.
func (d *Discord) list(w http.ResponseWriter, r *http.Request, c *channel) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	before, _ := strconv.Atoi(r.URL.Query().Get("before"))
	msgs := append([]Message(nil), c.msgs...)
	sort.Slice(msgs, func(i, j int) bool {
		a, _ := strconv.Atoi(msgs[i].ID)
		b, _ := strconv.Atoi(msgs[j].ID)
		return a > b
	})
	out := []map[string]any{}
	for _, m := range msgs {
		if id, _ := strconv.Atoi(m.ID); before > 0 && id >= before {
			continue
		}
		if len(out) < limit {
			out = append(out, d.msgJSON(m))
		}
	}
	reply(w, 200, out)
}
