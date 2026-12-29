package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf16"
)

// telegramAPIURL is a variable so that a test can use a local server.
var telegramAPIURL = "https://api.telegram.org"

const (
	telegramMaxLength   = 4096
	telegramTimeout     = 30 * time.Second
	telegramMaxWait     = time.Minute
	telegramTitleRunes  = 300
	telegramReasonRunes = 400
)

type telegramNotifier struct {
	client *http.Client
	apiURL string
	token  string
	chatID string
}

func newTelegramNotifier(cfg TelegramConfig, token string) *telegramNotifier {
	return &telegramNotifier{
		client: &http.Client{Timeout: telegramTimeout},
		apiURL: telegramAPIURL,
		token:  token,
		chatID: cfg.ChatID,
	}
}

func (n *telegramNotifier) Name() string { return "telegram" }

func (n *telegramNotifier) Send(ctx context.Context, report Report) error {
	for i, message := range telegramMessages(report) {
		if err := n.sendMessage(ctx, message); err != nil {
			return fmt.Errorf("telegram: message %d: %w", i+1, err)
		}
	}
	return nil
}

// telegramMessages packs whole entries into messages, so that no message
// splits an HTML tag.
func telegramMessages(report Report) []string {
	header := "<b>" + html.EscapeString(report.Title()) + "</b>"
	if !report.Ranked {
		header += "\n" + html.EscapeString(unrankedNotice)
	}
	messages := []string{header}
	for i, item := range report.Items {
		entry := telegramEntry(i+1, item, report.Ranked)
		last := len(messages) - 1
		if joined := messages[last] + "\n\n" + entry; telegramLength(joined) <= telegramMaxLength {
			messages[last] = joined
		} else {
			messages = append(messages, entry)
		}
	}
	return messages
}

// telegramEntry is at most telegramMaxLength long.
func telegramEntry(number int, r RankedItem, ranked bool) string {
	title := html.EscapeString(truncate(r.Item.Title, telegramTitleRunes))
	details := html.EscapeString(truncate(r.Item.FeedName, telegramTitleRunes))
	if ranked {
		details += fmt.Sprintf(" · score %d", r.Score)
	}
	details = "<i>" + details + "</i>"
	if r.Reason != "" {
		details += "\n" + html.EscapeString(truncate(r.Reason, telegramReasonRunes))
	}
	if r.Item.Link != "" {
		linked := fmt.Sprintf("%d. <a href=\"%s\">%s</a>\n%s", number, html.EscapeString(r.Item.Link), title, details)
		if telegramLength(linked) <= telegramMaxLength {
			return linked
		}
	}
	// Without a link, or with a link that is too long for a message. Escaping
	// makes a rune at most 5 long, so these limits keep the entry short enough.
	if !ranked {
		return fmt.Sprintf("%d. %s", number, title)
	}
	return fmt.Sprintf("%d. %s\n<i>score %d</i>", number, title, r.Score)
}

// telegramLength counts UTF-16 code units, the unit of the Telegram limit.
// The markup counts here too, which keeps a margin below the limit.
func telegramLength(s string) int {
	return len(utf16.Encode([]rune(s)))
}

func (n *telegramNotifier) sendMessage(ctx context.Context, text string) error {
	body, err := json.Marshal(map[string]any{
		"chat_id":              n.chatID,
		"text":                 text,
		"parse_mode":           "HTML",
		"link_preview_options": map[string]any{"is_disabled": true},
	})
	if err != nil {
		return err
	}

	wait, err := n.post(ctx, body)
	if wait == 0 || wait > telegramMaxWait {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(wait):
	}
	_, err = n.post(ctx, body)
	return err
}

// post also returns the wait that Telegram asks for when it limits the rate.
func (n *telegramNotifier) post(ctx context.Context, body []byte) (time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.apiURL+"/bot"+n.token+"/sendMessage", bytes.NewReader(body))
	if err != nil {
		return 0, n.redact(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := n.client.Do(req)
	if err != nil {
		return 0, n.redact(err)
	}
	defer resp.Body.Close()

	var reply struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
		Parameters  struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&reply); err != nil {
		return 0, fmt.Errorf("HTTP status %s: invalid reply: %w", resp.Status, err)
	}
	if !reply.OK {
		return time.Duration(reply.Parameters.RetryAfter) * time.Second,
			fmt.Errorf("HTTP status %s: %s", resp.Status, reply.Description)
	}
	return 0, nil
}

// redact removes the bot token. An HTTP client error holds the URL, and the
// URL holds the token.
func (n *telegramNotifier) redact(err error) error {
	return errors.New(strings.ReplaceAll(err.Error(), n.token, "<token>"))
}
