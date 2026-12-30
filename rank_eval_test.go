package main

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"unicode/utf8"
)

type evalCase struct {
	Title   string `json:"title"`
	Summary string `json:"summary"`
	// Min and Max are the accepted score range.
	Min int `json:"min"`
	Max int `json:"max"`
}

// TestRankingEval measures the ranking quality of a local model. It fails on an
// error only, because model answers vary between runs.
func TestRankingEval(t *testing.T) {
	model := os.Getenv("AI_FEED_EVAL_MODEL")
	if model == "" {
		t.Skip("set AI_FEED_EVAL_MODEL to an Ollama model to run the eval")
	}
	baseURL := cmp.Or(os.Getenv("AI_FEED_EVAL_BASE_URL"), "http://localhost:11434/v1")
	dir := cmp.Or(os.Getenv("AI_FEED_EVAL_DIR"), filepath.Join("testdata", "eval"))
	batchSize := defaultConfig().BatchSize
	if s := os.Getenv("AI_FEED_EVAL_BATCH_SIZE"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n <= 0 {
			t.Fatalf("AI_FEED_EVAL_BATCH_SIZE %q is not a number above 0", s)
		}
		batchSize = n
	}
	sendLimit := defaultConfig().MinScore
	effort := os.Getenv("AI_FEED_EVAL_REASONING_EFFORT")

	interests, err := os.ReadFile(filepath.Join(dir, "interests.md"))
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []evalCase
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	items := make([]Item, len(cases))
	for i, c := range cases {
		// A range on both sides of the limit cannot tell a wrong decision.
		if c.Min > c.Max || (c.Min < sendLimit && c.Max >= sendLimit) {
			t.Fatalf("case %q: bad range %d-%d for send limit %d", c.Title, c.Min, c.Max, sendLimit)
		}
		// The feed parser cuts a longer summary, so the model never gets one.
		if utf8.RuneCountInString(c.Summary) > maxSummaryRunes {
			t.Fatalf("case %q: summary longer than %d characters", c.Title, maxSummaryRunes)
		}
		items[i] = Item{ID: strconv.Itoa(i), FeedName: "eval", Title: c.Title, Summary: c.Summary}
	}

	ranker := newOpenAIRanker(OpenAIConfig{BaseURL: baseURL, Model: model, ReasoningEffort: effort}, "")
	log := slog.New(slog.NewTextHandler(t.Output(), nil))
	ranked, err := rankItems(context.Background(), ranker, string(interests), items, batchSize, log)
	if err != nil {
		t.Fatal(err)
	}
	byID := make(map[string]RankedItem, len(ranked))
	for _, r := range ranked {
		byID[r.Item.ID] = r
	}

	var inRange, wronglySent, wronglySkipped, unscored int
	for i, c := range cases {
		r, ok := byID[items[i].ID]
		// A score of 0 without a reason is an article that the model left out.
		if !ok || (r.Score == 0 && r.Reason == "") {
			unscored++
			t.Logf("no score (want %d-%d): %s", c.Min, c.Max, c.Title)
			continue
		}
		if r.Score >= c.Min && r.Score <= c.Max {
			inRange++
			continue
		}
		switch {
		case r.Score >= sendLimit && c.Max < sendLimit:
			wronglySent++
		case r.Score < sendLimit && c.Min >= sendLimit:
			wronglySkipped++
		}
		t.Logf("miss: %d (want %d-%d): %s | %s", r.Score, c.Min, c.Max, c.Title, r.Reason)
	}
	t.Logf("model %s, reasoning effort %q, batch size %d: %d of %d in range, %d wrongly sent, %d wrongly skipped, %d without a score",
		model, effort, batchSize, inRange, len(cases), wronglySent, wronglySkipped, unscored)
}
