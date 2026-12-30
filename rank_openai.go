package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	openAIRetries       = 2
	openAITimeout       = 10 * time.Minute
	maxOpenAIReplyBytes = 10 << 20
)

// jsonObjectInstruction replaces the schema for endpoints without
// json_schema support. These endpoints also need the word "JSON" in a message.
const jsonObjectInstruction = "\n\nAnswer with only a JSON object of this form:\n" +
	`{"rankings": [{"id": "i0", "reason": "...", "score": 0}]}`

// openAIRanker uses the chat completions endpoint of an OpenAI-compatible API.
type openAIRanker struct {
	client          *http.Client
	baseURL         string
	model           string
	reasoningEffort string
	apiKey          string // empty for endpoints without authentication
	backoff         time.Duration
	// jsonObjectOnly is set after the endpoint rejected json_schema.
	jsonObjectOnly bool
}

func newOpenAIRanker(cfg OpenAIConfig, apiKey string) *openAIRanker {
	return &openAIRanker{
		client:          &http.Client{Timeout: openAITimeout},
		baseURL:         strings.TrimSuffix(cfg.BaseURL, "/"),
		model:           cfg.Model,
		reasoningEffort: cfg.ReasoningEffort,
		apiKey:          apiKey,
		backoff:         time.Second,
	}
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type statusError struct {
	status int
	body   string
}

func (e *statusError) Error() string {
	return fmt.Sprintf("HTTP status %d: %s", e.status, truncate(e.body, 500))
}

func (r *openAIRanker) Rank(ctx context.Context, system, user string) (RankResponse, error) {
	data, err := r.complete(ctx, system, user)
	if status, ok := err.(*statusError); ok && !r.jsonObjectOnly &&
		(status.status == http.StatusBadRequest || status.status == http.StatusUnprocessableEntity) {
		r.jsonObjectOnly = true
		data, err = r.complete(ctx, system, user)
	}
	if err != nil {
		return RankResponse{}, fmt.Errorf("OpenAI-compatible API: %w", err)
	}

	var reply struct {
		Model   string `json:"model"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content string `json:"content"`
				Refusal string `json:"refusal"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(data, &reply); err != nil {
		return RankResponse{}, fmt.Errorf("OpenAI-compatible API: invalid reply: %w", err)
	}
	if len(reply.Choices) == 0 {
		return RankResponse{}, fmt.Errorf("%w: the reply has no choices", errBatchRejected)
	}
	choice := reply.Choices[0]
	switch {
	case choice.Message.Refusal != "" || choice.FinishReason == "content_filter":
		return RankResponse{}, fmt.Errorf("%w: the model refused", errBatchRejected)
	case choice.FinishReason == "length":
		return RankResponse{}, fmt.Errorf("%w: the answer is cut off, set a smaller batch_size", errBatchRejected)
	}
	rankings, err := parseRankings(stripCodeFence(choice.Message.Content))
	if err != nil {
		return RankResponse{}, err
	}
	model := reply.Model
	if model == "" {
		model = r.model
	}
	return RankResponse{Rankings: rankings, Model: "openai/" + model}, nil
}

// complete sends one chat completion and retries on 429 and 5xx.
func (r *openAIRanker) complete(ctx context.Context, system, user string) ([]byte, error) {
	format := map[string]any{
		"type":        "json_schema",
		"json_schema": map[string]any{"name": "rankings", "strict": true, "schema": rankingSchema},
	}
	if r.jsonObjectOnly {
		format = map[string]any{"type": "json_object"}
		system += jsonObjectInstruction
	}
	request := map[string]any{
		"model":           r.model,
		"messages":        []chatMessage{{Role: "system", Content: system}, {Role: "user", Content: user}},
		"response_format": format,
	}
	// Some endpoints reject the field, so it is sent only on request.
	if r.reasoningEffort != "" {
		request["reasoning_effort"] = r.reasoningEffort
	}
	body, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}

	for attempt := 0; ; attempt++ {
		data, retryAfter, err := r.post(ctx, body)
		status, ok := err.(*statusError)
		if !ok || attempt == openAIRetries || (status.status != http.StatusTooManyRequests && status.status < 500) {
			return data, err
		}
		wait := max(r.backoff<<attempt, retryAfter)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}
}

// post also returns the wait that the server asks for in Retry-After.
func (r *openAIRanker) post(ctx context.Context, body []byte) ([]byte, time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "ai-feed/"+version)
	if r.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+r.apiKey)
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxOpenAIReplyBytes))
	if err != nil {
		return nil, 0, err
	}
	if resp.StatusCode != http.StatusOK {
		seconds, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		// A long wait is capped, so a timer run does not hang for hours.
		wait := min(time.Duration(max(seconds, 0))*time.Second, time.Minute)
		return nil, wait, &statusError{status: resp.StatusCode, body: string(data)}
	}
	return data, 0, nil
}

// stripCodeFence removes a Markdown fence, which some models put around JSON
// when no schema constrains them.
func stripCodeFence(s string) string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "```") {
		return s
	}
	_, s, _ = strings.Cut(s, "\n")
	return strings.TrimSuffix(strings.TrimSpace(s), "```")
}
