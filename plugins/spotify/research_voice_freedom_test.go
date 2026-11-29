package spotify

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestResearchRenderingDoesNotAssignAnEssay(t *testing.T) {
	r := spotifyResearch{Sources: []spotifyCriticism{{Publication: "Example", URL: "https://example.com/review", Argument: "A musical argument remains available."}}}
	rendered := r.render()
	index := strings.Index(rendered, "{\"sources\"")
	if index < 0 {
		t.Fatal("missing intact research JSON")
	}
	header := rendered[:index]
	for _, forbidden := range []string{"Preserve the actual arguments", "why they support each judgment", "rather than averaging them into consensus or reducing them"} {
		if strings.Contains(header, forbidden) {
			t.Fatalf("background prescribes an essay: %q", forbidden)
		}
	}
	for _, required := range []string{"not a writing checklist", "URL provenance", "one editorial voice"} {
		if !strings.Contains(header, required) {
			t.Fatalf("missing background boundary %q", required)
		}
	}
	var decoded spotifyResearch
	if err := json.Unmarshal([]byte(rendered[index:]), &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.Sources) != 1 || decoded.Sources[0].Argument != r.Sources[0].Argument {
		t.Fatal("source arguments were altered rather than freed from an output requirement")
	}
}
