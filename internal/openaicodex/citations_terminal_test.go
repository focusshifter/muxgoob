package openaicodex

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	openai "github.com/sashabaranov/go-openai"
)

func TestCitedResearchRequiresSuccessfulTerminalEvent(t *testing.T) {
	prefix := strings.Split(nativeCitationStream, `data: {"type":"response.completed"`)[0]
	for name, terminal := range map[string]string{
		"failed":                       `{"type":"response.failed","response":{"status":"failed","error":{"message":"private upstream details"}}}`,
		"incomplete":                   `{"type":"response.incomplete","response":{"status":"incomplete"}}`,
		"missing":                      "",
		"completed with failed status": `{"type":"response.completed","response":{"status":"failed"}}`,
		"completed with error":         `{"type":"response.completed","response":{"status":"completed","error":{"message":"private upstream details"}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			writeAuthFile(t, home, "test-token")
			stream := prefix
			if terminal != "" {
				stream += "data: " + terminal + "\n\n"
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, stream) }))
			defer server.Close()
			client := NewClient(WithCodexHome(home), WithBaseURL(server.URL))
			response, citations, err := client.CreateCitedChatCompletion(context.Background(), openai.ChatCompletionRequest{Model: "gpt-6.1-sol:online"})
			if err == nil || len(citations) != 0 || len(response.Choices) != 0 {
				t.Fatalf("unsuccessful terminal accepted: response=%+v citations=%v err=%v", response, citations, err)
			}
			if strings.Contains(err.Error(), "private upstream details") {
				t.Fatal("upstream details leaked through cited error")
			}
		})
	}
}
