package fake

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

// SetWebhook makes the fake deliver a signed event_callback to url (the
// full /hooks/slack URL) for every posted message: a message event, plus an
// app_mention event when the text mentions the bot. An empty url turns
// delivery off. Deliveries run in the background; a failed one is lost, as
// with Slack.
func (s *Slack) SetWebhook(url string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hookURL = url
}

func (s *Slack) deliverLocked(channel string, m Message, reply bool) {
	if s.hookURL == "" {
		return
	}
	ev := map[string]any{"type": "message", "channel": channel, "user": m.User, "text": m.Text, "ts": m.TS, "channel_type": "channel"}
	if reply {
		ev["thread_ts"] = m.ThreadTS
	}
	if m.Bot {
		ev["bot_id"] = "B" + m.User
	}
	s.sendLocked(ev)
	if s.mentions(m.Text) {
		mention := map[string]any{}
		for k, v := range ev {
			mention[k] = v
		}
		mention["type"] = "app_mention"
		s.sendLocked(mention)
	}
}

func (s *Slack) sendLocked(event map[string]any) {
	s.seq++
	body, _ := json.Marshal(map[string]any{
		"type": "event_callback", "team_id": "T1", "event_id": fmt.Sprintf("Ev%06d", s.seq), "event": event,
	})
	ts := strconv.FormatInt(s.clock.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(s.secret))
	mac.Write([]byte("v0:" + ts + ":" + string(body)))
	sig := "v0=" + hex.EncodeToString(mac.Sum(nil))
	url := s.hookURL
	s.hooks.Add(1)
	go func() {
		defer s.hooks.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Slack-Signature", sig)
		req.Header.Set("X-Slack-Request-Timestamp", ts)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
}
