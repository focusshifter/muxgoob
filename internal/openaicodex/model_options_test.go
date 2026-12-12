package openaicodex

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	openai "github.com/sashabaranov/go-openai"
)

func TestReasoningModelOptions(t *testing.T) {
	for _, effort := range []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"} {
		for _, suffix := range []string{":" + effort, ":" + effort + ":online", ":online:" + effort} {
			token := "openai/gpt-6.3-astra" + suffix
			t.Run(token, func(t *testing.T) {
				if err := ValidateConfiguredModelOptions(token); err != nil {
					t.Fatal(err)
				}
				info := NormalizeConfiguredModel(token)
				online := strings.Contains(suffix, ":online")
				router := "openai/gpt-6.3-astra"
				if online {
					router += ":online"
				}
				if info.RawModel != token || info.Model != "gpt-6.3-astra" || !info.UseCodex || info.ReasoningEffort != effort || info.NativeWebSearch != online || info.OpenRouterModel != router {
					t.Fatalf("unexpected normalization: %+v", info)
				}
				payload, err := NewClient().buildRequest(openai.ChatCompletionRequest{Model: token})
				if err != nil {
					t.Fatal(err)
				}
				if payload.Reasoning == nil || payload.Reasoning.Effort != effort {
					t.Fatalf("reasoning: %+v", payload.Reasoning)
				}
				wire, err := json.Marshal(payload)
				if err != nil {
					t.Fatal(err)
				}
				var got map[string]any
				if err := json.Unmarshal(wire, &got); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(got["reasoning"], map[string]any{"effort": effort}) {
					t.Fatalf("wire reasoning: %s", wire)
				}
				if len(payload.Tools) != map[bool]int{false: 0, true: 1}[online] {
					t.Fatalf("tools: %+v", payload.Tools)
				}
			})
		}
	}
}

func TestReasoningDefaultAndExplicit(t *testing.T) {
	for _, token := range []string{"gpt-6.3-astra", "openai/gpt-6.3-astra:online"} {
		for _, effort := range []string{"", "none", "medium", "max"} {
			payload, err := NewClient().buildRequest(openai.ChatCompletionRequest{Model: token, ReasoningEffort: effort})
			if err != nil {
				t.Fatal(err)
			}
			wire, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			if effort == "" {
				if payload.Reasoning != nil || bytes.Contains(wire, []byte(`"reasoning"`)) {
					t.Fatalf("default must omit reasoning: %s", wire)
				}
			} else if payload.Reasoning == nil || payload.Reasoning.Effort != effort {
				t.Fatalf("explicit effort lost: %s", wire)
			}
		}
	}
	if _, err := NewClient().buildRequest(openai.ChatCompletionRequest{Model: "gpt-6.3-astra:medium", ReasoningEffort: "medium"}); err != nil {
		t.Fatal(err)
	}
}

func TestReasoningInvalidOptionsFailBeforeNetworkOrFallback(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++; w.WriteHeader(500) }))
	defer server.Close()
	fallback := &fallbackClientStub{}
	client := NewClient(WithBaseURL(server.URL), WithCodexHome(t.TempDir()), WithFallbackClient(fallback))
	invalid := []openai.ChatCompletionRequest{
		{Model: "gpt-6.3-astra:medium:medium"},
		{Model: "gpt-6.3-astra:medium:high"},
		{Model: "gpt-6.3-astra:online:online"},
		{Model: "gpt-6.3-astra:online:medium:online"},
		{Model: "gpt-6.3-astra:medium:online:high"},
		{Model: "gpt-6.3-astra:medium", ReasoningEffort: "high"},
		{Model: "gpt-6.3-astra", ReasoningEffort: "bogus"},
		{Model: ""}, {Model: " "}, {Model: "openai/"}, {Model: "openrouter/openai/"},
		{Model: ":medium:online"}, {Model: "openai/:online:medium"},
	}
	for _, req := range invalid {
		if req.ReasoningEffort == "" && ValidateConfiguredModelOptions(req.Model) == nil {
			t.Errorf("validator accepted %q", req.Model)
		}
		if _, err := client.CreateChatCompletion(context.Background(), req); err == nil {
			t.Errorf("accepted %+v", req)
		}
		if _, _, err := client.CreateCitedChatCompletion(context.Background(), req); err == nil {
			t.Errorf("cited accepted %+v", req)
		}
	}
	if calls != 0 || len(fallback.requests) != 0 {
		t.Fatalf("network=%d fallback=%d", calls, len(fallback.requests))
	}
}

