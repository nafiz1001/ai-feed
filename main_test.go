package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// world is a fake feed, AI and Telegram server with a config that uses them.
type world struct {
	configPath, dbPath string
	telegramOK         bool
	feedFailures       int // how many feed requests fail before one succeeds
	feedCalls          int
	aiCalls            int
	sent               []string

	serverURL string
}

func newWorld(t *testing.T, maxItems int) *world {
	t.Helper()
	w := &world{telegramOK: true}
	published := time.Now().Add(-time.Hour).Format(time.RFC1123Z)
	old := time.Now().AddDate(0, 0, -30).Format(time.RFC1123Z)

	mux := http.NewServeMux()
	mux.HandleFunc("/feed", func(rw http.ResponseWriter, r *http.Request) {
		w.feedCalls++
		if w.feedCalls <= w.feedFailures {
			rw.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if r.Header.Get("If-None-Match") == `"v1"` {
			rw.WriteHeader(http.StatusNotModified)
			return
		}
		rw.Header().Set("ETag", `"v1"`)
		fmt.Fprintf(rw, `<rss version="2.0"><channel>
			<item><title>Relevant paper</title><guid>a</guid><pubDate>%[1]s</pubDate></item>
			<item><title>Other paper</title><guid>b</guid><pubDate>%[1]s</pubDate></item>
			<item><title>Old paper</title><guid>c</guid><pubDate>%[2]s</pubDate></item>
		</channel></rss>`, published, old)
	})
	mux.HandleFunc("/v1/chat/completions", func(rw http.ResponseWriter, _ *http.Request) {
		w.aiCalls++
		writeChatReply(rw, "stop", `{"rankings": [{"id": "i0", "score": 90, "reason": "yes"}, {"id": "i1", "score": 10, "reason": "no"}]}`)
	})
	mux.HandleFunc("/bottoken/sendMessage", func(rw http.ResponseWriter, r *http.Request) {
		var body struct {
			Text string `json:"text"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		if w.telegramOK {
			w.sent = append(w.sent, body.Text)
		}
		json.NewEncoder(rw).Encode(map[string]any{"ok": w.telegramOK, "description": "down"})
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	w.serverURL = server.URL

	originalURL := telegramAPIURL
	telegramAPIURL = server.URL
	t.Cleanup(func() { telegramAPIURL = originalURL })
	t.Setenv("TELEGRAM_BOT_TOKEN", "token")
	t.Setenv("OPENAI_API_KEY", "")

	dir := t.TempDir()
	w.dbPath = filepath.Join(dir, "ai-feed.db")
	interests := filepath.Join(dir, "interests.md")
	if err := os.WriteFile(interests, []byte("genomics"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.configPath = writeConfig(t, fmt.Sprintf(`{
		"feeds": [{"name": "F", "url": "%[1]s/feed"}],
		"interests_file": %[2]q, "db_path": %[3]q, "max_items_per_run": %[4]d,
		"provider": "openai", "openai": {"base_url": "%[1]s/v1", "model": "m"},
		"notify": {"telegram": {"enabled": true, "chat_id": "1"}}
	}`, server.URL, interests, w.dbPath, maxItems))
	return w
}

func (w *world) run(t *testing.T, wantCode int, args ...string) (stdout string) {
	t.Helper()
	var out, errOut strings.Builder
	code := run(context.Background(), append([]string{"--config", w.configPath}, args...), &out, &errOut)
	if code != wantCode {
		t.Fatalf("exit code %d, want %d:\n%s", code, wantCode, errOut.String())
	}
	return out.String()
}

func (w *world) query(t *testing.T, query string) (value string) {
	t.Helper()
	store, err := openStore(context.Background(), w.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.db.QueryRow(query).Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

func TestRunSendsEachArticleOneTime(t *testing.T) {
	w := newWorld(t, 200)
	w.run(t, 0)
	w.run(t, 0)

	if w.aiCalls != 1 || len(w.sent) != 1 {
		t.Fatalf("AI calls %d, messages %d, want 1 and 1", w.aiCalls, len(w.sent))
	}
	if !strings.Contains(w.sent[0], "Relevant paper") || strings.Contains(w.sent[0], "Other paper") {
		t.Errorf("message = %s", w.sent[0])
	}
	if got := w.query(t, "SELECT group_concat(substr(id, -1) || ':' || (sent_at IS NOT NULL), ' ' ORDER BY id) FROM articles"); got != "a:1 b:0" {
		t.Errorf("articles = %q", got)
	}
	if got := w.query(t, "SELECT etag FROM feeds"); got != `"v1"` {
		t.Errorf("etag = %q", got)
	}
}

func TestDryRunSendsAndWritesNothing(t *testing.T) {
	w := newWorld(t, 200)
	out := w.run(t, 0, "--dry-run")
	if !strings.Contains(out, "Relevant paper") || len(w.sent) != 0 {
		t.Errorf("output %q, messages %d", out, len(w.sent))
	}
	if _, err := os.Stat(w.dbPath); !os.IsNotExist(err) {
		t.Errorf("a dry run made the database: %v", err)
	}
}

func TestRunRetriesAfterFailedSend(t *testing.T) {
	w := newWorld(t, 200)
	w.telegramOK = false
	w.run(t, 1)
	if got := w.query(t, "SELECT COUNT(*) FROM articles"); got != "0" {
		t.Fatalf("a failed run saved %s articles", got)
	}
	w.telegramOK = true
	w.run(t, 0)
	if len(w.sent) != 1 {
		t.Errorf("messages = %d", len(w.sent))
	}
}

func TestRunRetriesWhenEveryFeedFails(t *testing.T) {
	original := fetchRetryWaits
	fetchRetryWaits = []time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() { fetchRetryWaits = original })

	for _, tt := range []struct {
		name                                        string
		failures, wantCode, wantFeedCalls, wantSent int
		args                                        []string
	}{
		{"network comes up", 2, 0, 3, 1, nil},
		{"network stays down", 100, 1, 3, 0, nil},
		{"dry run", 100, 1, 1, 0, []string{"--dry-run"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(t, 200)
			w.feedFailures = tt.failures
			w.run(t, tt.wantCode, tt.args...)
			if w.feedCalls != tt.wantFeedCalls || w.aiCalls != tt.wantSent || len(w.sent) != tt.wantSent {
				t.Errorf("feed calls %d, AI calls %d, messages %d", w.feedCalls, w.aiCalls, len(w.sent))
			}
		})
	}
}

func TestFetchRetryStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	feeds := []FeedConfig{{Name: "F", URL: "http://127.0.0.1:9/feed"}}
	_, err := fetchFeedsWithRetry(ctx, "test-agent", feeds, nil, []time.Duration{time.Hour}, discardLog)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v", err)
	}
}

func TestRunKeepsArticlesOverTheLimit(t *testing.T) {
	w := newWorld(t, 1)
	w.run(t, 0)
	if got := w.query(t, "SELECT COALESCE(etag, '') FROM feeds"); got != "" {
		t.Errorf("etag %q was saved, so the second article is lost", got)
	}
	w.run(t, 0)
	if got := w.query(t, "SELECT COUNT(*) FROM articles"); got != "2" {
		t.Errorf("articles = %s, want 2", got)
	}
}

func TestRunWithoutAISendsNewestTopN(t *testing.T) {
	w := newWorld(t, 200)
	// No interests file: a run without AI does not read it.
	w.configPath = writeConfig(t, fmt.Sprintf(`{
		"feeds": [{"name": "F", "url": "%[1]s/feed"}],
		"interests_file": "/nonexistent/interests.md", "db_path": %[2]q,
		"provider": "none", "top_n": 1,
		"notify": {"telegram": {"enabled": true, "chat_id": "1"}}
	}`, w.serverURL, w.dbPath))

	w.run(t, 0)
	if w.aiCalls != 0 || len(w.sent) != 1 {
		t.Fatalf("AI calls %d, messages %d, want 0 and 1", w.aiCalls, len(w.sent))
	}
	if !strings.Contains(w.sent[0], "Not sorted") || strings.Contains(w.sent[0], "score") {
		t.Errorf("message = %s", w.sent[0])
	}
	if got := w.query(t, "SELECT group_concat(substr(id, -1) || ':' || model || ':' || (sent_at IS NOT NULL), ' ') FROM articles"); got != "a:none:1" {
		t.Errorf("articles = %q", got)
	}

	// The article past top_n waits for the next run.
	w.run(t, 0)
	if len(w.sent) != 2 || !strings.Contains(w.sent[1], "Other paper") {
		t.Fatalf("messages = %q", w.sent)
	}
	if got := w.query(t, "SELECT COUNT(*) FROM articles"); got != "2" {
		t.Errorf("articles = %s, want 2", got)
	}
}
