package spotify

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/focusshifter/muxgoob/database"
	"github.com/focusshifter/muxgoob/registry"
	openai "github.com/sashabaranov/go-openai"
)

func reviewPromptValues(opts spotifyReviewEnsembleOptions) map[string]string {
	return map[string]string{
		SpotifyReactionPromptKey:    opts.ReactionPrompt,
		SpotifyAssessmentPromptKey:  opts.AssessmentPrompt,
		SpotifyReviewJudgePromptKey: opts.JudgePrompt,
		SpotifyReviewPromptKey:      opts.ReviewPrompt,
	}
}

func setTestReviewPrompts(t *testing.T, scope *int64, prefix string) {
	t.Helper()
	for key := range reviewPromptValues(spotifyReviewEnsembleOptions{}) {
		if err := registry.SetPluginSetting(scope, SpotifyPluginName, key, prefix+key); err != nil {
			t.Fatal(err)
		}
	}
}

func TestReviewPromptOptionsHotLoadScopedReaction(t *testing.T) {
	setupReviewSettingsTest(t)
	registry.Config.SpotifyReactionPrompt = "YAMLreaction_prompt"
	registry.Config.SpotifyAssessmentPrompt = "YAMLassessment_prompt"
	registry.Config.SpotifyReviewJudgePrompt = "YAMLreview_judge_prompt"
	registry.Config.SpotifyReviewPrompt = "YAMLreview_prompt"
	chat, other := int64(-100123), int64(-100456)
	check := func(scope *int64, prefix string) {
		t.Helper()
		for key, got := range reviewPromptValues(spotifyReviewOptionsForChat(scope)) {
			if want := prefix + key; got != want {
				t.Fatalf("%s = %q, want %q", key, got, want)
			}
		}
	}
	check(&chat, "YAML")
	setTestReviewPrompts(t, nil, "GLOBAL")
	check(&chat, "GLOBAL")
	check(nil, "GLOBAL")
	setTestReviewPrompts(t, &chat, "CHAT")
	check(&chat, "CHAT")
	check(&other, "GLOBAL")
	check(nil, "GLOBAL")
	setTestReviewPrompts(t, &chat, "EDITED WITHOUT RELOAD")
	check(&chat, "EDITED WITHOUT RELOAD")
	for _, blank := range []string{"", " \n\t"} {
		for key := range reviewPromptValues(spotifyReviewEnsembleOptions{}) {
			if err := registry.SetPluginSetting(&chat, SpotifyPluginName, key, blank); err != nil {
				t.Fatal(err)
			}
		}
		check(&chat, "GLOBAL")
	}
	for key := range reviewPromptValues(spotifyReviewEnsembleOptions{}) {
		if err := registry.SetPluginSetting(nil, SpotifyPluginName, key, " \t"); err != nil {
			t.Fatal(err)
		}
	}
	check(&chat, "YAML")
	registry.Config.SpotifyReactionPrompt = " \n"
	registry.Config.SpotifyAssessmentPrompt = ""
	registry.Config.SpotifyReviewJudgePrompt = "\t"
	registry.Config.SpotifyReviewPrompt = " "
	got := spotifyReviewOptionsForChat(&chat)
	if got.ReactionPrompt != defaultSpotifyReactionPrompt || got.AssessmentPrompt != defaultSpotifyAssessmentPrompt || got.JudgePrompt != spotifyReviewJudgeInstructions || got.ReviewPrompt != defaultSpotifyReviewPrompt {
		t.Fatal("blank DB/YAML values did not fall back to embedded prompts")
	}
}

func TestReviewPromptFallbackWithoutSettingsDB(t *testing.T) {
	setupReviewSettingsTest(t)
	registry.Config.SpotifyReactionPrompt = "YAML"
	db := database.DB
	database.DB = nil
	if got := spotifyReviewOptionsForChat(nil).ReactionPrompt; got != "YAML" {
		t.Fatalf("no DB: %q", got)
	}
	database.DB = db
	if _, err := db.Exec(`DROP TABLE plugin_settings`); err != nil {
		t.Fatal(err)
	}
	if got := spotifyReviewOptionsForChat(nil).ReactionPrompt; got != "YAML" {
		t.Fatalf("failed DB query: %q", got)
	}
}

