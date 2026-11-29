package spotify

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/focusshifter/muxgoob/internal/openaicodex"
	"github.com/focusshifter/muxgoob/registry"
	openai "github.com/sashabaranov/go-openai"
)

type reactionCompletionFunc func(context.Context, openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error)

func (f reactionCompletionFunc) CreateChatCompletion(ctx context.Context, req openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
	return f(ctx, req)
}

func TestReactionDisablesSilentCodexRouterFallback(t *testing.T) {
	deps, _ := ensembleTestDeps(t)
	fallbackCalls := 0
	fallback := reactionCompletionFunc(func(context.Context, openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
		fallbackCalls++
		return finalReactionFixture(reactionAssessmentFixture), nil
	})
	client := openaicodex.NewClient(openaicodex.WithCodexHome(t.TempDir()), openaicodex.WithFallbackClient(fallback))
	// Missing auth exercises fallback locally: no real credentials or network.
	if _, err := client.CreateChatCompletion(context.Background(), openai.ChatCompletionRequest{Model: testGPT, Messages: []openai.ChatCompletionMessage{{Role: openai.ChatMessageRoleUser, Content: "local fallback control"}}}); err != nil || fallbackCalls != 1 {
		t.Fatalf("control did not exercise router fallback: %d %v", fallbackCalls, err)
	}
	fallbackCalls = 0
	deps.complete = func(ctx context.Context, _ string, req openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
		return client.CreateChatCompletion(ctx, req)
	}
	text, score, err := runEnsemble(context.Background(), reactionOptions(), deps)
	if err == nil || text != "" || score.Valid || fallbackCalls != 0 {
		t.Fatalf("reaction silently switched routers: %q %+v %v calls=%d", text, score, err, fallbackCalls)
	}
}

const reactionAssessmentFixture = `{"album_rating":4,"verdict":"PRIVATE_VERDICT","feeling":"Раздражён и разочарован.","basis":[{"claim":"PRIVATE_BASIS","source_indices":[0]}]}`

func finalReactionFixture(raw string) openai.ChatCompletionResponse {
	r := completionResponse(raw)
	r.Choices[0].FinishReason = openai.FinishReasonStop
	return r
}

func reactionPhase(req openai.ChatCompletionRequest) string {
	if req.ResponseFormat != nil && req.ResponseFormat.JSONSchema != nil {
		switch req.ResponseFormat.JSONSchema.Name {
		case "spotify_review_judge":
			return "judge"
		case "spotify_review":
			return "voice"
		}
	}
	return "assessment"
}

func reactionOptions() spotifyReviewEnsembleOptions {
	return spotifyReviewEnsembleOptions{Models: []string{testGPT, testOpus}, JudgeModel: testGPT, Timeout: time.Second, Style: "reaction", ReactionPrompt: "CUSTOM_REACTION_PERSONA"}
}

