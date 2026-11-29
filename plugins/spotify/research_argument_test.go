package spotify

import (
	"encoding/json"
	"strings"
	"testing"
)

// Synthetic incident-shaped dossiers, not claims about the release or fetched reviews.
func TestResearchArgumentRejectsVerdictOnlyIncident(t *testing.T) {
	for _, quote := range []string{"Final verdict: 3/10", "Polyphia BE NOT AFRAID album review: a detailed independent critical review of the complete release. Final verdict: 3/10"} {
		entry := map[string]any{"publication": "Incident critic", "url": "https://critic.example/be-not-afraid-review", "subject": "BE NOT AFRAID", "scope": "album", "coverage": "full_album_appraisal", "praise": "", "criticism": "The review gives a low overall assessment of the album.", "observation": quote, "evidence_quote": quote}
		for _, argument := range []any{nil, "The review gives a low overall assessment of the album, according to its final verdict and overall score."} {
			if argument != nil {
				entry["argument"] = argument
			}
			body, _ := json.Marshal(map[string]any{"sources": []any{entry}})
			resp := researchResponse{Content: string(body), Citations: []researchCitation{{URL: entry["url"].(string), Title: strings.TrimSuffix(quote, " Final verdict: 3/10")}}}
			got, _ := parseSpotifyResearch(resp, "album", []string{"BE NOT AFRAID"})
			if len(got.Sources) != 0 {
				t.Fatalf("score-only incident accepted as musical evidence: %+v", got)
			}
		}
	}
}

func TestResearchArgumentRejectsUnsupportedGenericJudgments(t *testing.T) {
	for _, judgment := range []string{"The album is bold and ambitious with a clear vision.", "The album is disappointing and has no clear vision."} {
		resp := criticismFixture("Without", "single")
		var body map[string]any
		_ = json.Unmarshal([]byte(resp.Content), &body)
		entry := body["sources"].([]any)[0].(map[string]any)
		entry["praise"], entry["criticism"], entry["evidence_quote"] = judgment, "", judgment
		delete(entry, "observation") // No musical observation exists in this source.
		for _, argument := range []any{nil, judgment} {
			entry["argument"] = argument
			data, _ := json.Marshal(body)
			resp.Content = string(data)
			got, _ := parseSpotifyResearch(resp, "single", []string{"Without"})
			if len(got.Sources) != 0 {
				t.Fatalf("generic judgment without reasons accepted: %+v", got)
			}
		}
	}
}

func TestResearchArgumentMalformedSiblingDoesNotEraseValid(t *testing.T) {
	good := criticismFixture("Without", "single")
	var body map[string]any
	_ = json.Unmarshal([]byte(good.Content), &body)
	valid := body["sources"].([]any)[0].(map[string]any)
	for _, malformed := range []string{
		`null`, `42`, `{"scope":"single","url":"https://critic.example/review","argument":42}`,
		strings.Replace(mustResearchJSON(t, valid), `"publication":"Example Critic"`, `"publication":[]`, 1),
		strings.Replace(mustResearchJSON(t, valid), `"publication":"Example Critic"`, `"unexpected":true,"publication":"Example Critic"`, 1),
	} {
		resp := good
		resp.Content = `{"sources":[` + mustResearchJSON(t, valid) + `,` + malformed + `]}`
		got, err := parseSpotifyResearch(resp, "single", []string{"Without"})
		if err != nil || len(got.Sources) != 1 {
			t.Fatalf("malformed sibling erased valid argument: %s: %+v %v", malformed, got, err)
		}
	}
}

