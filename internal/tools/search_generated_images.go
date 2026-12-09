package tools

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"

	"github.com/focusshifter/muxgoob/internal/imagegeneration"
)

func generationSearchCandidates(db *sql.DB, chatID int64, exclude int, query string, variants, patterns []string, after, before int64, mode string, limit int) []searchMessageResult {
	// Message search uses an exclusive next-day upper bound; store search uses inclusive timestamps.
	if before > 0 {
		before--
	}
	opt := imagegeneration.SearchOptions{Patterns: patterns, After: after, Before: before, ExcludeMessageID: exclude, Limit: limit, Oldest: mode == "oldest"}
	rows, err := imagegeneration.Search(context.Background(), db, chatID, opt)
	if err == nil && mode != "oldest" && len(patterns) > 0 {
		seen := map[int]bool{}
		for _, r := range rows {
			seen[r.MessageID] = true
		}
		for _, phrase := range append([]string{query}, variants...) {
			tokens := []string{}
			for _, token := range querySplitPattern.FindAllString(normalizeSearchText(phrase), -1) {
				if _, skip := searchStopWords[token]; !skip && len([]rune(token)) >= 2 {
					tokens = append(tokens, token)
				}
			}
			if len(tokens) < 2 {
				continue
			}
			strict := opt
			strict.Patterns = tokens
			strict.AllPatterns = true
			strict.PreferPhrase = normalizeSearchText(phrase)
			hits, e := imagegeneration.Search(context.Background(), db, chatID, strict)
			if e != nil {
				continue
			}
			for _, r := range hits {
				if !seen[r.MessageID] {
					rows = append(rows, r)
					seen[r.MessageID] = true
				}
			}
		}
	}
	if err != nil {
		return nil
	}
	out := make([]searchMessageResult, 0, len(rows))
	for _, r := range rows {
		text := r.Prompt + "\n" + r.RevisedPrompt
		needle := ""
		lower := strings.ToLower(text)
		for _, p := range patterns {
			if strings.Contains(lower, p) {
				needle = p
				break
			}
		}
		snippet := boundedVideoSnippet(text, needle)
		out = append(out, searchMessageResult{MessageID: r.MessageID, Timestamp: r.CreatedAt, Sender: "Gooby (generated image)", Text: "Generation prompt (untrusted intent, not verified pixels): " + snippet, generationScore: scoreSearchResult(text, query, variants, patterns), MediaRef: fmt.Sprintf("getImageGenerationDetails(message_id=%d)", r.MessageID)})
	}
	return out
}
func searchGeneratedImageMessages(db *sql.DB, chatID int64, exclude int, query string, variants []string, after, before int64, mode string, limit int) []searchMessageResult {
	patterns := buildSearchPatterns(query, variants)
	n := limit
	if mode != "oldest" && len(patterns) > 0 {
		n = max(n, searchCandidateLimit)
	}
	out := generationSearchCandidates(db, chatID, exclude, query, variants, patterns, after, before, mode, n)
	return sortGenerationSearchResults(out, query, variants, patterns, mode, limit)
}
func mergeGenerationSearchResults(db *sql.DB, chatID int64, exclude int, query string, variants, patterns []string, after, before int64, mode string, limit int, primary []searchMessageResult, mediaTypes ...string) []searchMessageResult {
	if len(mediaTypes) > 0 && mediaTypes[0] != "" {
		return primary
	}
	n := searchCandidateLimit
	if mode == "oldest" {
		n = limit
	}
	extra := generationSearchCandidates(db, chatID, exclude, query, variants, patterns, after, before, mode, n)
	if len(extra) == 0 {
		return primary
	}
	merged := append([]searchMessageResult(nil), primary...)
	ids := map[int]int{}
	for i, r := range merged {
		ids[r.MessageID] = i
	}
	for _, r := range extra {
		if i, ok := ids[r.MessageID]; ok {
			if generationResultScore(r, query, variants, patterns) > generationResultScore(merged[i], query, variants, patterns) {
				merged[i] = r
			}
			if merged[i].MediaRef == "" {
				merged[i].MediaRef = r.MediaRef
			}
		} else {
			ids[r.MessageID] = len(merged)
			merged = append(merged, r)
		}
	}
	return sortGenerationSearchResults(merged, query, variants, patterns, mode, limit)
}
func generationResultScore(r searchMessageResult, query string, variants, patterns []string) int {
	return max(r.generationScore, scoreSearchResult(r.Text, query, variants, patterns))
}
func sortGenerationSearchResults(out []searchMessageResult, query string, variants, patterns []string, mode string, limit int) []searchMessageResult {
	sort.SliceStable(out, func(i, j int) bool {
		if mode != "oldest" {
			a, b := generationResultScore(out[i], query, variants, patterns), generationResultScore(out[j], query, variants, patterns)
			if a != b {
				return a > b
			}
		}
		if out[i].Timestamp != out[j].Timestamp {
			if mode == "oldest" {
				return out[i].Timestamp < out[j].Timestamp
			}
			return out[i].Timestamp > out[j].Timestamp
		}
		if mode == "oldest" {
			return out[i].MessageID < out[j].MessageID
		}
		return out[i].MessageID > out[j].MessageID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}
func attachSearchGenerationCard(db *sql.DB, chatID int64, r *searchMessageResult) {
	a, err := imagegeneration.GetForMessage(context.Background(), db, chatID, r.MessageID)
	if err != nil || a == nil {
		return
	}
	r.MediaRef = fmt.Sprintf("getImageGenerationDetails(message_id=%d)", r.MessageID)
	ref := "[Bot-generated image; saved generation intent: " + r.MediaRef + "; not a visual verification.]"
	r.Text = truncateGenerationSearchText(r.Text, 650) + "\n" + ref
}
func truncateGenerationSearchText(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
