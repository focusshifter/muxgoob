package reply

import (
	"context"
	"strings"
	"testing"

	"github.com/focusshifter/muxgoob/internal/imagegeneration"
	"github.com/focusshifter/muxgoob/utils/testutils"
	"github.com/tucnak/telebot"
)

func TestGenerationCardIsCompactScopedAndSurvivesQuotedBudget(t *testing.T) {
	db := testutils.SetupTestDB(t)
	old := sqliteDb
	sqliteDb = db
	defer func() { sqliteDb = old }()
	if e := imagegeneration.EnsureSchema(db); e != nil {
		t.Fatal(e)
	}
	full := strings.Repeat("private original generation instructions 89 400 ₽ ", 700)
	id, e := imagegeneration.Save(context.Background(), db, imagegeneration.Record{ChatID: 11, SourceMessageID: 3, Prompt: full, Model: "fixture"})
	if e != nil {
		t.Fatal(e)
	}
	if e = imagegeneration.Link(context.Background(), db, id, 11, 7, "photo", "file", "unique"); e != nil {
		t.Fatal(e)
	}
	photo := &telebot.Message{ID: 7, Chat: &telebot.Chat{ID: 11}, Sender: &telebot.User{ID: 99, Username: "gooby_bot"}, Caption: strings.Repeat("длинная подпись ", 1000)}
	card := imageGenerationContextCard(db, 11, photo)
	if !strings.Contains(card, "getImageGenerationDetails(message_id=7)") || len([]rune(card)) > 300 || strings.Contains(card, "private original") {
		t.Fatal("not compact", card)
	}
	if imageGenerationContextCard(db, 12, photo) != "" {
		t.Fatal("cross-chat payload exposed card")
	}
	q := &telebot.Message{ID: 8, Chat: &telebot.Chat{ID: 11}, Sender: &telebot.User{ID: 3}, ReplyTo: photo, Text: "откуда цена?"}
	prefill := buildNoAssPrefill([]telebot.Message{*photo}, q.Text, "", "", 99, q, nil)
	if !strings.Contains(prefill, "getImageGenerationDetails(message_id=7)") {
		t.Fatal("retrieval ref discarded", prefill)
	}
	if strings.Contains(prefill, "private original generation instructions") {
		t.Fatal("full prompt polluted ordinary context")
	}
}
func TestGenerationDetailsRegisteredForReadOnlyArchiveAndComposer(t *testing.T) {
	admin := false
	for _, tool := range memoryAdminTools(nil, 11) {
		if tool.Definition().Function.Name == "getImageGenerationDetails" {
			admin = true
		}
	}
	if !admin {
		t.Fatal("archive reader missing")
	}
	if !strings.Contains(imagePromptComposerSystemMessage(""), "getImageGenerationDetails") {
		t.Fatal("composer lacks intent guidance")
	}
}
