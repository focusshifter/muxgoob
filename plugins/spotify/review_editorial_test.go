package spotify

import (
	"strings"
	"testing"
)

func TestReviewJudgeRequiresCharacterArgumentAndScoreCoherence(t *testing.T) {
	for _, rule := range []string{
		"BOTH a substantive musical argument AND a recognizable individual character",
		"rating must express the same evaluative verdict",
		"technical skill, ambition or experimentation is not automatically a musical virtue",
		"a chain of interchangeable metaphors is not character",
		"one surviving candidate is not automatically suitable",
	} {
		if !strings.Contains(spotifyReviewJudgeInstructions, rule) {
			t.Errorf("missing editorial acceptance rule: %s", rule)
		}
	}
	for _, forbidden := range []string{"Polyphia", "BE NOT AFRAID", "4/10", "at most 4"} {
		if strings.Contains(spotifyReviewJudgeInstructions, forbidden) {
			t.Errorf("release-specific desired verdict leaked into general judge: %s", forbidden)
		}
		if strings.Contains(defaultSpotifyReviewPrompt, forbidden) {
			t.Errorf("release-specific desired verdict leaked into general writer: %s", forbidden)
		}
	}
}
