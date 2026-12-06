package fake_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"orc/internal/integrations/slack/fake"
	sysmem "orc/internal/sys/memory"
)

const (
	bot    = "UBOT"
	token  = "xoxb-test"
	secret = "s3cret"
)

func newFake(t *testing.T) *fake.Slack {
	t.Helper()
	f := fake.New(sysmem.NewClock(time.Unix(1_800_000_000, 0)), bot, token, secret)
	f.AddUser("U1", "ann", "ann@x.test")
	f.AddUser("U2", "bob", "")
	f.AddChannel("C1", "general")
	t.Cleanup(f.Close)
	return f
}

func call(t *testing.T, f *fake.Slack, method, tok string, body map[string]any) map[string]any {
	t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, f.Server().URL+"/api/"+method, strings.NewReader(string(b)))
	req.Header.Set("Content-Type", "application/json")
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	var out map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))
	return out
}

func TestAuthAndUsers(t *testing.T) {
	f := newFake(t)
	require.Equal(t, "invalid_auth", call(t, f, "auth.test", "bad", nil)["error"])
	require.Equal(t, bot, call(t, f, "auth.test", token, nil)["user_id"])
	u := call(t, f, "users.info", token, map[string]any{"user": "U1"})["user"].(map[string]any)
	require.Equal(t, "ann@x.test", u["profile"].(map[string]any)["email"])
	u = call(t, f, "users.info", token, map[string]any{"user": "U2"})["user"].(map[string]any)
	require.NotContains(t, u["profile"], "email")
	require.Equal(t, "user_not_found", call(t, f, "users.info", token, map[string]any{"user": "UX"})["error"])
}

func TestPostThreadPagingMetadata(t *testing.T) {
	f := newFake(t)
	root := f.Post("C1", "U1", "hello", "")
	r1 := f.Post("C1", "U2", "one", root)
	r2 := f.Post("C1", "U1", "two", root)
	require.NotEmpty(t, root)
	require.NotEqual(t, r1, r2)
	require.Empty(t, f.Post("C1", "U1", "x", "999.1"))
	require.Empty(t, f.Post("CX", "U1", "x", ""))
	msgs, ok := f.Thread("C1", root)
	require.True(t, ok)
	require.Len(t, msgs, 3)

	page := call(t, f, "conversations.replies", token, map[string]any{"channel": "C1", "ts": root, "limit": 2})
	require.Len(t, page["messages"], 2)
	cursor := page["response_metadata"].(map[string]any)["next_cursor"].(string)
	require.NotEmpty(t, cursor)
	page = call(t, f, "conversations.replies", token, map[string]any{"channel": "C1", "ts": root, "limit": 2, "cursor": cursor})
	require.Len(t, page["messages"], 1)
	require.Empty(t, page["response_metadata"].(map[string]any)["next_cursor"])

	posted := call(t, f, "chat.postMessage", token, map[string]any{
		"channel": "C1", "thread_ts": root, "text": "bot says",
		"metadata": map[string]any{"event_type": "orc", "event_payload": map[string]any{"marker": "m1"}},
	})
	require.Equal(t, true, posted["ok"])
	all := call(t, f, "conversations.replies", token, map[string]any{"channel": "C1", "ts": root, "include_all_metadata": true})
	ms := all["messages"].([]any)
	last := ms[len(ms)-1].(map[string]any)
	require.Equal(t, "m1", last["metadata"].(map[string]any)["event_payload"].(map[string]any)["marker"])
	require.NotEmpty(t, last["bot_id"])
	plain := call(t, f, "conversations.replies", token, map[string]any{"channel": "C1", "ts": root})
	require.NotContains(t, plain["messages"].([]any)[3], "metadata")

	require.Equal(t, "thread_not_found", call(t, f, "conversations.replies", token, map[string]any{"channel": "C1", "ts": "1.1"})["error"])
	require.Equal(t, "channel_not_found", call(t, f, "conversations.replies", token, map[string]any{"channel": "CX", "ts": root})["error"])
	require.Equal(t, "channel_not_found", call(t, f, "chat.postMessage", token, map[string]any{"channel": "CX", "text": "x"})["error"])
	require.Equal(t, "thread_not_found", call(t, f, "chat.postMessage", token, map[string]any{"channel": "C1", "text": "x", "thread_ts": "1.1"})["error"])
}

type hook struct {
	sig, ts string
	body    []byte
}

func collect(t *testing.T, f *fake.Slack) (func() []hook, func()) {
	t.Helper()
	var mu sync.Mutex
	var got []hook
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, hook{r.Header.Get("X-Slack-Signature"), r.Header.Get("X-Slack-Request-Timestamp"), b})
		mu.Unlock()
	}))
	f.SetWebhook(srv.URL)
	return func() []hook {
		f.Close() // waits for deliveries
		mu.Lock()
		defer mu.Unlock()
		return append([]hook(nil), got...)
	}, srv.Close
}

func TestWebhookEvents(t *testing.T) {
	f := newFake(t)
	get, stop := collect(t, f)
	defer stop()
	root := f.Post("C1", "U1", "plain", "")
	f.Post("C1", "U1", "hey <@"+bot+">", root)
	hooks := get()
	require.Len(t, hooks, 3)
	var types []string
	for _, h := range hooks {
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte("v0:" + h.ts + ":" + string(h.body)))
		require.Equal(t, "v0="+hex.EncodeToString(mac.Sum(nil)), h.sig)
		var p struct {
			Type  string
			Event map[string]any
		}
		require.NoError(t, json.Unmarshal(h.body, &p))
		require.Equal(t, "event_callback", p.Type)
		require.Equal(t, "C1", p.Event["channel"])
		types = append(types, p.Event["type"].(string))
		if p.Event["text"] == "plain" {
			require.NotContains(t, p.Event, "thread_ts")
		}
	}
	require.ElementsMatch(t, []string{"message", "message", "app_mention"}, types)
}

func TestWebhookOnBotPost(t *testing.T) {
	f := newFake(t)
	get, stop := collect(t, f)
	defer stop()
	root := f.Post("C1", "U1", "q", "")
	_ = call(t, f, "chat.postMessage", token, map[string]any{"channel": "C1", "thread_ts": root, "text": "a"})
	require.Len(t, get(), 2)
}

func TestPageAndForm(t *testing.T) {
	f := newFake(t)
	root := f.Post("C1", "U1", "first <b>", "")
	f.Post("C1", "U2", "second", root)
	f.Post("C1", "U2", "another thread", "")

	resp, err := http.Get(f.Server().URL + "/")
	require.NoError(t, err)
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	page := string(b)
	require.Contains(t, page, "#general")
	require.Contains(t, page, "first &lt;b&gt;")
	require.Contains(t, page, `action="/ui/post"`)
	require.Contains(t, page, "reply")

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err = client.PostForm(f.Server().URL+"/ui/post", url.Values{"user": {"U1"}, "channel": {"C1"}, "text": {"via form"}, "thread_ts": {root}})
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusSeeOther, resp.StatusCode)
	msgs, _ := f.Thread("C1", root)
	require.Len(t, msgs, 3)
	require.Equal(t, "via form", msgs[2].Text)

	resp, err = client.PostForm(f.Server().URL+"/ui/post", url.Values{"user": {"U1"}, "channel": {"C1"}, "text": {"x"}, "thread_ts": {"9.9"}})
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Contains(t, resp.Header.Get("Location"), "thread_not_found")
}
