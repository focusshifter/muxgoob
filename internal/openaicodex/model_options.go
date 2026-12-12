package openaicodex

import (
	"fmt"
	"strings"
)

type codexReasoning struct {
	Effort string `json:"effort"`
}

func effectiveReasoningEffort(payload codexRequest) string {
	if payload.Reasoning == nil {
		return "default"
	}
	return payload.Reasoning.Effort
}

func isReasoningEffort(effort string) bool {
	switch effort {
	case "none", "minimal", "low", "medium", "high", "xhigh", "max":
		return true
	}
	return false
}

// NormalizeConfiguredModel preserves the configured token separately from the
// backend model and fallback model. Call ValidateConfiguredModelOptions before
// storing settings; request construction also rejects invalid options.
func NormalizeConfiguredModel(model string) NormalizedConfiguredModel {
	normalized, _ := parseConfiguredModelOptions(model)
	return normalized
}

// ValidateConfiguredModelOptions validates local Codex options, not model
// availability or model-specific effort support. Foreign provider IDs are opaque.
func ValidateConfiguredModelOptions(model string) error {
	_, err := parseConfiguredModelOptions(model)
	return err
}

func parseConfiguredModelOptions(model string) (NormalizedConfiguredModel, error) {
	normalized := normalizeLegacyConfiguredModel(model)
	normalized.RawModel = model
	raw := strings.TrimSpace(model)
	router := strings.TrimPrefix(raw, "openrouter/")
	native := strings.TrimPrefix(router, "openai/")
	if raw == "" || native == "" || (!strings.Contains(native, "/") && strings.TrimSpace(strings.SplitN(native, ":", 2)[0]) == "") {
		return normalized, fmt.Errorf("codex model is required")
	}
	// Only bare GPT IDs and OpenAI GPT IDs belong to this option grammar.
	// Retain the existing normalization behavior for all other routes.
	if strings.Contains(native, "/") || !strings.HasPrefix(native, "gpt-") {
		return normalized, nil
	}
	parts := strings.Split(native, ":")
	end := len(parts)
	effort := ""
	online := false
	for end > 1 {
		modifier := parts[end-1]
		if modifier == "online" {
			if online {
				return normalized, fmt.Errorf("duplicate codex :online modifier")
			}
			online = true
		} else if isReasoningEffort(modifier) {
			if effort != "" {
				return normalized, fmt.Errorf("duplicate or conflicting codex reasoning modifiers %q and %q", effort, modifier)
			}
			effort = modifier
		} else {
			// Native/unknown tags are part of the model ID, not local options.
			break
		}
		end--
	}
	normalized.Model = strings.Join(parts[:end], ":")
	normalized.UseCodex = true
	normalized.NativeWebSearch = online
	normalized.ReasoningEffort = effort
	normalized.OpenRouterModel = "openai/" + normalized.Model
	if online {
		normalized.OpenRouterModel += ":online"
	}
	return normalized, nil
}
