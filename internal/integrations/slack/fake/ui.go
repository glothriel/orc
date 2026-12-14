package fake

import (
	"html/template"
	"net/http"
	"strings"
)

type uiMessage struct {
	TS, User, Text string
	Reply          bool
}

type uiThread struct {
	TS       string
	Messages []uiMessage
}

type uiChannel struct {
	ID, Name string
	Threads  []uiThread
}

type uiPage struct {
	Users    []User
	Channels []uiChannel
	Error    string
}

const pageHTML = `<!doctype html>
<html><head><meta charset="utf-8"><title>Fake Slack</title>
<style>
body{font-family:sans-serif;margin:1.5em;max-width:60em}
.thread{border-left:3px solid #ccc;margin:.5em 0;padding-left:.8em}
.msg{margin:.2em 0}.ts{color:#888;font-size:.8em}.reply{font-size:.8em;margin-left:.5em}
.err{color:#b00}
</style></head><body>
<h1>Fake Slack</h1>
{{if .Error}}<p class="err">{{.Error}}</p>{{end}}
<form id="post" method="post" action="/ui/post">
<select name="user">{{range .Users}}<option value="{{.ID}}">{{.Name}} ({{.ID}})</option>{{end}}</select>
<select name="channel">{{range .Channels}}<option value="{{.ID}}">#{{.Name}}</option>{{end}}</select>
<input name="text" size="50" placeholder="message, e.g. mention the bot" required>
<input name="thread_ts" size="16" placeholder="thread ts (optional)">
<button type="submit">Post</button>
</form>
{{range .Channels}}<h2>#{{.Name}} <small>{{.ID}}</small></h2>
{{range .Threads}}<div class="thread">
{{range .Messages}}<div class="msg"><b>{{.User}}</b> <span class="ts">{{.TS}}</span>: {{.Text}}
{{if not .Reply}}<a class="reply" href="#post" onclick="document.querySelector('[name=thread_ts]').value='{{.TS}}'">reply</a>{{end}}</div>
{{end}}</div>{{end}}{{end}}
</body></html>`

func (s *Slack) page(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	p := uiPage{Error: r.URL.Query().Get("error")}
	for _, u := range s.users {
		p.Users = append(p.Users, u)
	}
	sortUsers(p.Users)
	for _, ch := range s.channelsLocked() {
		c := uiChannel{ID: ch.ID, Name: ch.Name}
		idx := map[string]int{}
		for _, m := range ch.Messages {
			i, ok := idx[m.ThreadTS]
			if !ok {
				i = len(c.Threads)
				idx[m.ThreadTS] = i
				c.Threads = append(c.Threads, uiThread{TS: m.ThreadTS})
			}
			c.Threads[i].Messages = append(c.Threads[i].Messages, uiMessage{TS: m.TS, User: m.User, Text: m.Text, Reply: m.TS != m.ThreadTS})
		}
		p.Channels = append(p.Channels, c)
	}
	s.mu.Unlock()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = template.Must(template.New("page").Parse(pageHTML)).Execute(w, p)
}

// uiPost handles the form of the page and redirects back to it.
func (s *Slack) uiPost(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	_, code := s.post(r.PostFormValue("channel"), r.PostFormValue("user"),
		strings.TrimSpace(r.PostFormValue("text")), strings.TrimSpace(r.PostFormValue("thread_ts")), nil)
	target := "/"
	if code != "" {
		target = "/?error=" + code
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}
