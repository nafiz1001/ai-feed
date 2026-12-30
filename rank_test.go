package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

var discardLog = slog.New(slog.NewTextHandler(io.Discard, nil))

// fakeRanker answers each batch with the next response.
type fakeRanker struct {
	responses []RankResponse
	errs      []error
	prompts   []string
}

func (f *fakeRanker) Rank(_ context.Context, _, user string) (RankResponse, error) {
	i := len(f.prompts)
	f.prompts = append(f.prompts, user)
	return f.responses[i], f.errs[i]
}

func TestRankItems(t *testing.T) {
	day := func(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC) }
	items := []Item{
		{ID: "a", Title: "A", Published: day(1)},
		{ID: "b", Title: "B", Published: day(2)},
		{ID: "c", Title: "C"},
		{ID: "d", Title: "D"},
		{ID: "e", Title: "E"},
	}
	ranker := &fakeRanker{
		responses: []RankResponse{
			{Model: "m", Rankings: []Ranking{{ID: "i0", Score: 80}, {ID: "i1", Score: 80}}},
			// The batch of c and d, then each of its halves.
			{}, {}, {},
			// Out of range score and unknown ID.
			{Model: "m", Rankings: []Ranking{{ID: "i0", Score: 500}, {ID: "i9", Score: 99}}},
		},
		errs: []error{nil, errBatchRejected, errBatchRejected, errBatchRejected, nil},
	}
	ranked, err := rankItems(context.Background(), ranker, "genomics", items, 2, discardLog)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range ranked {
		got = append(got, r.Item.ID)
	}
	// c and d were in the rejected batch.
	if strings.Join(got, "") != "eba" || ranked[0].Score != 100 {
		t.Errorf("order %v, top score %d", got, ranked[0].Score)
	}
	if !strings.Contains(ranker.prompts[0], "genomics") || !strings.Contains(ranker.prompts[0], `"id":"i0"`) {
		t.Errorf("prompt = %s", ranker.prompts[0])
	}
}

func TestRankItemsMissingIDAndFailures(t *testing.T) {
	ctx := context.Background()
	items := []Item{{ID: "a"}, {ID: "b"}}

	for name, errs := range map[string][]error{
		"all batches rejected": {errBatchRejected, errBatchRejected},
		"API error":            {errors.New("no network"), nil},
	} {
		ranker := &fakeRanker{responses: make([]RankResponse, 2), errs: errs}
		if _, err := rankItems(ctx, ranker, "", items, 1, discardLog); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

// titleRanker answers by the article titles in the prompt.
type titleRanker struct {
	// A batch with one of these one-letter titles is rejected.
	refused string
	// skips is how many times the answer leaves out a title.
	skips    map[string]int
	requests int
}

func (r *titleRanker) Rank(_ context.Context, _, user string) (RankResponse, error) {
	r.requests++
	_, data, _ := strings.Cut(user, "<articles>\n")
	data, _, _ = strings.Cut(data, "\n</articles>")
	var articles []promptArticle
	if err := json.Unmarshal([]byte(data), &articles); err != nil {
		return RankResponse{}, err
	}
	var response RankResponse
	for _, a := range articles {
		if strings.Contains(r.refused, a.Title) {
			return RankResponse{}, errBatchRejected
		}
		if r.skips[a.Title] > 0 {
			r.skips[a.Title]--
			continue
		}
		response.Rankings = append(response.Rankings, Ranking{ID: a.ID, Score: 60})
	}
	return response, nil
}

func titledItems(titles string) []Item {
	var items []Item
	for _, title := range strings.Split(titles, "") {
		items = append(items, Item{ID: title, Title: title})
	}
	return items
}

func rankedIDs(ranked []RankedItem) string {
	var ids []string
	for _, r := range ranked {
		ids = append(ids, r.Item.ID)
	}
	slices.Sort(ids)
	return strings.Join(ids, "")
}

func TestRankItemsUnscored(t *testing.T) {
	for _, tt := range []struct {
		name         string
		ranker       titleRanker
		want         string
		wantRequests int
	}{
		// The batch of 8, then two halves at each of three splits.
		{"one refused article", titleRanker{refused: "f"}, "abcdegh", 7},
		// The batch of 8, two halves, then two splits for each half.
		{"one refused article in each half", titleRanker{refused: "bf"}, "acdegh", 11},
		{"skipped one time", titleRanker{skips: map[string]int{"c": 1}}, "abcdefgh", 2},
		{"skipped two times", titleRanker{skips: map[string]int{"c": 2}}, "abdefgh", 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ranked, err := rankItems(context.Background(), &tt.ranker, "", titledItems("abcdefgh"), 8, discardLog)
			if err != nil {
				t.Fatal(err)
			}
			if got := rankedIDs(ranked); got != tt.want || tt.ranker.requests != tt.wantRequests {
				t.Errorf("ranked %q in %d requests, want %q in %d", got, tt.ranker.requests, tt.want, tt.wantRequests)
			}
		})
	}
}

func TestRankItemsModelRejectsEverything(t *testing.T) {
	ranker := &titleRanker{refused: "abcdefghijklmnop"}
	_, err := rankItems(context.Background(), ranker, "", titledItems("abcdefghijklmnop"), 8, discardLog)
	// For each batch: the batch, two halves and four quarters.
	if !errors.Is(err, errBatchRejected) || ranker.requests != 14 {
		t.Errorf("error = %v after %d requests, want a rejection after 7 for each batch", err, ranker.requests)
	}
}

func TestReasonComesBeforeScore(t *testing.T) {
	for name, text := range map[string]string{
		"schema":                string(rankingSchema),
		"jsonObjectInstruction": jsonObjectInstruction,
	} {
		reason, score := strings.Index(text, `"reason"`), strings.Index(text, `"score"`)
		if reason < 0 || score < reason {
			t.Errorf("%s: reason at %d, score at %d", name, reason, score)
		}
	}
}

func TestTopItems(t *testing.T) {
	ranked := []RankedItem{{Score: 90}, {Score: 70}, {Score: 40}}
	for _, tt := range []struct{ minScore, topN, want int }{
		{50, 10, 2}, {50, 1, 1}, {95, 10, 0}, {0, 10, 3},
	} {
		if got := len(topItems(ranked, tt.minScore, tt.topN)); got != tt.want {
			t.Errorf("topItems(%d, %d) = %d items, want %d", tt.minScore, tt.topN, got, tt.want)
		}
	}
}

// claudeServer answers every request with the given message fields and records
// the last request.
func claudeServer(t *testing.T, status int, stopReason, text string) (opts []option.RequestOption, body *map[string]any, header *http.Header) {
	t.Helper()
	body, header = new(map[string]any), new(http.Header)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*header = r.Header.Clone()
		*body = map[string]any{}
		if err := json.NewDecoder(r.Body).Decode(body); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(map[string]any{
			"id": "msg_1", "type": "message", "role": "assistant", "model": "served-model",
			"content":     []any{map[string]any{"type": "text", "text": text}},
			"stop_reason": stopReason,
			"usage":       map[string]any{"input_tokens": 1, "output_tokens": 1},
		})
	}))
	t.Cleanup(server.Close)
	return []option.RequestOption{option.WithBaseURL(server.URL), option.WithAPIKey("test"), option.WithMaxRetries(0)}, body, header
}

