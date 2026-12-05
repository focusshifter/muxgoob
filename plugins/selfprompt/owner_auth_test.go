package selfprompt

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
	registry.Bot.ReplyFunc = func(*telebot.Message, interface{}, ...interface{}) (*telebot.Message, error) {
		sends++
		return nil, nil
	}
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
		for _, command := range []string{"!selfprompt global-enable", "!selfprompt global-disable", "!selfprompt global-interval 1", "!selfprompt enable", "!selfprompt disable", "!selfprompt interval 1", "!selfprompt force -200"} {
			t.Run(tc.name+"/"+command, func(t *testing.T) {
				registry.Config.OwnerUsername = tc.owner
				(&SelfPromptPlugin{}).Process(&telebot.Message{Text: command, Sender: &telebot.User{ID: tc.sender, Username: tc.username}, Chat: &telebot.Chat{ID: tc.chat, Type: tc.kind}})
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
	createTables(t, db)
	plugin := &SelfPromptPlugin{db: db}
	owner.Text = "!selfprompt global-enable"
	plugin.Process(owner)
	var enabled string
	if err := db.QueryRow(`SELECT value FROM plugin_settings WHERE chat_id IS NULL AND plugin_name='selfprompt' AND key='enabled'`).Scan(&enabled); err != nil || enabled != "true" {
		t.Fatalf("enabled=%q err=%v", enabled, err)
	}
	if len(replies) != 1 || !strings.Contains(replies[0], "enabled globally") {
		t.Fatalf("owner replies=%v", replies)
	}
	restorePolicy() // Isolate command authorization from runtime outbound admission.
	// Status itself does not require private-owner administrative permission.
	owner.Chat = &telebot.Chat{ID: -200, Type: telebot.ChatSuperGroup}
	owner.Sender.ID = 8
	owner.Text = "!selfprompt"
	plugin.handleCommand(owner)
	if len(replies) != 2 || !strings.Contains(replies[1], "for this chat") {
		t.Fatalf("public status replies=%v", replies)
	}
}
