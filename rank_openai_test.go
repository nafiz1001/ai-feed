package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type chatRequest struct {
	Model          string        `json:"model"`
	Messages       []chatMessage `json:"messages"`
	ResponseFormat struct {
		Type string `json:"type"`
	} `json:"response_format"`
}

// openAIServer lets reply answer each request and records the requests.
func openAIServer(t *testing.T, reply func(w http.ResponseWriter, call int, req chatRequest)) (*openAIRanker, *[]chatRequest) {
	t.Helper()
	requests := new([]chatRequest)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer key" {
			t.Errorf("path %q, authorization %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		*requests = append(*requests, req)
		reply(w, len(*requests), req)
	}))
	t.Cleanup(server.Close)
	ranker := newOpenAIRanker(OpenAIConfig{BaseURL: server.URL + "/v1/", Model: "m"}, "key")
	ranker.backoff = time.Millisecond
	return ranker, requests
}

func writeChatReply(w http.ResponseWriter, finishReason, content string) {
	json.NewEncoder(w).Encode(map[string]any{
		"model": "served-model",
		"choices": []any{map[string]any{
			"finish_reason": finishReason,
			"message":       map[string]any{"role": "assistant", "content": content},
		}},
	})
}

func TestOpenAIRankerRetriesThenSucceeds(t *testing.T) {
	ranker, requests := openAIServer(t, func(w http.ResponseWriter, call int, _ chatRequest) {
		switch call {
		case 1:
			w.WriteHeader(http.StatusTooManyRequests)
		case 2:
			w.WriteHeader(http.StatusBadGateway)
		default:
			writeChatReply(w, "stop", cannedRankings)
		}
	})
	response, err := ranker.Rank(context.Background(), "system", "user")
	if err != nil {
		t.Fatal(err)
	}
	if response.Model != "openai/served-model" || response.Rankings[0].Score != 77 {
		t.Errorf("response = %+v", response)
	}
	if len(*requests) != 3 || (*requests)[0].ResponseFormat.Type != "json_schema" {
		t.Errorf("requests = %+v", *requests)
	}
}

func TestOpenAIRankerSendsReasoningEffortOnlyIfSet(t *testing.T) {
	for _, effort := range []string{"", "none"} {
		var body map[string]any
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			writeChatReply(w, "stop", cannedRankings)
		}))
		defer server.Close()

		ranker := newOpenAIRanker(OpenAIConfig{BaseURL: server.URL, Model: "m", ReasoningEffort: effort}, "")
		if _, err := ranker.Rank(context.Background(), "s", "u"); err != nil {
			t.Fatal(err)
		}
		got, sent := body["reasoning_effort"]
		if sent != (effort != "") || (sent && got != effort) {
			t.Errorf("effort %q: sent %v, value %v", effort, sent, got)
		}
	}
}

func TestOpenAIRankerFallsBackToJSONObject(t *testing.T) {
	ranker, requests := openAIServer(t, func(w http.ResponseWriter, _ int, req chatRequest) {
		if req.ResponseFormat.Type == "json_schema" {
			http.Error(w, "response_format json_schema is not supported", http.StatusBadRequest)
			return
		}
		writeChatReply(w, "stop", "```json\n"+cannedRankings+"\n```")
	})
	for range 2 {
		if _, err := ranker.Rank(context.Background(), "system", "user"); err != nil {
			t.Fatal(err)
		}
	}
	// The second batch must not try json_schema again.
	if len(*requests) != 3 {
		t.Fatalf("%d requests, want 3", len(*requests))
	}
	last := (*requests)[2]
	if last.ResponseFormat.Type != "json_object" || !strings.Contains(last.Messages[0].Content, "JSON object") {
		t.Errorf("request = %+v", last)
	}
}

func TestOpenAIRankerErrors(t *testing.T) {
	for _, tt := range []struct {
		name         string
		reply        func(w http.ResponseWriter)
		wantCalls    int
		wantRejected bool
	}{
		{"server error", func(w http.ResponseWriter) { w.WriteHeader(500) }, 3, false},
		{"wrong key", func(w http.ResponseWriter) { w.WriteHeader(401) }, 1, false},
		{"cut off", func(w http.ResponseWriter) { writeChatReply(w, "length", "{") }, 1, true},
		{"filtered", func(w http.ResponseWriter) { writeChatReply(w, "content_filter", "") }, 1, true},
		{"no rankings", func(w http.ResponseWriter) { writeChatReply(w, "stop", "{}") }, 1, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ranker, requests := openAIServer(t, func(w http.ResponseWriter, _ int, _ chatRequest) { tt.reply(w) })
			_, err := ranker.Rank(context.Background(), "s", "u")
			if err == nil || errors.Is(err, errBatchRejected) != tt.wantRejected {
				t.Errorf("error = %v", err)
			}
			if len(*requests) != tt.wantCalls {
				t.Errorf("%d calls, want %d", len(*requests), tt.wantCalls)
			}
		})
	}
}
