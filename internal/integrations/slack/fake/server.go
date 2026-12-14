package fake

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
)

func (s *Slack) handler() http.Handler {
	mux := http.NewServeMux()
	api := map[string]http.HandlerFunc{
		"auth.test":             s.authTest,
		"users.info":            s.usersInfo,
		"conversations.replies": s.replies,
		"conversations.history": s.history,
		"chat.postMessage":      s.postMessage,
		"reactions.add":         s.reactionsAdd,
		"reactions.remove":      s.reactionsRemove,
	}
	for name, h := range api {
		wrapped := s.guard(h)
		mux.HandleFunc("/api/"+name, wrapped)
		mux.HandleFunc("/"+name, wrapped)
	}
	mux.HandleFunc("GET /{$}", s.page)
	mux.HandleFunc("POST /ui/post", s.uiPost)
	return mux
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code string) {
	writeJSON(w, map[string]any{"ok": false, "error": code})
}

// guard checks the bearer token and parses the arguments (JSON or form).
func (s *Slack) guard(next func(http.ResponseWriter, *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.token != "" && r.Header.Get("Authorization") != "Bearer "+s.token {
			writeErr(w, "invalid_auth")
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		next(w, r)
	}
}

// args reads the arguments of a call: the query, a form or a JSON body.
func args(r *http.Request) map[string]any {
	out := map[string]any{}
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &out)
	}
	_ = r.ParseForm()
	for k, v := range r.Form {
		if _, ok := out[k]; !ok && len(v) > 0 {
			out[k] = v[0]
		}
	}
	return out
}

func str(a map[string]any, k string) string {
	switch v := a[k].(type) {
	case string:
		return v
	case bool:
		return strconv.FormatBool(v)
	case float64:
		return strconv.Itoa(int(v))
	}
	return ""
}

func (s *Slack) authTest(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, map[string]any{"ok": true, "user_id": s.botID, "team_id": "T1", "bot_id": "B" + s.botID})
}

func (s *Slack) usersInfo(w http.ResponseWriter, r *http.Request) {
	u, ok := s.users[str(args(r), "user")]
	if !ok {
		writeErr(w, "user_not_found")
		return
	}
	profile := map[string]any{"display_name": u.Name}
	if u.Email != "" {
		profile["email"] = u.Email
	}
	writeJSON(w, map[string]any{"ok": true, "user": map[string]any{"id": u.ID, "name": u.Name, "real_name": u.Name, "profile": profile}})
}

func (s *Slack) replies(w http.ResponseWriter, r *http.Request) {
	a := args(r)
	if _, ok := s.channels[str(a, "channel")]; !ok {
		writeErr(w, "channel_not_found")
		return
	}
	msgs, ok := s.threadLocked(str(a, "channel"), str(a, "ts"))
	if !ok {
		writeErr(w, "thread_not_found")
		return
	}
	limit, _ := strconv.Atoi(str(a, "limit"))
	if limit <= 0 {
		limit = 100
	}
	start, _ := strconv.Atoi(str(a, "cursor"))
	start = max(0, min(start, len(msgs)))
	end := min(start+limit, len(msgs))
	withMeta := str(a, "include_all_metadata") == "true"
	out := []map[string]any{}
	for _, m := range msgs[start:end] {
		e := map[string]any{"type": "message", "user": m.User, "text": m.Text, "ts": m.TS, "thread_ts": m.ThreadTS}
		if m.Bot {
			e["bot_id"] = "B" + m.User
		}
		if withMeta && m.Metadata != nil {
			e["metadata"] = m.Metadata
		}
		out = append(out, e)
	}
	next := ""
	if end < len(msgs) {
		next = strconv.Itoa(end)
	}
	writeJSON(w, map[string]any{"ok": true, "messages": out, "has_more": end < len(msgs),
		"response_metadata": map[string]any{"next_cursor": next}})
}

func (s *Slack) postMessage(w http.ResponseWriter, r *http.Request) {
	a := args(r)
	var md *Metadata
	switch v := a["metadata"].(type) {
	case map[string]any:
		b, _ := json.Marshal(v)
		md = &Metadata{}
		_ = json.Unmarshal(b, md)
	case string:
		md = &Metadata{}
		if json.Unmarshal([]byte(v), md) != nil {
			md = nil
		}
	}
	channel := str(a, "channel")
	// postLocked: s.mu is held by guard
	ts, code := s.postHeld(channel, s.botID, str(a, "text"), str(a, "thread_ts"), md)
	if code != "" {
		writeErr(w, code)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "channel": channel, "ts": ts,
		"message": map[string]any{"type": "message", "user": s.botID, "text": str(a, "text"), "ts": ts}})
}

// history lists the top-level messages of a channel, newest first.
func (s *Slack) history(w http.ResponseWriter, r *http.Request) {
	a := args(r)
	ch, ok := s.channels[str(a, "channel")]
	if !ok {
		writeErr(w, "channel_not_found")
		return
	}
	withMeta := str(a, "include_all_metadata") == "true"
	out := []map[string]any{}
	for i := len(ch.Messages) - 1; i >= 0; i-- {
		m := ch.Messages[i]
		if m.ThreadTS != m.TS {
			continue
		}
		e := map[string]any{"type": "message", "user": m.User, "text": m.Text, "ts": m.TS}
		if m.Bot {
			e["bot_id"] = "B" + m.User
		}
		if withMeta && m.Metadata != nil {
			e["metadata"] = m.Metadata
		}
		out = append(out, e)
	}
	writeJSON(w, map[string]any{"ok": true, "messages": out, "has_more": false})
}

// reactionsAdd and reactionsRemove keep the emoji of the bot per message.
func (s *Slack) reactionsAdd(w http.ResponseWriter, r *http.Request) {
	s.react(w, r, "reactions.add", true)
}

func (s *Slack) reactionsRemove(w http.ResponseWriter, r *http.Request) {
	s.react(w, r, "reactions.remove", false)
}

func (s *Slack) react(w http.ResponseWriter, r *http.Request, method string, add bool) {
	a := args(r)
	if s.denied[method] {
		writeErr(w, "missing_scope")
		return
	}
	ch, ok := s.channels[str(a, "channel")]
	if !ok {
		writeErr(w, "channel_not_found")
		return
	}
	name := str(a, "name")
	if name == "" || strings.ContainsAny(name, " :") {
		writeErr(w, "invalid_name")
		return
	}
	for i := range ch.Messages {
		m := &ch.Messages[i]
		if m.TS != str(a, "timestamp") {
			continue
		}
		at := -1
		for j, e := range m.Reactions {
			if e == name {
				at = j
			}
		}
		switch {
		case add && at >= 0:
			writeErr(w, "already_reacted")
			return
		case add:
			m.Reactions = append(m.Reactions, name)
		case at < 0:
			writeErr(w, "no_reaction")
			return
		default:
			m.Reactions = append(m.Reactions[:at], m.Reactions[at+1:]...)
		}
		writeJSON(w, map[string]any{"ok": true})
		return
	}
	writeErr(w, "message_not_found")
}
