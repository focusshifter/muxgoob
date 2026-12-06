package openaicodex

import (
	"strings"
	"testing"
)

func TestSSEErrorBeforeCreatedPreservesBackendReason(t *testing.T) {
	_, err := parseSSE(strings.NewReader("event: error\ndata: {\"type\":\"error\",\"error\":{\"message\":\"Invalid schema for function 'searchMessages': additionalProperties must be false\"}}\n\n"))
	if err == nil || !strings.Contains(err.Error(), "Invalid schema for function 'searchMessages'") {
		t.Fatalf("backend error hidden: %v", err)
	}
}
