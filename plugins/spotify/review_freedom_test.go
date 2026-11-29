package spotify

import (
	"context"
	"strings"
	"testing"

	openai "github.com/sashabaranov/go-openai"
)

func TestSpotifyEnsembleAcceptsBriefUnpolishedVerdict(t *testing.T) {
	deps, _ := ensembleTestDeps(t)
	opts := ensembleTestOptions()
	opts.Models = []string{testGPT}
	const body = "бля, хуйня какая-то тбх"
	judged := false
	deps.complete = func(ctx context.Context, model string, req openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
		if req.ResponseFormat.JSONSchema.Name == "spotify_review_judge" {
			judged = true
			if !strings.Contains(req.Messages[0].Content+req.Messages[len(req.Messages)-1].Content, body) {
				t.Fatal("short candidate lost before judge")
			}
			return completionResponse(`{"selected_id":"candidate_1","reason":"a complete blunt personal reaction","rejected_ids":[]}`), nil
		}
		return ensembleResponse(body, 4), nil
	}
	review, rating, err := runEnsemble(context.Background(), opts, deps)
	if err != nil || !judged || !rating.Valid || rating.Float64 != 4 || review != body+"\n\n4 / 10" {
		t.Fatalf("brief verdict rejected or padded: %q %+v judged=%t err=%v", review, rating, judged, err)
	}
}

func TestSpotifyJudgeAllowsReactionWithoutEssay(t *testing.T) {
	for _, required := range []string{"A brief, blunt reaction can be a complete review", "Do not require a developed argument", "Length is not quality"} {
		if !strings.Contains(spotifyReviewJudgeInstructions, required) {
			t.Errorf("missing expressive freedom: %s", required)
		}
	}
	for _, forbidden := range []string{"150–200", "150 words", "BOTH a substantive musical argument", "Сначала подготовь черновик"} {
		if strings.Contains(defaultSpotifyReviewPrompt, forbidden) || strings.Contains(spotifyReviewJudgeInstructions, forbidden) {
			t.Errorf("essay requirement remains: %s", forbidden)
		}
	}
}
