package spotify

import (
	"context"
	"errors"
	"testing"

	"github.com/focusshifter/muxgoob/internal/openaicodex"
	"github.com/focusshifter/muxgoob/registry"
	openai "github.com/sashabaranov/go-openai"
)

type citedResearchFixtureClient struct {
	calls     int
	response  openai.ChatCompletionResponse
	citations []openaicodex.WebCitation
	err       error
}

func (c *citedResearchFixtureClient) CreateCitedChatCompletion(ctx context.Context, req openai.ChatCompletionRequest) (openai.ChatCompletionResponse, []openaicodex.WebCitation, error) {
	c.calls++
	return c.response, c.citations, c.err
}

func TestRequestCodexResearchRequiresNativeProvenanceAndCompleteJSON(t *testing.T) {
	fixture := criticismFixture("Without", "single")
	response := openai.ChatCompletionResponse{Choices: []openai.ChatCompletionChoice{{FinishReason: openai.FinishReasonStop, Message: openai.ChatCompletionMessage{Content: fixture.Content}}}}
	client := &citedResearchFixtureClient{response: response, citations: []openaicodex.WebCitation{{URL: fixture.Citations[0].URL, Title: "Named track review"}}}
	got, err := requestSpotifyCodexResearch(context.Background(), client, "openai/gpt-6.1-sol:online", "fixture query")
	if err != nil || got.Content != fixture.Content || len(got.Citations) != 1 || got.Citations[0].URL != fixture.Citations[0].URL {
		t.Fatalf("lost native research result: %+v %v", got, err)
	}
	parsed, err := parseSpotifyResearch(got, "single", []string{"Without"})
	if err != nil || len(parsed.Sources) != 1 || parsed.Sources[0].Provenance != "provider_citation_only; musical judgment reported by research model, not independently verified" {
		t.Fatalf("native URL metadata overstated source verification: %+v %v", parsed, err)
	}
	client.citations = nil
	if _, err := requestSpotifyCodexResearch(context.Background(), client, "openai/gpt-6.1-sol:online", "fixture query"); err == nil {
		t.Fatal("model-declared source URLs replaced missing native provenance")
	}
	client.citations = []openaicodex.WebCitation{{URL: fixture.Citations[0].URL}}
	for _, reason := range []openai.FinishReason{openai.FinishReasonLength, openai.FinishReasonToolCalls} {
		client.response.Choices[0].FinishReason = reason
		if _, err := requestSpotifyCodexResearch(context.Background(), client, "openai/gpt-6.1-sol:online", "fixture query"); err == nil {
			t.Fatalf("incomplete research accepted: %s", reason)
		}
	}
	client.response = response
	client.response.Choices[0].FinishReason = openai.FinishReasonStop
	client.response.Choices[0].Message.Refusal = "not available"
	if _, err := requestSpotifyCodexResearch(context.Background(), client, "openai/gpt-6.1-sol:online", "fixture query"); err == nil {
		t.Fatal("refusal accepted as research")
	}
	client.err = errors.New("fixture unavailable")
	if _, err := requestSpotifyCodexResearch(context.Background(), client, "openai/gpt-6.1-sol:online", "fixture query"); err == nil {
		t.Fatal("provider failure hidden")
	}
	before := client.calls
	if _, err := requestSpotifyCodexResearch(context.Background(), client, "openai/gpt-6.1-sol", "fixture query"); err == nil || client.calls != before {
		t.Fatal("offline model reached the research provider")
	}
}

func TestExplicitInvalidResearchRouteDoesNotFallBackToUncitedProvider(t *testing.T) {
	old := registry.Config
	t.Cleanup(func() { registry.Config = old })
	registry.Config = registry.Configuration{SpotifyResearchModel: "openrouter:openai/gpt-6.1-sol:online", OpenrouterApiKey: "must-not-be-used"}
	if got := fetchPerplexityGroundingContext(context.Background(), "album", "Artist", "Title", "2026", nil); len(got.Sources) != 0 {
		t.Fatal("unsupported research route returned evidence")
	}
}

func TestCodexResearchModelRequiresExplicitOnlineOpenAIID(t *testing.T) {
	for _, model := range []string{"openai/gpt-6.1-sol:online", "openai/gpt-6-luna:online"} {
		if !isSpotifyCodexResearchModel(model) {
			t.Errorf("explicit cited research model rejected: %s", model)
		}
	}
	for _, model := range []string{"", "perplexity/sonar", "openai/gpt-6.1-sol", "allmodels:deepseek/deepseek-v4.1-flash-abliterated:online", "openrouter:openai/gpt-6.1-sol:online", " openai/gpt-6.1-sol:online", "openai/gpt-6.1-sol:online\n"} {
		if isSpotifyCodexResearchModel(model) {
			t.Errorf("unsupported or nonliteral research route accepted: %q", model)
		}
	}
}
