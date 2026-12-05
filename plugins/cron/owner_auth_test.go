package cron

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
		for _, command := range []string{"!cron", "!cron list", "!cron list -200", "!cron add -200 \"0 9 * * *\" leak !version", "!cron remove -200 leak", "!cron update -200 leak stolen", "!cron reschedule -200 leak \"0 10 * * *\""} {
			t.Run(tc.name+"/"+command, func(t *testing.T) {
				registry.Config.OwnerUsername = tc.owner
				(&CronPlugin{}).Process(&telebot.Message{Text: command, Sender: &telebot.User{ID: tc.sender, Username: tc.username}, Chat: &telebot.Chat{ID: tc.chat, Type: tc.kind}})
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
	if _, err := db.Exec(`CREATE TABLE cron_jobs(chat_id INTEGER,alias TEXT,expression TEXT,command TEXT,created_at INTEGER,updated_at INTEGER,PRIMARY KEY(chat_id,alias))`); err != nil {
		t.Fatal(err)
	}
	plugin := newPluginForTest()
	for _, command := range []string{`!cron add -200 "0 9 * * *" safe !version`, "!cron list -200"} {
		owner.Text = command
		plugin.Process(owner)
	}
	assertCronJobCount(t, db, 1)
	if len(replies) != 2 || !strings.Contains(replies[1], "safe") {
		t.Fatalf("owner replies=%v", replies)
	}
}