func TestReactionPipelineUsesOneHotLoadedPromptSnapshot(t *testing.T) {
	setupReviewSettingsTest(t)
	registry.Config.SpotifyReviewStyle = "reaction"
	if err := SetReviewModels(nil, []string{testGPT, testOpus}); err != nil {
		t.Fatal(err)
	}
	setTestReviewPrompts(t, nil, "OLD_")
	opts := spotifyReviewOptionsForChat(nil)
	deps, audit := ensembleTestDeps(t)
	var expectedJudgeHash string
	baseResearch := deps.research
	deps.research = func(ctx context.Context, typ, artist, title, year string, album *SpotifyAlbum) spotifyResearch {
		// DB changes after options resolution, even before assessment, affect only
		// the next generation. Change YAML too to catch accidental late config reads.
		setTestReviewPrompts(t, nil, "NEW_")
		registry.Config.SpotifyAssessmentPrompt = "LATE YAML"
		return baseResearch(ctx, typ, artist, title, year, album)
	}
	deps.shuffle = func([]int) {}
	counts := map[string]int{}
	var mu sync.Mutex
	deps.complete = func(_ context.Context, _ string, req openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
		phase := reactionPhase(req)
		mu.Lock()
		counts[phase]++
		mu.Unlock()
		key := map[string]string{"assessment": SpotifyAssessmentPromptKey, "voice": SpotifyReactionPromptKey, "judge": SpotifyReviewJudgePromptKey}[phase]
		want := "OLD_" + key
		if phase == "voice" {
			want += "\n\n" + spotifyReactionBoundary
		}
		if req.Messages[0].Role != openai.ChatMessageRoleSystem || req.Messages[0].Content != want {
			t.Errorf("%s did not use snapshot system prompt", phase)
		}
		if req.ResponseFormat == nil || req.ResponseFormat.JSONSchema == nil || !req.ResponseFormat.JSONSchema.Strict {
			t.Errorf("%s lost schema", phase)
		}
		switch phase {
		case "assessment":
			return finalReactionFixture(reactionAssessmentFixture), nil
		case "voice":
			if strings.Contains(req.Messages[1].Content, "OLD_") {
				t.Error("trusted prompt moved into voice user payload")
			}
			return finalReactionFixture(`{"review_text":"Whole reply","album_rating":4}`), nil
		default:
			messages, _ := json.Marshal(req.Messages)
			expectedJudgeHash = fmt.Sprintf("%x", sha256.Sum256(messages))
			if !strings.Contains(req.Messages[1].Content, "OLD_reaction_prompt") || strings.Contains(req.Messages[1].Content, "NEW_") {
				t.Error("judge did not receive the actors' snapshot persona")
			}
			return finalReactionFixture(`{"selected_id":"candidate_1","reason":"approved","rejected_ids":[]}`), nil
		}
	}
	text, rating, err := runEnsemble(context.Background(), opts, deps)
	if err != nil || text != "Whole reply\n\n4 / 10" || !rating.Valid || rating.Float64 != 4 {
		t.Fatalf("pipeline: %q %+v %v", text, rating, err)
	}
	if expectedJudgeHash == "" || audit.JudgePromptSHA256 != expectedJudgeHash {
		t.Fatal("hot-loaded judge request hash not retained in audit")
	}
	if counts["assessment"] != 1 || counts["voice"] != 2 || counts["judge"] != 1 {
		t.Fatalf("counts: %v", counts)
	}
	for key, got := range reviewPromptValues(spotifyReviewOptionsForChat(nil)) {
		if got != "NEW_"+key {
			t.Fatalf("next generation %s = %q", key, got)
		}
	}
}

func TestDirectPipelineUsesHotLoadedSnapshotForSingleAndEnsemble(t *testing.T) {
	for _, ensemble := range []bool{false, true} {
		t.Run(map[bool]string{false: "single", true: "ensemble"}[ensemble], func(t *testing.T) {
			setupReviewSettingsTest(t)
			registry.Config.SpotifyReviewStyle = "direct"
			models := []string{testGPT}
			if ensemble {
				models = append(models, testOpus)
			}
			if err := SetReviewModels(nil, models); err != nil {
				t.Fatal(err)
			}
			setTestReviewPrompts(t, nil, "OLD_")
			opts := spotifyReviewOptionsForChat(nil)
			deps, _ := ensembleTestDeps(t)
			baseResearch := deps.research
			deps.research = func(ctx context.Context, typ, artist, title, year string, album *SpotifyAlbum) spotifyResearch {
				setTestReviewPrompts(t, nil, "NEW_")
				registry.Config.SpotifyReviewPrompt = "LATE YAML"
				return baseResearch(ctx, typ, artist, title, year, album)
			}
			check := func(prompt string) {
				if !strings.Contains(prompt, "OLD_review_prompt") || strings.Contains(prompt, "NEW_") || strings.Contains(prompt, "LATE YAML") {
					t.Error("direct prompt snapshot changed")
				}
			}
			deps.legacy = func(_ context.Context, _ *int64, prompt, _ string) (string, sql.NullFloat64, string, error) {
				check(prompt)
				return "Single reply", sql.NullFloat64{Float64: 4, Valid: true}, testGPT, nil
			}
			deps.complete = func(_ context.Context, _ string, req openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
				if reactionPhase(req) == "judge" {
					if req.Messages[0].Content != "OLD_review_judge_prompt" {
						t.Error("direct judge snapshot changed")
					}
					check(req.Messages[1].Content)
					return completionResponse(`{"selected_id":"candidate_1","reason":"approved","rejected_ids":[]}`), nil
				}
				check(req.Messages[0].Content)
				return ensembleResponse("Whole reply", 4), nil
			}
			if text, score, err := runEnsemble(context.Background(), opts, deps); err != nil || text == "" || !score.Valid {
				t.Fatalf("direct: %q %+v %v", text, score, err)
			}
		})
	}
}