const cannedRankings = `{"rankings": [{"id": "i0", "score": 77, "reason": "because"}]}`

func TestAnthropicRanker(t *testing.T) {
	opts, body, header := claudeServer(t, http.StatusOK, "end_turn", cannedRankings)
	ranker := newAnthropicRanker(AnthropicConfig{Model: "claude-opus-5-5", Effort: "low"}, opts...)
	response, err := ranker.Rank(context.Background(), "system", "user")
	if err != nil {
		t.Fatal(err)
	}
	if response.Model != "anthropic/served-model" || len(response.Rankings) != 1 || response.Rankings[0].Score != 77 {
		t.Errorf("response = %+v", response)
	}

	output, _ := (*body)["output_config"].(map[string]any)
	format, _ := output["format"].(map[string]any)
	if output["effort"] != "low" || format["type"] != "json_schema" || format["schema"] == nil {
		t.Errorf("output_config = %v", output)
	}
	if (*body)["fallbacks"] != "default" || !strings.Contains(header.Get("anthropic-beta"), "server-side-fallback-2026-07-01") {
		t.Errorf("fallbacks = %v, beta = %q", (*body)["fallbacks"], header.Get("anthropic-beta"))
	}
}

func TestAnthropicRankerWithoutFallbackAndEffort(t *testing.T) {
	opts, body, header := claudeServer(t, http.StatusOK, "end_turn", cannedRankings)
	ranker := newAnthropicRanker(AnthropicConfig{Model: "claude-haiku-5-5"}, opts...)
	if _, err := ranker.Rank(context.Background(), "system", "user"); err != nil {
		t.Fatal(err)
	}
	output, _ := (*body)["output_config"].(map[string]any)
	if _, ok := output["effort"]; ok {
		t.Error("an empty effort was sent")
	}
	if _, ok := (*body)["fallbacks"]; ok || header.Get("anthropic-beta") != "" {
		t.Errorf("fallback was sent: %v, beta = %q", (*body)["fallbacks"], header.Get("anthropic-beta"))
	}
}

func TestAnthropicRankerErrors(t *testing.T) {
	for _, tt := range []struct {
		name             string
		status           int
		stopReason, text string
		wantRejected     bool
	}{
		{"refusal", http.StatusOK, "refusal", "", true},
		{"max_tokens", http.StatusOK, "max_tokens", `{"rankings": [`, true},
		{"not JSON", http.StatusOK, "end_turn", "no", true},
		{"HTTP error", http.StatusBadRequest, "", "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			opts, _, _ := claudeServer(t, tt.status, tt.stopReason, tt.text)
			_, err := newAnthropicRanker(AnthropicConfig{Model: "claude-opus-5-5"}, opts...).Rank(context.Background(), "s", "u")
			if err == nil || errors.Is(err, errBatchRejected) != tt.wantRejected {
				t.Errorf("error = %v", err)
			}
		})
	}
}