func TestReactionPipelineSharesTasteNotEssayAndPreservesWholeReply(t *testing.T) {
	deps, audit := ensembleTestDeps(t)
	baseResearch := deps.research
	deps.research = func(ctx context.Context, typ, artist, title, year string, album *SpotifyAlbum) spotifyResearch {
		r := baseResearch(ctx, typ, artist, title, year, album)
		r.Sources[0].Subject = title
		r.Sources[0].Scope = "album"
		r.Sources[0].Observation = "MUSIC_PALETTE_SENTINEL"
		r.Sources[0].EvidenceQuote = "A supported MUSIC_PALETTE_SENTINEL observation."
		return r
	}
	deps.shuffle = func([]int) {}
	counts := map[string]int{}
	var mu sync.Mutex
	assessed := false
	deps.complete = func(ctx context.Context, model string, req openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
		phase := reactionPhase(req)
		mu.Lock()
		counts[phase]++
		done := assessed
		if phase == "assessment" {
			assessed = true
		}
		mu.Unlock()
		if _, ok := ctx.Deadline(); !ok {
			t.Error("reaction call has no common deadline")
		}
		switch phase {
		case "assessment":
			if model != testGPT {
				t.Errorf("assessment ignored first configured author: %s", model)
			}
			if !strings.Contains(req.Messages[len(req.Messages)-1].Content, "SUPPORTED MUSIC") {
				t.Error("assessment missing source evidence")
			}
			r := finalReactionFixture(reactionAssessmentFixture)
			r.ID = "assessment-response"
			return r, nil
		case "voice":
			if !done {
				t.Error("voice ran before private judgment")
			}
			payload := req.Messages[len(req.Messages)-1].Content
			for _, leak := range []string{"SUPPORTED MUSIC", "PRIVATE_VERDICT", "PRIVATE_BASIS", "Editorial"} {
				if strings.Contains(payload, leak) {
					t.Errorf("voice got essay material %q", leak)
				}
			}
			if !strings.Contains(payload, "MUSIC_PALETTE_SENTINEL") {
				t.Error("musical context starved before reaching the voice")
			}
			if !strings.Contains(payload, "Раздражён") || !strings.Contains(req.Messages[0].Content, "CUSTOM_REACTION_PERSONA") {
				t.Error("missing affect/persona")
			}
			if strings.Contains(req.Messages[0].Content, "Раздражён") {
				t.Error("model-produced feeling promoted to system instructions")
			}
			r := ensembleResponse("Бля, заебало.", 4)
			r.Choices[0].FinishReason = openai.FinishReasonStop
			return r, nil
		default:
			payload := req.Messages[len(req.Messages)-1].Content
			var judgeInput struct {
				ReviewPrompt string `json:"review_prompt"`
			}
			if err := json.Unmarshal([]byte(payload), &judgeInput); err != nil {
				t.Fatal(err)
			}
			for _, metadata := range []string{`"artist":"Artist"`, `"title":"Title"`, `"year":"2026"`, `"type":"album"`} {
				if !strings.Contains(judgeInput.ReviewPrompt, metadata) {
					t.Errorf("judge missing explicit metadata %q", metadata)
				}
			}
			for _, required := range []string{"SUPPORTED MUSIC", "PRIVATE_BASIS", "PRIVATE_VERDICT"} {
				if !strings.Contains(payload, required) {
					t.Errorf("judge missing %q", required)
				}
			}
			return finalReactionFixture(`{"selected_id":"candidate_1","reason":"A valid raw reaction.","rejected_ids":[]}`), nil
		}
	}
	text, rating, err := runEnsemble(context.Background(), reactionOptions(), deps)
	if err != nil || text != "Бля, заебало.\n\n4 / 10" || !rating.Valid || rating.Float64 != 4 {
		t.Fatalf("changed/rejected reaction: %q %+v %v", text, rating, err)
	}
	if counts["assessment"] != 1 || counts["voice"] != 2 || counts["judge"] != 1 {
		t.Fatalf("wrong pipeline: %+v", counts)
	}
	if audit.Assessment == nil || audit.Assessment.ResponseID != "assessment-response" || audit.Assessment.Raw != reactionAssessmentFixture || audit.Assessment.Data == nil || audit.Assessment.Model != testGPT || audit.Assessment.PromptSHA256 == "" || audit.PromptSHA256 == "" || audit.Decision != "judge_selected" {
		t.Fatalf("assessment/provenance lost: %+v", audit)
	}
}

func TestReactionPipelineFailsClosedAndKeepsRawFailures(t *testing.T) {
	for _, failure := range []string{"assessment_provider", "assessment_length", "assessment_refusal", "assessment_json", "assessment_sources", "voice_rating", "voice_length", "judge_provider", "judge_json", "judge_length", "judge_reject", "audit_failure"} {
		t.Run(failure, func(t *testing.T) {
			deps, audit := ensembleTestDeps(t)
			deps.shuffle = func([]int) {}
			var mu sync.Mutex
			voices := 0
			deps.complete = func(ctx context.Context, model string, req openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
				phase := reactionPhase(req)
				if phase == "assessment" {
					r := finalReactionFixture(reactionAssessmentFixture)
					switch failure {
					case "assessment_provider":
						return r, errors.New("provider unavailable")
					case "assessment_length":
						r.Choices[0].FinishReason = openai.FinishReasonLength
					case "assessment_refusal":
						r.Choices[0].Message.Refusal = "refusal"
					case "assessment_json":
						r.Choices[0].Message.Content = "bad-json"
					case "assessment_sources":
						r.Choices[0].Message.Content = strings.ReplaceAll(reactionAssessmentFixture, `[0]`, `[99]`)
					}
					return r, nil
				}
				if phase == "voice" {
					mu.Lock()
					voices++
					mu.Unlock()
					score := 4
					if failure == "voice_rating" {
						score = 7
					}
					r := ensembleResponse("Короткая реакция.", score)
					r.Choices[0].FinishReason = openai.FinishReasonStop
					if failure == "voice_length" {
						r.Choices[0].FinishReason = openai.FinishReasonLength
					}
					return r, nil
				}
				r := finalReactionFixture(`{"selected_id":"candidate_1","reason":"approved","rejected_ids":[]}`)
				switch failure {
				case "judge_provider":
					return r, errors.New("judge unavailable")
				case "judge_json":
					r.Choices[0].Message.Content = "bad-json"
				case "judge_length":
					r.Choices[0].FinishReason = openai.FinishReasonLength
				case "judge_reject":
					r.Choices[0].Message.Content = `{"selected_id":null,"reason":"fabricated facts","rejected_ids":["candidate_1","candidate_2"]}`
				}
				return r, nil
			}
			if failure == "audit_failure" {
				deps.audit = func(a spotifyReviewAudit) error { *audit = a; return errors.New("audit unavailable") }
			}
			text, rating, err := runEnsemble(context.Background(), reactionOptions(), deps)
			if err == nil || text != "" || rating.Valid {
				t.Fatalf("failure became publishable: %q %+v %v", text, rating, err)
			}
			if strings.HasPrefix(failure, "assessment_") {
				if voices != 0 || audit.Assessment == nil || audit.Assessment.Failure == "" {
					t.Fatalf("assessment failure leaked to writers: %+v voices=%d", audit, voices)
				}
			}
			if failure == "voice_rating" {
				if audit.Candidates[0].Rejection != "assessment_rating_changed" || !strings.Contains(audit.Candidates[0].Raw, `"album_rating":7`) {
					t.Fatalf("rating drift hidden/rewritten: %+v", audit.Candidates)
				}
			}
			if strings.HasPrefix(failure, "judge_") && failure != "judge_reject" && audit.Decision != "judge_failed" {
				t.Fatalf("unsafe operational fallback: %+v", audit)
			}
		})
	}
}

