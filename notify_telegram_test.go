package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTelegramMessagesStayWithinTheLimit(t *testing.T) {
	var items []RankedItem
	for i := range 40 {
		items = append(items, RankedItem{
			Item: Item{
				FeedName: "Feed",
				Title:    fmt.Sprintf("T%d %s", i, strings.Repeat("𝛼<", 400)),
				Link:     "https://example.org/" + strings.Repeat("a", 100),
			},
			Reason: strings.Repeat(`"`, 1000),
		})
	}
	// A link that does not fit into any message is left out.
	items[0].Item.Link = "https://example.org/" + strings.Repeat("b", 5000)

	messages := telegramMessages(testReport(items...))
	if len(messages) < 2 {
		t.Fatalf("%d messages, want a split", len(messages))
	}
	entries := 0
	for i, m := range messages {
		if length := telegramLength(m); length > telegramMaxLength {
			t.Errorf("message %d is %d long", i, length)
		}
		for _, tag := range []string{"a", "i", "b"} {
			opened := strings.Count(m, "<"+tag+">") + strings.Count(m, "<"+tag+" ")
			if opened != strings.Count(m, "</"+tag+">") {
				t.Errorf("message %d splits a <%s> tag", i, tag)
			}
		}
		entries += strings.Count(m, "score ")
	}
	if entries != len(items) {
		t.Errorf("%d entries, want %d", entries, len(items))
	}
}

// telegramServer answers with the replies in order and records the texts.
func telegramServer(t *testing.T, replies ...string) (*telegramNotifier, *[]string) {
	t.Helper()
	texts := new([]string)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/botsecret-token/sendMessage" {
			t.Errorf("path = %q", r.URL.Path)
		}
		var body struct {
			ChatID    string `json:"chat_id"`
			Text      string `json:"text"`
			ParseMode string `json:"parse_mode"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.ChatID != "42" || body.ParseMode != "HTML" {
			t.Errorf("body = %+v, %v", body, err)
		}
		*texts = append(*texts, body.Text)
		w.Write([]byte(replies[min(len(*texts), len(replies))-1]))
	}))
	t.Cleanup(server.Close)
	n := newTelegramNotifier(TelegramConfig{ChatID: "42"}, "secret-token")
	n.apiURL = server.URL
	return n, texts
}

func TestTelegramSendRetriesAfterRateLimit(t *testing.T) {
	n, texts := telegramServer(t, `{"ok": false, "parameters": {"retry_after": 1}}`, `{"ok": true}`)
	if err := n.Send(context.Background(), testReport(trickyItem)); err != nil {
		t.Fatal(err)
	}
	if len(*texts) != 2 || strings.Contains((*texts)[1], "<script>") {
		t.Errorf("texts = %q", *texts)
	}
}

func TestTelegramErrors(t *testing.T) {
	n, _ := telegramServer(t, `{"ok": false, "description": "chat not found"}`)
	err := n.Send(context.Background(), testReport(trickyItem))
	if err == nil || !strings.Contains(err.Error(), "chat not found") {
		t.Errorf("error = %v", err)
	}

	n.apiURL = "http://127.0.0.1:1"
	err = n.Send(context.Background(), testReport(trickyItem))
	if err == nil || strings.Contains(err.Error(), "secret-token") {
		t.Errorf("error must not hold the token: %v", err)
	}
}
