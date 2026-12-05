package promptmgr

import (
	"context"
	"fmt"
	"github.com/focusshifter/muxgoob/database"
	"github.com/focusshifter/muxgoob/registry"
	"github.com/focusshifter/muxgoob/utils/testutils"
	"github.com/tucnak/telebot"
	"strings"
	"testing"
)

func TestAdministrativeCommandsRejectUntrustedOwnerClaims(t *testing.T) {
	oldConfig, oldBot, oldDB := registry.Config, registry.Bot, database.DB
	t.Cleanup(func() { registry.Config, registry.Bot, database.DB = oldConfig, oldBot, oldDB })
	registry.Config.OwnerUserID = 7
	database.DB = nil // Any archive query or mutation would panic, before returning an error.
	sends := 0
	registry.Bot = &registry.BotWrapper{SendFunc: func(telebot.Recipient, interface{}, ...interface{}) (*telebot.Message, error) {
		sends++
		return nil, nil
	}}
	for _, tc := range []struct {
		name, username, owner string
		sender                int
		chat                  int64
		kind                  telebot.ChatType
	}{
		{"empty-usernames", "", "", 8, -100, telebot.ChatGroup},
		{"empty-usernames-private", "", "", 8, 8, telebot.ChatPrivate},
		{"username-impostor", "owner", "owner", 8, 8, telebot.ChatPrivate},
		{"owner-in-group", "owner", "owner", 7, -100, telebot.ChatGroup},
		{"wrong-private-chat", "owner", "owner", 7, 8, telebot.ChatPrivate},
	} {
		for _, command := range []string{"!personfacts -200", "!personfact -200 42 stolen", "!personfact -200 42", "!personfact", "!personfacts", "!prompt -200", "!prompt current stolen", "!prompt global stolen", "!prompt revert"} {
			t.Run(tc.name+"/"+command, func(t *testing.T) {
				registry.Config.OwnerUsername = tc.owner
				(&PromptMgrPlugin{}).Process(&telebot.Message{Text: command, Sender: &telebot.User{ID: tc.sender, Username: tc.username}, Chat: &telebot.Chat{ID: tc.chat, Type: tc.kind}})
				if sends != 0 {
					t.Fatalf("unauthorized command sent %d replies", sends)
				}
			})
		}
	}
}

func TestInstalledPolicyAllowsPrivateNumericOwner(t *testing.T) {
	oldConfig, oldBot, oldDB := registry.Config, registry.Bot, database.DB
	t.Cleanup(func() { registry.Config, registry.Bot, database.DB = oldConfig, oldBot, oldDB })
	restorePolicy := registry.SetChatAccessForTest(func(context.Context, int64) bool { return false })
	defer restorePolicy()
	db := testutils.SetupTestDB(t)
	defer db.Close()
	database.DB = db
	registry.Config.OwnerUserID, registry.Config.OwnerUsername = 7, "stale-owner-username"
	var replies []string
	send := func(_ telebot.Recipient, what interface{}, _ ...interface{}) (*telebot.Message, error) {
		replies = append(replies, fmt.Sprint(what))
		return nil, nil
	}
	registry.Bot = &registry.BotWrapper{Bot: &telebot.Bot{Me: &telebot.User{ID: 42}}, SendFunc: send, ReplyFunc: func(m *telebot.Message, what interface{}, opts ...interface{}) (*telebot.Message, error) {
		return send(m.Chat, what, opts...)
	}}
	if err := registry.InitChatAccess(db, registry.Bot, 7); err != nil {
		t.Fatal(err)
	}
	owner := &telebot.Message{Sender: &telebot.User{ID: 7}, Chat: &telebot.Chat{ID: 7, Type: telebot.ChatPrivate}}
	EnsureTables()
	if _, err := db.Exec(`CREATE TABLE users(id INTEGER PRIMARY KEY,username TEXT,first_name TEXT,last_name TEXT)`); err != nil {
		t.Fatal(err)
	}
	plugin := &PromptMgrPlugin{}
	for _, command := range []string{"!personfact -200 42 private-fact", "!personfacts -200", "!prompt -200 private-prompt"} {
		owner.Text = command
		plugin.Process(owner)
	}
	if len(replies) != 3 || !strings.Contains(replies[1], "private-fact") {
		t.Fatalf("owner replies: %v", replies)
	}
	facts, err := GetPersonFacts(-200, 42)
	if err != nil || facts != "private-fact" {
		t.Fatalf("facts=%q err=%v", facts, err)
	}
	// Global prompt management also ignores mutable usernames.
	owner.Text = "!prompt global global-prompt"
	plugin.Process(owner)
	global, err := GetCurrentPrompt(0, false)
	if err != nil || global != "global-prompt" {
		t.Fatalf("global=%q err=%v", global, err)
	}
	restorePolicy() // Isolate command authorization from runtime outbound admission.
	// A current-chat read is still allowed in ordinary owner group conversation.
	owner.Chat = &telebot.Chat{ID: -200, Type: telebot.ChatSuperGroup}
	owner.Text = "!prompt current"
	plugin.Process(owner)
	if len(replies) != 5 || !strings.Contains(replies[4], "private-prompt") {
		t.Fatalf("group read replies=%v", replies)
	}
}
