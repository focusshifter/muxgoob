package admin

import (
	"github.com/focusshifter/muxgoob/database"
	"github.com/focusshifter/muxgoob/registry"
	"github.com/focusshifter/muxgoob/utils/testutils"
	"github.com/tucnak/telebot"
	"strings"
	"testing"
)

func TestInlineReasoningModelCommandPreservesTokenAndScope(t *testing.T) {
	old := database.DB
	db := testutils.SetupTestDB(t)
	database.DB = db
	defer func() { database.DB = old }()
	if e := registry.EnsurePluginSettingsTable(); e != nil {
		t.Fatal(e)
	}
	mock := &testutils.MockBotWrapper{}
	registry.SetTestBot(mock)
	p := &AdminPlugin{}
	chat := int64(-100)
	run := func(text string) {
		t.Helper()
		mock.SendCalled = false
		mock.SendWhat = nil
		p.handleAiCommands(&telebot.Message{Text: text, Chat: &telebot.Chat{ID: 686563, Type: telebot.ChatPrivate}})
		if !mock.SendCalled {
			t.Fatal("no command response", text)
		}
	}
	token := "openai/gpt-6.3-astra:medium:online"
	run("!ai model " + token)
	if got := registry.GetAiModel(nil); got != token {
		t.Fatal("global token changed", got)
	}
	scoped := "openai/gpt-6.3-astra:online:low"
	run("!ai model reply " + scoped + " -100")
	if got := registry.GetAiModel(&chat); got != scoped {
		t.Fatal("chat token changed", got)
	}
	if registry.GetAiModel(nil) != token {
		t.Fatal("chat setting overwrote global")
	}
	run("!ai get -100")
	if s, ok := mock.SendWhat.(string); !ok || !strings.Contains(s, scoped) {
		t.Fatal("status hides selected effort", mock.SendWhat)
	}
	run("!ai model reply global -100")
	if registry.GetAiModel(&chat) != token {
		t.Fatal("reset did not inherit full global token")
	}
	for _, bad := range []string{"openai/gpt-6.3-astra:low:high:online", "openai/gpt-6.3-astra:online:online"} {
		run("!ai model " + bad)
		if registry.GetAiModel(nil) != token {
			t.Fatal("invalid options persisted", bad)
		}
		if s, ok := mock.SendWhat.(string); !ok || !strings.Contains(strings.ToLower(s), "error") {
			t.Fatal("missing validation error", mock.SendWhat)
		}
	}
	run("!ai model openai/gpt-6.3-astra")
	if registry.GetAiModel(nil) != "openai/gpt-6.3-astra" {
		t.Fatal("could not remove effort suffix")
	}
}
