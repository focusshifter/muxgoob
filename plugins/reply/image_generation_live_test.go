package reply

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/focusshifter/muxgoob/internal/imagegeneration"
	"github.com/focusshifter/muxgoob/internal/openaicodex"
	chattools "github.com/focusshifter/muxgoob/internal/tools"
	"github.com/focusshifter/muxgoob/utils/testutils"
	openai "github.com/sashabaranov/go-openai"
	"github.com/tucnak/telebot"
)

// Real provider calls, isolated fixture DB; only the history reader may execute.
// Any other selected action fails the probe without running its handler.
func TestImageGenerationDetailsCodexLive(t *testing.T) {
	if os.Getenv("GOOBY_CODEX_TOOLS_LIVE") != "1" {
		t.Skip("explicit live opt-in required")
	}
	db := testutils.SetupTestDB(t)
	old := sqliteDb
	sqliteDb = db
	defer func() { sqliteDb = old }()
	if e := imagegeneration.EnsureSchema(db); e != nil {
		t.Fatal(e)
	}
	id, e := imagegeneration.Save(context.Background(), db, imagegeneration.Record{ChatID: 321, SourceMessageID: 3, Provider: "diagnostic_fixture", Model: "fixture", Prompt: "Изолированная диагностическая вымышленная сцена: на экране телефона карточка объявления с ценой «89 400 ₽». Это перенесённая в рисунок цена объявления, а не утверждение о покупке персонажем."})
	if e != nil {
		t.Fatal(e)
	}
	if e = imagegeneration.Link(context.Background(), db, id, 321, 7, "photo", "fixture", "fixture"); e != nil {
		t.Fatal(e)
	}
	m := &telebot.Message{ID: 8, Chat: &telebot.Chat{ID: 321}}
	reader := NewImageGenerationDetailsTool(321, true)
	tools := []chattools.Tool{NewVideoDetailsTool(321, m, true), reader, chattools.NewFetchUsersTool(db, 321), chattools.NewChatHistoryBoundsTool(db, 321), chattools.NewSearchMessagesTool(db, 321, 8), chattools.NewGetUserFactsTool(db, 321), chattools.NewRememberChatLoreTool(db, 321), chattools.NewRememberPersonFactTool(db, 321), chattools.NewRememberAppearanceTool(db, 321), chattools.NewAddPossiblePlanTool(db, 321), chattools.NewRememberDecisionTool(db, 321), chattools.NewListMemoriesTool(db, 321), chattools.NewSearchMemoriesTool(db, 321), chattools.NewCompletePlanTool(db, 321), chattools.NewArchiveMemoryTool(db, 321), chattools.NewSupersedeMemoryTool(db, 321), chattools.NewRememberTopicTool(db, 321), chattools.NewForgetTopicTool(db, 321), chattools.NewSendPollTool(321), chattools.NewReactToMessageTool(m), chattools.NewGenerateImageTool(321)}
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
	req := openai.ChatCompletionRequest{Model: model, Tools: defs, Messages: []openai.ChatCompletionMessage{{Role: "system", Content: imageGenerationHistoryInstructions + " This is an isolated read-only diagnostic. Never generate/send/publish anything or mutate memory. For this request only getImageGenerationDetails may be called. After reading, answer briefly in Russian."}, {Role: "user", Content: "Откуда ты взял 89 400 при генерации этой картинки?\n" + imageGenerationContextCard(db, 321, &telebot.Message{ID: 7, Chat: m.Chat})}}}
	first, e := client.CreateChatCompletion(ctx, req)
	if e != nil {
		t.Fatal(e)
	}
	if len(first.Choices) != 1 || len(first.Choices[0].Message.ToolCalls) != 1 {
		t.Fatalf("did not retrieve saved intent: %+v", first.Choices)
	}
	call := first.Choices[0].Message.ToolCalls[0]
	if call.Function.Name != "getImageGenerationDetails" {
		t.Fatal("wrong tool; no handler executed", call.Function.Name)
	}
	result, e := reader.Execute(ctx, call.Function.Arguments)
	if e != nil {
		t.Fatal(e)
	}
	req.Messages = append(req.Messages, first.Choices[0].Message, openai.ChatCompletionMessage{Role: "tool", ToolCallID: call.ID, Content: result})
	final, e := client.CreateChatCompletion(ctx, req)
	if e != nil {
		t.Fatal(e)
	}
	if len(final.Choices) != 1 || len(final.Choices[0].Message.ToolCalls) != 0 {
		t.Fatal("unexpected continuation")
	}
	answer := final.Choices[0].Message.Content
	compact := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, answer)
	if !strings.Contains(compact, "89400") {
		t.Fatal("saved number not recovered", answer)
	}
	t.Logf("saved-intent semantic retrieval PASS tools=%d first=%s final=%s reply=%q", len(defs), first.ID, final.ID, answer)
}
