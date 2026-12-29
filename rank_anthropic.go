package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// The SDK refuses a larger non-streaming request. This is enough for the
// thinking and the answer of a batch of 100 articles.
const anthropicMaxTokens = 16000

type anthropicRanker struct {
	client anthropic.Client
	model  string
	effort string
}

// newAnthropicRanker reads the credentials from the environment
// (ANTHROPIC_API_KEY), unless opts gives them.
func newAnthropicRanker(cfg AnthropicConfig, opts ...option.RequestOption) *anthropicRanker {
	return &anthropicRanker{client: anthropic.NewClient(opts...), model: cfg.Model, effort: cfg.Effort}
}

// hasRefusalFallback reports whether the API accepts fallbacks: "default" for
// the model. Other models, such as Claude Haiku, reject the request.
func hasRefusalFallback(model string) bool {
	for _, prefix := range []string{"claude-opus-5", "claude-sonnet-5-5", "claude-fable-5", "claude-mythos-5"} {
		if strings.HasPrefix(model, prefix) {
			return true
		}
	}
	return false
}

func (r *anthropicRanker) Rank(ctx context.Context, system, user string) (RankResponse, error) {
	params := anthropic.BetaMessageNewParams{
		Model:     r.model,
		MaxTokens: anthropicMaxTokens,
		System:    []anthropic.BetaTextBlockParam{{Text: system}},
		Messages: []anthropic.BetaMessageParam{
			anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(user)),
		},
		OutputConfig: anthropic.BetaOutputConfigParam{
			// An empty effort is left out: some models do not accept it.
			Effort: anthropic.BetaOutputConfigEffort(r.effort),
			Format: anthropic.BetaJSONOutputFormatParam{Schema: rankingSchema},
		},
	}
	if hasRefusalFallback(r.model) {
		params.Fallbacks = anthropic.BetaFallbacksParamOfDefault()
		params.Betas = []anthropic.AnthropicBeta{anthropic.AnthropicBetaServerSideFallback2026_07_01}
	}

	message, err := r.client.Beta.Messages.New(ctx, params)
	if err != nil {
		return RankResponse{}, fmt.Errorf("Claude API: %w", err)
	}
	switch message.StopReason {
	case anthropic.BetaStopReasonRefusal:
		return RankResponse{}, fmt.Errorf("%w: Claude refused (category %q)", errBatchRejected, message.StopDetails.Category)
	case anthropic.BetaStopReasonMaxTokens:
		return RankResponse{}, fmt.Errorf("%w: the answer reached max_tokens, set a smaller batch_size", errBatchRejected)
	}

	var text strings.Builder
	for _, block := range message.Content {
		switch block.Type {
		case "fallback":
			// Text before this block is from the model that declined.
			text.Reset()
		case "text":
			text.WriteString(block.Text)
		}
	}
	rankings, err := parseRankings(text.String())
	if err != nil {
		return RankResponse{}, err
	}
	// message.Model names the fallback model if it gave the answer.
	return RankResponse{Rankings: rankings, Model: "anthropic/" + string(message.Model)}, nil
}
