package fake

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func call(t *testing.T, d *Discord, method, path, token, body string) (int, map[string]any, []any) {
	t.Helper()
	req, err := http.NewRequest(method, d.URL()+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bot "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	var obj map[string]any
	var arr []any
	if json.Unmarshal(raw, &obj) != nil {
		_ = json.Unmarshal(raw, &arr)
	}
	return resp.StatusCode, obj, arr
}

func TestFakeServes(t *testing.T) {
	d := New("g1", "bot", "tok")
	defer d.Close()
	ch := d.AddChannel("general")
	m := d.Post(ch, "u1", "hi <@bot>", "bot")
	d.Post(ch, "bot", "second")

	if code, _, _ := call(t, d, "GET", "/users/@me", "bad", ""); code != 401 {
		t.Fatalf("want 401, got %d", code)
	}
	if code, o, _ := call(t, d, "GET", "/users/@me", "tok", ""); code != 200 || o["id"] != "bot" {
		t.Fatalf("bot user: %d %v", code, o)
	}
	if code, o, _ := call(t, d, "GET", "/channels/"+ch, "tok", ""); code != 200 || o["name"] != "general" {
		t.Fatalf("channel: %d %v", code, o)
	}
	if code, _, _ := call(t, d, "GET", "/channels/nope", "tok", ""); code != 404 {
		t.Fatalf("want 404, got %d", code)
	}
	if code, _, a := call(t, d, "GET", "/guilds/g1/channels", "tok", ""); code != 200 || len(a) != 1 {
		t.Fatalf("guild channels: %d %v", code, a)
	}
	if code, _, a := call(t, d, "GET", "/channels/"+ch+"/messages?limit=1", "tok", ""); code != 200 || len(a) != 1 {
		t.Fatalf("messages: %d %v", code, a)
	}
	if code, _, a := call(t, d, "GET", "/channels/"+ch+"/messages?before="+m.ID, "tok", ""); code != 200 || len(a) != 0 {
		t.Fatalf("before: %d %v", code, a)
	}
	if code, _, _ := call(t, d, "GET", "/channels/nope/messages", "tok", ""); code != 404 {
		t.Fatalf("want 404, got %d", code)
	}
	if code, o, _ := call(t, d, "GET", "/channels/"+ch+"/messages/"+m.ID, "tok", ""); code != 200 || o["content"] != "hi <@bot>" {
		t.Fatalf("message: %d %v", code, o)
	}
	if code, _, _ := call(t, d, "GET", "/channels/"+ch+"/messages/9", "tok", ""); code != 404 {
		t.Fatalf("want 404, got %d", code)
	}
	if code, _, _ := call(t, d, "POST", "/channels/nope/messages", "tok", `{"content":"x"}`); code != 404 {
		t.Fatalf("want 404, got %d", code)
	}
	if code, o, _ := call(t, d, "POST", "/channels/"+ch+"/messages", "tok", `{"content":"posted"}`); code != 200 || o["content"] != "posted" {
		t.Fatalf("post: %d %v", code, o)
	}
	if n := len(d.Messages(ch)); n != 3 {
		t.Fatalf("want 3 messages, got %d", n)
	}
	if d.Messages("nope") != nil {
		t.Fatal("want nil for unknown channel")
	}

	tp := "/channels/" + ch + "/messages/" + m.ID + "/threads"
	if code, o, _ := call(t, d, "POST", tp, "tok", `{"name":"t"}`); code != 200 || o["parent_id"] != ch {
		t.Fatalf("thread: %d %v", code, o)
	}
	if code, o, _ := call(t, d, "POST", tp, "tok", `{"name":"t"}`); code != 400 || o["code"] != float64(160004) {
		t.Fatalf("thread exists: %d %v", code, o)
	}
	d.Thread(ch, "777", "other")
	if code, _, a := call(t, d, "GET", "/guilds/g1/threads/active", "tok", ""); code != 200 {
		t.Fatalf("threads: %d %v", code, a)
	}
	if code, _, _ := call(t, d, "GET", "/unknown", "tok", ""); code != 404 {
		t.Fatalf("want 404, got %d", code)
	}
}