func TestReactionTracksKeepNullAndSingleVoiceStillUsesJudge(t *testing.T) {
	deps, audit := ensembleTestDeps(t)
	opts := reactionOptions()
	opts.Models = []string{testGPT}
	judged := false
	deps.complete = func(ctx context.Context, model string, req openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
		switch reactionPhase(req) {
		case "assessment":
			return finalReactionFixture(strings.Replace(reactionAssessmentFixture, `"album_rating":4`, `"album_rating":null`, 1)), nil
		case "voice":
			r := ensembleResponse("Охуенно.", nil)
			r.Choices[0].FinishReason = openai.FinishReasonStop
			return r, nil
		default:
			judged = true
			return finalReactionFixture(`{"selected_id":"candidate_1","reason":"approved","rejected_ids":[]}`), nil
		}
	}
	text, rating, _, err := generateSpotifyReviewWithDeps(context.Background(), nil, "track", "Artist", "Track", "2026", nil, opts, deps)
	if err != nil || text != "Охуенно." || rating.Valid || !judged || audit.Assessment.Data.AlbumRating != nil {
		t.Fatalf("track/single contract changed: %q %+v %v", text, rating, err)
	}
}

func TestReactionSingleSettingUsesConfiguredAuthorAndUnknownStyleDoesNotCall(t *testing.T) {
	setupReviewSettingsTest(t)
	if err := SetReviewModels(nil, []string{testGPT}); err != nil {
		t.Fatal(err)
	}
	registry.Config.SpotifyReviewStyle = "reaction"
	registry.Config.SpotifyReactionPrompt = "CUSTOM"
	opts := spotifyReviewOptionsForChat(nil)
	if len(opts.Models) != 1 || opts.Models[0] != testGPT || opts.Style != "reaction" || opts.ReactionPrompt != "CUSTOM" {
		t.Fatalf("single reaction setting lost: %+v", opts)
	}
	deps := spotifyReviewDependencies{research: func(context.Context, string, string, string, string, *SpotifyAlbum) spotifyResearch {
		t.Fatal("invalid style billed research")
		return spotifyResearch{}
	}}
	opts.Style = "reaction "
	if text, score, _, err := generateSpotifyReviewWithDeps(context.Background(), nil, "album", "Artist", "Album", "2026", nil, opts, deps); err == nil || text != "" || score.Valid {
		t.Fatal("unknown explicit style silently downgraded")
	}
}

func TestReactionCommonBudgetCoversResearchAndAuditsCancellation(t *testing.T) {
	deps, audit := ensembleTestDeps(t)
	opts := reactionOptions()
	opts.Timeout = 10 * time.Millisecond
	deps.research = func(ctx context.Context, _ string, _ string, _ string, _ string, _ *SpotifyAlbum) spotifyResearch {
		<-ctx.Done()
		return spotifyResearch{}
	}
	text, score, err := runEnsemble(context.Background(), opts, deps)
	if !errors.Is(err, context.DeadlineExceeded) || text != "" || score != (sql.NullFloat64{}) || audit.Decision != "canceled" {
		t.Fatalf("deadline not shared/audited: %q %+v %v %+v", text, score, err, audit)
	}
}

func TestReactionResponseIsTerminalNotJustParsableJSON(t *testing.T) {
	r := finalReactionFixture(`{"review_text":"body","album_rating":4}`)
	if !spotifyReactionFinalResponse(r) {
		t.Fatal("complete response rejected")
	}
	for _, reason := range []openai.FinishReason{"", openai.FinishReasonLength, openai.FinishReasonToolCalls} {
		copy := r
		copy.Choices = append([]openai.ChatCompletionChoice(nil), r.Choices...)
		copy.Choices[0].FinishReason = reason
		if spotifyReactionFinalResponse(copy) {
			t.Fatalf("accepted terminal %s", reason)
		}
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(r.Choices[0].Message.Content), &payload); err != nil {
		t.Fatal(err)
	}
}
