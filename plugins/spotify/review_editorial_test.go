package spotify

import (
	"strings"
	"testing"
)

func TestReviewJudgeAllowsUnstatedArgumentAndChecksScoreCoherence(t *testing.T) {
	for _, rule := range []string{
		"A brief, blunt reaction can be a complete review",
		"rating must express the same evaluative verdict",
		"An author-chosen or frozen assessment rating does not excuse a verdict/score mismatch",
		"First-person taste and clearly figurative emotional language are not claims of first-hand listening",
		"Do not impose a musical doctrine of your own",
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
