package spotify

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestReactionHasOptionalMusicMaterialNotJustMood(t *testing.T) {
	rating := 7.7
	assessment := spotifyReviewAssessment{AlbumRating: &rating, Verdict: "PRIVATE_WRITING_PLAN", Feeling: "Радует и увлекает.", Basis: []spotifyAssessmentBasis{{Claim: "PRIVATE_REASONING", SourceIndices: []int{0}}}}
	research := spotifyResearch{Sources: []spotifyCriticism{{Subject: "Specific Track", Scope: "single", Observation: "pulsing beats and laser synths", EvidenceQuote: "Specific Track combines pulsing beats and laser synths.", Argument: "DO_NOT_PASS_ARGUMENT", Praise: "DO_NOT_PASS_PRAISE", Publication: "DO_NOT_PASS_PUBLICATION"}}}
	req := buildSpotifyReactionRequest("model", "album", "Artist", "Album", "2026", assessment, research, "")
	var payload map[string]json.RawMessage
	if err := json.Unmarshal([]byte(req.Messages[1].Content), &payload); err != nil {
		t.Fatal(err)
	}
	material, ok := payload["material"]
	if !ok {
		t.Fatal("speaker is still starved of musical material")
	}
	var entries []struct {
		SourceIndex int    `json:"source_index"`
		Subject     string `json:"subject"`
		Scope       string `json:"scope"`
		Observation string `json:"reported_observation"`
		Excerpt     string `json:"reported_excerpt"`
	}
	if err := json.Unmarshal(material, &entries); err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].SourceIndex != 0 || entries[0].Subject != "Specific Track" || entries[0].Scope != "single" || entries[0].Observation != research.Sources[0].Observation || entries[0].Excerpt != research.Sources[0].EvidenceQuote {
		t.Fatalf("material lost/rewritten: %+v", entries)
	}
	for _, private := range []string{assessment.Verdict, assessment.Basis[0].Claim, "DO_NOT_PASS_ARGUMENT", "DO_NOT_PASS_PRAISE", "DO_NOT_PASS_PUBLICATION"} {
		if strings.Contains(req.Messages[1].Content, private) {
			t.Fatalf("private outline leaked: %s", private)
		}
	}
	if strings.Contains(req.Messages[0].Content, research.Sources[0].EvidenceQuote) {
		t.Fatal("source text became system instructions")
	}
	for _, ban := range []string{"You have only metadata and feeling", "Не превращай чувство в теоретический тезис или рецензионное эссе"} {
		if strings.Contains(req.Messages[0].Content, ban) {
			t.Fatalf("old microscopic-output pressure remains: %s", ban)
		}
	}
	// Both a fragment and a developed reply remain structurally valid.
	for _, body := range []string{"Бля, да.", strings.Repeat("Подробная живая реплика. ", 120)} {
		raw, _ := json.Marshal(map[string]any{"review_text": body, "album_rating": rating})
		if err := validateSpotifyReactionRating(string(raw), "album", assessment); err != nil {
			t.Fatalf("length became a gate: %v", err)
		}
	}
}
