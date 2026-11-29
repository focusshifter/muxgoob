package spotify

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"time"

	"github.com/focusshifter/muxgoob/internal/openaicodex"
	"github.com/focusshifter/muxgoob/registry"
	openai "github.com/sashabaranov/go-openai"
)

var spotifyCodexResearchModelPattern = regexp.MustCompile(`^openai/gpt-[a-zA-Z0-9.-]+:online$`)

func isSpotifyCodexResearchModel(model string) bool {
	return len(model) <= 200 && spotifyCodexResearchModelPattern.MatchString(model)
}

type spotifyCitedResearchClient interface {
	CreateCitedChatCompletion(context.Context, openai.ChatCompletionRequest) (openai.ChatCompletionResponse, []openaicodex.WebCitation, error)
}

func requestSpotifyCodexResearch(ctx context.Context, client spotifyCitedResearchClient, model, query string) (researchResponse, error) {
	if !isSpotifyCodexResearchModel(model) {
		return researchResponse{}, fmt.Errorf("unsupported cited research route")
	}
	response, citations, err := client.CreateCitedChatCompletion(openaicodex.WithoutFallback(ctx), openai.ChatCompletionRequest{
		Model: model, MaxTokens: 4600,
		Messages: []openai.ChatCompletionMessage{{Role: openai.ChatMessageRoleUser, Content: query}},
	})
	if err != nil {
		return researchResponse{}, err
	}
	if len(response.Choices) != 1 || response.Choices[0].FinishReason != openai.FinishReasonStop || response.Choices[0].Message.Refusal != "" || len(citations) == 0 {
		return researchResponse{}, fmt.Errorf("cited research returned no complete supported evidence")
	}
	result := researchResponse{Content: response.Choices[0].Message.Content}
	for _, citation := range citations {
		result.Citations = append(result.Citations, researchCitation{URL: citation.URL, Title: citation.Title})
	}
	return result, nil
}

func fetchSpotifyCodexGroundingContext(parent context.Context, typ, artist, title, year string, album *SpotifyAlbum) spotifyResearch {
	// This is an explicit, independent research workload. It never follows the
	// main reply model and never silently becomes an uncited completion.
	model := registry.Config.SpotifyResearchModel
	if !isSpotifyCodexResearchModel(model) {
		log.Printf("[spotify] Unsupported explicit research route")
		return spotifyResearch{}
	}
	ctx, cancel := context.WithTimeout(parent, 100*time.Second)
	defer cancel()
	client := openaicodex.NewClient()
	search := func(ctx context.Context, query string) (researchResponse, error) {
		return requestSpotifyCodexResearch(ctx, client, model, query)
	}
	return researchSpotifyCriticismWithPassTimeout(ctx, search, typ, artist, title, year, album, 90*time.Second)
}