func TestReasoningOpaqueTagsAndForeignRoutes(t *testing.T) {
	for _, token := range []string{"google/gemini:medium:online", "anthropic/claude:high:high", "openrouter/google/gemini:online:medium", "orcarouter/auto:medium", "openai/o3:medium"} {
		if err := ValidateConfiguredModelOptions(token); err != nil {
			t.Fatal(err)
		}
		got := NormalizeConfiguredModel(token)
		old := normalizeLegacyConfiguredModel(token)
		if !reflect.DeepEqual(got, old) {
			t.Fatalf("foreign behavior changed: got %+v want %+v", got, old)
		}
	}
	for _, tag := range []string{"free", "thinking", "unknown", "Medium", ""} {
		token := "openai/gpt-6.3-astra:" + tag
		got := NormalizeConfiguredModel(token)
		if got.Model != "gpt-6.3-astra:"+tag || got.ReasoningEffort != "" {
			t.Fatalf("opaque tag lost: %+v", got)
		}
		got = NormalizeConfiguredModel(token + ":online:medium")
		if got.Model != "gpt-6.3-astra:"+tag || got.ReasoningEffort != "medium" || !got.NativeWebSearch || got.OpenRouterModel != token+":online" {
			t.Fatalf("opaque base tag lost: %+v", got)
		}
	}
	token := "  openrouter/openai/gpt-6.3-astra:medium:online  "
	if NormalizeConfiguredModel(token).RawModel != token {
		t.Fatal("original configured token lost")
	}
	// Unknown trailing tags stop the local modifier chain; do not rewrite native IDs.
	got := NormalizeConfiguredModel("openai/gpt-6.3-astra:medium:thinking")
	if got.Model != "gpt-6.3-astra:medium:thinking" || got.ReasoningEffort != "" {
		t.Fatalf("unknown tail reinterpreted: %+v", got)
	}
}

func TestReasoningFallbackPreservesRequest(t *testing.T) {
	for _, token := range []string{"gpt-6.3-astra:medium:online", "openai/gpt-6.3-astra:online:medium", "openrouter/openai/gpt-6.3-astra:medium:online"} {
		request := reasoningContinuationRequest(token)
		want := request
		want.Model = "openai/gpt-6.3-astra:online"
		want.ReasoningEffort = "medium"
		if got := fallbackRequest(request); !reflect.DeepEqual(got, want) {
			t.Fatalf("fallback mismatch: %+v", got)
		}
		if request.Model != token || request.ReasoningEffort != "" {
			t.Fatal("original request mutated")
		}
		fallback := &fallbackClientStub{}
		client := NewClient(WithCodexHome(t.TempDir()), WithFallbackClient(fallback))
		if _, err := client.CreateChatCompletion(context.Background(), request); err != nil {
			t.Fatal(err)
		}
		if len(fallback.requests) != 1 || !reflect.DeepEqual(fallback.requests[0], want) {
			t.Fatalf("fallback requests: %+v", fallback.requests)
		}
	}
	explicit := openai.ChatCompletionRequest{Model: "gpt-6.3-astra:online", ReasoningEffort: "low"}
	if got := fallbackRequest(explicit); got.ReasoningEffort != "low" || got.Model != "openai/gpt-6.3-astra:online" {
		t.Fatalf("explicit fallback: %+v", got)
	}
}

func reasoningContinuationRequest(token string) openai.ChatCompletionRequest {
	return openai.ChatCompletionRequest{Model: token, Messages: []openai.ChatCompletionMessage{
		{Role: "user", Content: "check"},
		{Role: "assistant", ToolCalls: []openai.ToolCall{{ID: "call1", Type: openai.ToolTypeFunction, Function: openai.FunctionCall{Name: "check", Arguments: "{}"}}}},
		{Role: "tool", ToolCallID: "call1", Content: "result"},
	}, Tools: []openai.Tool{
		{Type: openai.ToolTypeFunction, Function: &openai.FunctionDefinition{Name: "check", Parameters: map[string]any{"type": "object", "properties": map[string]any{}}}},
		{Type: openai.ToolTypeFunction, Function: &openai.FunctionDefinition{Name: "other", Parameters: map[string]any{"type": "object", "properties": map[string]any{}}}},
	}}
}

// This local protocol fixture verifies serialization, not live model availability.
func TestReasoningContinuationAndCitedWire(t *testing.T) {
	var got map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"test\"}}\n\n")
		io.WriteString(w, "data: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"ok\"}]}}\n\n")
		io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"test\",\"status\":\"completed\"}}\n\n")
	}))
	defer server.Close()
	home := t.TempDir()
	writeAuthFile(t, home, "test-token")
	client := NewClient(WithBaseURL(server.URL), WithCodexHome(home))
	var logs bytes.Buffer
	oldWriter := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(oldWriter)
	for _, cited := range []bool{false, true} {
		request := reasoningContinuationRequest("openai/gpt-6.3-astra:medium:online")
		if cited {
			if _, _, err := client.CreateCitedChatCompletion(context.Background(), request); err != nil {
				t.Fatal(err)
			}
		} else if _, err := client.CreateChatCompletion(context.Background(), request); err != nil {
			t.Fatal(err)
		}
		if got["model"] != "gpt-6.3-astra" || !reflect.DeepEqual(got["reasoning"], map[string]any{"effort": "medium"}) {
			t.Fatalf("wire: %+v", got)
		}
		tools := got["tools"].([]any)
		if len(tools) != 3 || tools[2].(map[string]any)["type"] != "web_search" {
			t.Fatalf("full tools lost: %+v", tools)
		}
		inputs := got["input"].([]any)
		if len(inputs) != 3 || inputs[1].(map[string]any)["type"] != "function_call" || inputs[2].(map[string]any)["type"] != "function_call_output" {
			t.Fatalf("continuation lost: %+v", inputs)
		}
		if cited && !reflect.DeepEqual(got["include"], []any{"web_search_call.action.sources"}) {
			t.Fatalf("citation include lost: %+v", got)
		}
	}
	if !strings.Contains(logs.String(), "configured_model=openai/gpt-6.3-astra:medium:online payload_model=gpt-6.3-astra reasoning_effort=medium") {
		t.Fatalf("effort missing from logs: %s", logs.String())
	}
}
