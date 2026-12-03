// Package notify sends messages to Telegram: signals, exits and reports to
// the channel; halts and errors to the ops chat.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"time"
)

type Telegram struct {
	token   string
	channel string
	ops     string
	hc      *http.Client
	log     *slog.Logger
}

func NewTelegram(token, channel, ops string, log *slog.Logger) *Telegram {
	return &Telegram{token: token, channel: channel, ops: ops, hc: &http.Client{Timeout: 15 * time.Second}, log: log}
}

func (t *Telegram) Enabled() bool { return t.token != "" && (t.channel != "" || t.ops != "") }

// Channel posts to the signals channel (falls back to the ops chat if no channel is set).
func (t *Telegram) Channel(ctx context.Context, msg string) {
	to := t.channel
	if to == "" {
		to = t.ops
		msg = "<i>[TELEGRAM_CHANNEL_ID not set — sent to ops chat]</i>\n" + msg
	}
	t.send(ctx, to, msg)
}

// Ops posts operational alerts to the private chat.
func (t *Telegram) Ops(ctx context.Context, msg string) {
	to := t.ops
	if to == "" {
		to = t.channel
	}
	t.send(ctx, to, msg)
}

func (t *Telegram) send(ctx context.Context, chat, msg string) {
	if t.token == "" || chat == "" {
		t.log.Warn("telegram not configured; message dropped")
		return
	}
	for attempt := 0; attempt < 4; attempt++ {
		retry, err := t.post(ctx, chat, msg)
		if err == nil {
			return
		}
		t.log.Warn("telegram send failed", "err", err, "attempt", attempt)
		if retry <= 0 {
			retry = time.Duration(attempt+1) * 2 * time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(retry):
		}
	}
}

func (t *Telegram) post(ctx context.Context, chat, msg string) (time.Duration, error) {
	body, _ := json.Marshal(map[string]any{
		"chat_id": chat, "text": msg, "parse_mode": "HTML", "disable_web_page_preview": true,
	})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.telegram.org/bot"+t.token+"/sendMessage", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := t.hc.Do(req)
	if err != nil {
		return 0, fmt.Errorf("request failed") // don't log the URL: it contains the bot token
	}
	defer resp.Body.Close()
	var r struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
		Parameters  struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	_ = json.Unmarshal(raw, &r)
	if r.OK {
		return 0, nil
	}
	return time.Duration(r.Parameters.RetryAfter) * time.Second, fmt.Errorf("telegram: HTTP %d %s", resp.StatusCode, r.Description)
}

type ChatInfo struct {
	ID    int64
	Title string
	Type  string
}

// DiscoverChats lists chats the bot has seen recently (channel posts, messages).
func DiscoverChats(ctx context.Context, token string) ([]ChatInfo, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.telegram.org/bot"+token+"/getUpdates?allowed_updates=%5B%22channel_post%22%2C%22message%22%2C%22my_chat_member%22%5D", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("getUpdates request failed")
	}
	defer resp.Body.Close()
	type chat struct {
		ID    int64  `json:"id"`
		Title string `json:"title"`
		Type  string `json:"type"`
		First string `json:"first_name"`
	}
	var r struct {
		OK     bool `json:"ok"`
		Result []struct {
			ChannelPost  *struct{ Chat chat } `json:"channel_post"`
			Message      *struct{ Chat chat } `json:"message"`
			MyChatMember *struct{ Chat chat } `json:"my_chat_member"`
		} `json:"result"`
		Description string `json:"description"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return nil, err
	}
	if !r.OK {
		return nil, fmt.Errorf("telegram: %s", r.Description)
	}
	seen := map[int64]bool{}
	var out []ChatInfo
	for _, u := range r.Result {
		for _, c := range []*struct{ Chat chat }{u.ChannelPost, u.Message, u.MyChatMember} {
			if c == nil || seen[c.Chat.ID] {
				continue
			}
			seen[c.Chat.ID] = true
			title := c.Chat.Title
			if title == "" {
				title = c.Chat.First
			}
			out = append(out, ChatInfo{c.Chat.ID, title, c.Chat.Type})
		}
	}
	return out, nil
}

func Esc(s string) string { return html.EscapeString(s) }
