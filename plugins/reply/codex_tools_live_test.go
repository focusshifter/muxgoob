package reply

import (
	"context"
	"github.com/focusshifter/muxgoob/internal/openaicodex"
	chattools "github.com/focusshifter/muxgoob/internal/tools"
	"github.com/focusshifter/muxgoob/utils/testutils"
	openai "github.com/sashabaranov/go-openai"
	"github.com/tucnak/telebot"
	"os"
	"testing"
	"time"
)

// Exercises real Codex function-schema acceptance and continuation, but only a
// read-only history-bounds tool against an empty isolated DB is ever executed.
// No Telegram client, real chat data, publication, images or fallback is used.
func TestCodexFullReplyToolsLive(t *testing.T) {
	if os.Getenv("GOOBY_CODEX_TOOLS_LIVE") != "1" {
		t.Skip("explicit live opt-in required")
	}
	db := testutils.SetupTestDB(t)
	if _, err := db.Exec(`CREATE TABLE messages(chat_id INTEGER,unixtime INTEGER)`); err != nil {
		t.Fatal(err)
	}
	m := &telebot.Message{ID: 1, Chat: &telebot.Chat{ID: 321}}
	bounds := chattools.NewChatHistoryBoundsTool(db, 321)
	tools := []chattools.Tool{NewVideoDetailsTool(321, m, true), NewImageGenerationDetailsTool(321, true), chattools.NewFetchUsersTool(db, 321), bounds, chattools.NewSearchMessagesTool(db, 321, 1), chattools.NewGetUserFactsTool(db, 321), chattools.NewRememberChatLoreTool(db, 321), chattools.NewRememberPersonFactTool(db, 321), chattools.NewRememberAppearanceTool(db, 321), chattools.NewAddPossiblePlanTool(db, 321), chattools.NewRememberDecisionTool(db, 321), chattools.NewListMemoriesTool(db, 321), chattools.NewSearchMemoriesTool(db, 321), chattools.NewCompletePlanTool(db, 321), chattools.NewArchiveMemoryTool(db, 321), chattools.NewSupersedeMemoryTool(db, 321), chattools.NewRememberTopicTool(db, 321), chattools.NewForgetTopicTool(db, 321), chattools.NewSendPollTool(321), chattools.NewReactToMessageTool(m), chattools.NewGenerateImageTool(321)}
	defs := chattools.NewRegistry(tools...).Definitions()
	if len(defs) != 21 {
		t.Fatal(len(defs))
	}
	model := os.Getenv("GOOBY_CODEX_TOOLS_MODEL")
	if model == "" {
		model = "openai/gpt-6.2-sol"
	}
	ctx, cancel := context.WithTimeout(openaicodex.WithoutFallback(context.Background()), 60*time.Second)
	defer cancel()
	client := openaicodex.NewClient()
	req := openai.ChatCompletionRequest{Model: model, Tools: defs, ToolChoice: openai.ToolChoice{Type: openai.ToolTypeFunction, Function: openai.ToolFunction{Name: "getChatHistoryBounds"}}, Messages: []openai.ChatCompletionMessage{{Role: "system", Content: "This is an isolated diagnostic. Call getChatHistoryBounds once, then answer exactly OK. Do not call any other tools."}, {Role: "user", Content: "Check the history bounds of the empty diagnostic database."}}}
	first, err := client.CreateChatCompletion(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Choices) != 1 || len(first.Choices[0].Message.ToolCalls) != 1 {
		t.Fatal("missing initial tool call")
	}
	call := first.Choices[0].Message.ToolCalls[0]
	if call.Function.Name != "getChatHistoryBounds" {
		t.Fatal("unexpected tool", call.Function.Name)
	}
	result, err := bounds.Execute(ctx, call.Function.Arguments)
	if err != nil {
		t.Fatal(err)
	}
	req.Messages = append(req.Messages, first.Choices[0].Message, openai.ChatCompletionMessage{Role: "tool", ToolCallID: call.ID, Content: result})
	req.ToolChoice = nil
	final, err := client.CreateChatCompletion(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(final.Choices) != 1 || final.Choices[0].Message.Content != "OK" {
		t.Fatalf("unexpected final completion: %+v", final.Choices)
	}
	t.Logf("native continuation PASS model=%s tools=%d first=%s final=%s reply=%q", model, len(defs), first.ID, final.ID, final.Choices[0].Message.Content)
}
