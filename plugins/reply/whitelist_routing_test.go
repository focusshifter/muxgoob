package reply

import (
	"context"
	"github.com/focusshifter/muxgoob/database"
	"github.com/focusshifter/muxgoob/registry"
	"github.com/focusshifter/muxgoob/utils/testutils"
	"github.com/tucnak/telebot"
	"testing"
)

func TestWhitelistReplyTargetDeniedBeforeInjectedClient(t *testing.T) {
	oldBot, oldConfig := registry.Bot, registry.Config
	defer func() { registry.Bot = oldBot; registry.Config = oldConfig }()
	registry.Config.OwnerUserID = 7
	registry.Config.OwnerUsername = "owner"
	defer registry.SetChatAccessForTest(func(_ context.Context, id int64) bool { return id == 7 })()
	bot := &testutils.MockBotWrapper{Me: &telebot.User{ID: 99}}
	registry.SetTestBot(bot)
	client := &mockSuperuserChatClient{}
	p := &ReplyPlugin{chatClient: client, random: NewRealRandomGenerator()}
	p.Process(&telebot.Message{Text: "!reply -20 test", Chat: &telebot.Chat{ID: 7, Type: telebot.ChatPrivate}, Sender: &telebot.User{ID: 7, Username: "owner"}})
	if client.normalCalls != 0 || client.superuserCalls != 0 || bot.SendCalled {
		t.Fatal("blocked target reached client or send")
	}
	p.Process(&telebot.Message{Text: "Губи, ответь", Chat: &telebot.Chat{ID: -20}, Sender: &telebot.User{ID: 8}})
	if client.normalCalls != 0 {
		t.Fatal("blocked ordinary chat reached client")
	}
	if got := askChatGptWithMode(&telebot.Message{Chat: &telebot.Chat{ID: -20}}, false, nil, true); got != "" {
		t.Fatal(got)
	}
}

func TestWhitelistOwnerArchivedResearchStaysLocalAndReadOnly(t *testing.T) {
	oldBot, oldConfig, oldDB, oldSQLite := registry.Bot, registry.Config, database.DB, sqliteDb
	defer func() { registry.Bot = oldBot; registry.Config = oldConfig; database.DB = oldDB; sqliteDb = oldSQLite }()
	registry.Config.OwnerUserID = 7
	registry.Config.OwnerUsername = "owner"
	defer registry.SetChatAccessForTest(func(_ context.Context, id int64) bool { return id == 7 })()
	db := testutils.SetupTestDB(t)
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE chats(id INTEGER PRIMARY KEY,type TEXT); INSERT INTO chats VALUES(-20,'group')`); err != nil {
		t.Fatal(err)
	}
	database.DB = db
	sqliteDb = db
	bot := &testutils.MockBotWrapper{Me: &telebot.User{ID: 99}}
	registry.SetTestBot(bot)
	client := &mockSuperuserChatClient{result: SuperuserResult{Text: "archived research"}}
	p := &ReplyPlugin{chatClient: client, random: NewRealRandomGenerator()}
	p.Process(&telebot.Message{Text: "!su -20 research history", Chat: &telebot.Chat{ID: 7, Type: telebot.ChatPrivate}, Sender: &telebot.User{ID: 7, Username: "owner"}})
	if client.superuserCalls != 1 || !bot.SendCalled || bot.SendTo.Recipient() != "7" {
		t.Fatalf("research did not stay owner-local: calls=%d to=%v", client.superuserCalls, bot.SendTo)
	}
	for _, tool := range memoryAdminTools(db, -20) {
		switch tool.Definition().Function.Name {
		case "rememberChatLore", "rememberPersonFact", "rememberAppearance", "addPossiblePlan", "rememberDecision", "completePlan", "archiveMemory", "supersedeMemory":
			t.Fatalf("archived mode exposes mutation %s", tool.Definition().Function.Name)
		}
	}
}
