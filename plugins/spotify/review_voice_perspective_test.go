package spotify

import (
	"strings"
	"testing"
)

// Prompt regression, not an output filter: first-person writing remains valid.
// Actual conversational perspective also needs real unpublished voice probes.
func TestReactionPerspectiveIsNotCopiedFromPrivateFeeling(t *testing.T) {
	for _, want := range []string{"Не копируй оттуда грамматическое лицо", "Первое лицо допустимо", "ни механической замены всех «я» на «ты»"} {
		if !strings.Contains(defaultSpotifyReactionPrompt, want) {
			t.Errorf("reaction default lost perspective freedom: %q", want)
		}
	}
	if !strings.Contains(defaultSpotifyAssessmentPrompt, "not an outline or ready-made first-person sentences for the speaker to copy") {
		t.Error("private feeling again supplies ready-made first-person public prose")
	}
}
