package tools

import (
	"context"
	openai "github.com/sashabaranov/go-openai"
	"testing"
)

type admissionClient func(context.Context, openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error)

func (f admissionClient) CreateChatCompletion(c context.Context, r openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
	return f(c, r)
}

type admissionTool struct {
	calls *int
	run   func()
}

func (t admissionTool) Definition() openai.Tool {
	return openai.Tool{Type: openai.ToolTypeFunction, Function: &openai.FunctionDefinition{Name: "lookup"}}
}
func (t admissionTool) Execute(context.Context, string) (string, error) {
	*t.calls++
	if t.run != nil {
		t.run()
	}
	return "data", nil
}
func TestRunLoopRechecksAdmissionBeforeToolsAndEveryCompletion(t *testing.T) {
	for _, when := range []string{"response", "tool"} {
		t.Run(when, func(t *testing.T) {
			allowed := true
			modelCalls, toolCalls := 0, 0
			ctx := WithAdmission(context.Background(), func(context.Context) bool { return allowed })
			tool := admissionTool{calls: &toolCalls}
			if when == "tool" {
				tool.run = func() { allowed = false }
			}
			client := admissionClient(func(context.Context, openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
				modelCalls++
				if when == "response" {
					allowed = false
				}
				return openai.ChatCompletionResponse{Choices: []openai.ChatCompletionChoice{{FinishReason: openai.FinishReasonToolCalls, Message: openai.ChatCompletionMessage{ToolCalls: []openai.ToolCall{{ID: "id", Type: openai.ToolTypeFunction, Function: openai.FunctionCall{Name: "lookup", Arguments: "{}"}}}}}}}, nil
			})
			if _, e := RunLoop(ctx, client, openai.ChatCompletionRequest{}, NewRegistry(tool), 3); e == nil {
				t.Fatal("revoked workflow continued")
			}
			wantTools := 0
			if when == "tool" {
				wantTools = 1
			}
			if modelCalls != 1 || toolCalls != wantTools {
				t.Fatal("unauthorized continuation", modelCalls, toolCalls)
			}
		})
	}
}
