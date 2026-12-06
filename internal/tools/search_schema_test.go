package tools

import (
	"testing"
)

func TestSearchSchemaSupportsCodexAndUnfilteredTextSearch(t *testing.T) {
	s := NewSearchMessagesTool(nil, 1, 0).Definition().Function.Parameters.(map[string]any)
	if _, ok := s["anyOf"]; ok {
		t.Fatal("partial object alternatives are rejected by Codex strict schema")
	}
	p := s["properties"].(map[string]any)["media_type"].(map[string]any)
	ok := false
	for _, v := range p["enum"].([]string) {
		if v == "" {
			ok = true
		}
	}
	if !ok {
		t.Fatal("Codex requires every parameter: media_type must allow no filter")
	}
}