func mustResearchJSON(t *testing.T, value any) string {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestResearchArgumentRequiredFieldsFailOnlyTheirSource(t *testing.T) {
	good := criticismFixture("Without", "single")
	var dossier spotifyResearch
	if err := json.Unmarshal([]byte(good.Content), &dossier); err != nil {
		t.Fatal(err)
	}
	valid := dossier.Sources[0]
	for _, key := range []string{"publication", "url", "subject", "scope", "coverage", "praise", "criticism", "argument", "observation", "evidence_quote"} {
		for _, malformed := range []string{"missing", "null", "wrong type"} {
			var entry map[string]any
			_ = json.Unmarshal([]byte(mustResearchJSON(t, valid)), &entry)
			switch malformed {
			case "missing":
				delete(entry, key)
			case "null":
				entry[key] = nil
			case "wrong type":
				entry[key] = 42
			}
			resp := good
			resp.Content = mustResearchJSON(t, map[string]any{"sources": []any{entry, valid}})
			got, err := parseSpotifyResearch(resp, "single", []string{"Without"})
			if err != nil || len(got.Sources) != 1 || got.Sources[0].Argument != valid.Argument {
				t.Fatalf("%s %s lost valid sibling: %+v %v", key, malformed, got, err)
			}
		}
	}
}

func TestResearchArgumentPreservesCompleteOpposingCases(t *testing.T) {
	positive := spotifyCriticism{Publication: "Synthetic supportive critic", URL: "https://critic.example/title-review", Subject: "Title", Scope: "album", Coverage: "full_album_appraisal", Praise: "The returning melody gives the changing instrumental parts a shared direction.", Argument: "The critic hears the melody recur through the changing instrumental parts; because each transformation leads back to that recognizable phrase, the busy arrangement supports a coherent song rather than replacing it.", EvidenceQuote: "The melody returns through the changing instrumental parts. Each transformation leads back to that recognizable phrase, so the busy arrangement supports a coherent song rather than replacing it."}
	positive.Observation = "The melody returns through the changing instrumental parts."
	negative := positive
	negative.Publication, negative.URL = "Synthetic dissenting critic", "https://other.example/title-review"
	negative.Praise, negative.Criticism = "", "The constantly replaced motifs prevent melodic development even when the production remains clear."
	negative.Argument = "The critic distinguishes compositional failure from production: the mix makes every part audible, but the motifs are replaced before they develop, so clarity exposes disconnected demonstrations instead of giving the songs a memorable trajectory."
	negative.EvidenceQuote = "The mix makes every part audible, but the motifs are replaced before they develop. " + strings.Repeat("A new phrase starts before the preceding phrase can develop into a returning melodic idea. ", 6) + "Clarity exposes disconnected demonstrations instead of giving the songs a memorable trajectory."
	negative.Observation = "The mix makes every part audible, but the motifs are replaced before they develop."
	resp := researchResponse{Content: mustResearchJSON(t, spotifyResearch{Sources: []spotifyCriticism{positive, negative}}), Citations: []researchCitation{{URL: positive.URL, Content: positive.EvidenceQuote}, {URL: negative.URL, Content: negative.EvidenceQuote}}}
	got, err := parseSpotifyResearch(resp, "album", []string{"Title"})
	if err != nil || len(got.Sources) != 2 {
		t.Fatalf("lost complete cases: %+v %v", got, err)
	}
	for i, want := range []spotifyCriticism{positive, negative} {
		source := got.Sources[i]
		if source.Argument != want.Argument || source.EvidenceQuote != want.EvidenceQuote || source.Praise != want.Praise || source.Criticism != want.Criticism || source.URL != want.URL || source.Scope != want.Scope {
			t.Fatalf("argument, polarity, scope or attribution changed: %+v", source)
		}
		if !strings.Contains(got.render(), want.Argument) {
			t.Fatal("render dropped argument")
		}
	}
	// Quote provenance cannot be evaded by placing a bare URL before an excerpt.
	resp.Citations = []researchCitation{{URL: positive.URL}, {URL: positive.URL, Content: "A different passage that does not contain the supplied quotation."}}
	got, _ = parseSpotifyResearch(resp, "album", []string{"Title"})
	if len(got.Sources) != 0 {
		t.Fatal("bare URL bypassed excerpt mismatch")
	}
}

func TestResearchArgumentBoundsAndScopeConflict(t *testing.T) {
	fixture := criticismFixture("Title", "album")
	var dossier spotifyResearch
	_ = json.Unmarshal([]byte(fixture.Content), &dossier)
	valid := dossier.Sources[0]
	for _, field := range []string{"argument", "evidence_quote"} {
		for _, excessive := range []bool{false, true} {
			entry := valid
			max := 2400
			if field == "evidence_quote" {
				max = 1600
			}
			text := strings.Repeat("Words carry observations and explain their significance. ", 50)[:max]
			if excessive {
				text += "x"
			}
			if field == "argument" {
				entry.Argument = text
			} else {
				entry.EvidenceQuote = text
				entry.Observation = "Words carry observations and explain their significance."
			}
			resp := fixture
			resp.Content = mustResearchJSON(t, spotifyResearch{Sources: []spotifyCriticism{entry}})
			got, _ := parseSpotifyResearch(resp, "album", []string{"Title"})
			if (len(got.Sources) == 1) == excessive {
				t.Fatalf("%s excessive=%v: %+v", field, excessive, got)
			}
		}
	}
	// Wrong argument type still declares the URL's conflicting single scope.
	conflict := map[string]any{"scope": "single", "url": valid.URL, "argument": 42}
	resp := fixture
	resp.Content = mustResearchJSON(t, map[string]any{"sources": []any{valid, conflict}})
	got, _ := parseSpotifyResearch(resp, "album", []string{"Title"})
	if got.hasAlbumEvidence() {
		t.Fatal("malformed single sibling erased URL scope conflict")
	}
}

func TestResearchArgumentMayBeTheRichSourceQuote(t *testing.T) {
	fixture := criticismFixture("Title", "album")
	var dossier spotifyResearch
	if err := json.Unmarshal([]byte(fixture.Content), &dossier); err != nil {
		t.Fatal(err)
	}
	source := &dossier.Sources[0]
	source.Praise = ""
	source.Observation = "The motifs are replaced before they can develop"
	source.Argument = "The motifs are replaced before they can develop, so each section erases the preceding phrase instead of building a recurring melody; the clear mix only makes this lack of songwriting continuity easier to hear."
	source.Criticism, source.EvidenceQuote = source.Argument, source.Argument
	fixture.Content = mustResearchJSON(t, dossier)
	fixture.Citations[0].Content = source.EvidenceQuote
	got, err := parseSpotifyResearch(fixture, "album", []string{"Title"})
	if err != nil || len(got.Sources) != 1 || got.Sources[0].Argument != source.Argument || got.Sources[0].EvidenceQuote != source.Argument {
		t.Fatalf("rich identical source argument was rejected or distorted: %+v %v", got, err)
	}
	// A made-up observation cannot be used to legitimize a source quotation.
	dossier.Sources[0].Observation = "The rhythm shifts between uneven meters to break up each verse"
	fixture.Content = mustResearchJSON(t, dossier)
	got, _ = parseSpotifyResearch(fixture, "album", []string{"Title"})
	if len(got.Sources) != 0 {
		t.Fatal("observation not contained in source excerpt was accepted")
	}
}

func TestResearchAcceptsAnyMatchingExcerptFromSameSource(t *testing.T) {
	resp := criticismFixture("Without", "single")
	var dossier spotifyResearch
	if err := json.Unmarshal([]byte(resp.Content), &dossier); err != nil {
		t.Fatal(err)
	}
	s := dossier.Sources[0]
	for _, reverse := range []bool{false, true} {
		resp.Citations = []researchCitation{{URL: s.URL, Content: s.EvidenceQuote}, {URL: s.URL, Content: "Another passage from the same article discusses a different musical detail."}, {URL: s.URL}}
		if reverse {
			resp.Citations[0], resp.Citations[1] = resp.Citations[1], resp.Citations[0]
		}
		got, err := parseSpotifyResearch(resp, "single", []string{"Without"})
		if err != nil || len(got.Sources) != 1 {
			t.Fatalf("matching passage lost (reverse=%t): %+v %v", reverse, got, err)
		}
	}
	resp.Citations = []researchCitation{{URL: s.URL}, {URL: s.URL, Content: "This available excerpt does not contain the claimed quotation."}}
	if got, _ := parseSpotifyResearch(resp, "single", []string{"Without"}); len(got.Sources) != 0 {
		t.Fatal("bare URL membership bypassed an unmatched available excerpt")
	}
}

func TestResearchAcceptsConciseObservationWithCausalArgument(t *testing.T) {
	resp := criticismFixture("Without", "single")
	var dossier spotifyResearch
	if err := json.Unmarshal([]byte(resp.Content), &dossier); err != nil {
		t.Fatal(err)
	}
	s := &dossier.Sources[0]
	s.Observation = "Drums overpower vocals"
	s.EvidenceQuote = "Drums overpower vocals, so the lyrics become unintelligible and the chorus loses its emotional center."
	s.Praise = ""
	s.Criticism, s.Argument = s.EvidenceQuote, s.EvidenceQuote
	data, _ := json.Marshal(dossier)
	resp.Content = string(data)
	resp.Citations = []researchCitation{{URL: s.URL, Content: s.EvidenceQuote}}
	if got, err := parseSpotifyResearch(resp, "single", []string{"Without"}); err != nil || len(got.Sources) != 1 {
		t.Fatalf("concise sourced musical argument lost: %+v %v", got, err)
	}
}

func TestResearchArgumentPromptContract(t *testing.T) {
	query := buildSpotifyGroundingQuery("album", "Artist", "Title", "2026")
	for _, want := range []string{`"argument":`, `"observation":`, "WHY", "SONGWRITING critique independently of production", "Source scores are not musical evidence", "leave the absent polarity empty", "never fabricate details", "Do not claim independent listening", "up to 1600 bytes"} {
		if !strings.Contains(query, want) {
			t.Fatalf("missing argument safeguard %q", want)
		}
	}
	for _, forbidden := range []string{"Polyphia", "BE NOT AFRAID", "4/10", "4 / 10", "rating cap"} {
		if strings.Contains(query, forbidden) {
			t.Fatalf("editorial target leaked into research: %s", forbidden)
		}
	}
}
