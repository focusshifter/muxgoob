package registry

import (
	"context"
	"database/sql"
	"github.com/tucnak/telebot"
	"testing"
)

func TestPrivateOwnerAuthorizationBoundaries(t *testing.T) {
	oldConfig := Config
	oldPolicy := chatAccess.Swap(nil)
	t.Cleanup(func() { Config = oldConfig; chatAccess.Store(oldPolicy) })
	ownerDM := &telebot.Message{Sender: &telebot.User{ID: 7, Username: "owner"}, Chat: &telebot.Chat{ID: 7, Type: telebot.ChatPrivate}}
	for _, installed := range []bool{false, true} {
		Config.OwnerUserID, Config.OwnerUsername = 7, "owner"
		chatAccess.Store(nil)
		if installed {
			chatAccess.Store(&chatAccessPolicy{db: &sql.DB{}, bot: &BotWrapper{Bot: &telebot.Bot{Me: &telebot.User{ID: 42}}}, ownerID: 7})
			// Installed owner identity remains pinned despite mutable configuration.
			Config.OwnerUserID, Config.OwnerUsername = 8, "impostor"
		}
		for _, tc := range []struct {
			name string
			m    *telebot.Message
			want bool
		}{
			{"owner DM", ownerDM, true},
			{"owner without username", &telebot.Message{Sender: &telebot.User{ID: 7}, Chat: &telebot.Chat{ID: 7, Type: telebot.ChatPrivate}}, true},
			{"nil", nil, false},
			{"no chat", &telebot.Message{Sender: ownerDM.Sender}, false},
			{"no sender", &telebot.Message{Chat: ownerDM.Chat}, false},
			{"impostor", &telebot.Message{Sender: &telebot.User{ID: 8, Username: "owner"}, Chat: &telebot.Chat{ID: 8, Type: telebot.ChatPrivate}}, false},
			{"owner group", &telebot.Message{Sender: ownerDM.Sender, Chat: &telebot.Chat{ID: -100, Type: telebot.ChatSuperGroup}}, false},
			{"wrong DM", &telebot.Message{Sender: ownerDM.Sender, Chat: &telebot.Chat{ID: 8, Type: telebot.ChatPrivate}}, false},
		} {
			if got := IsPrivateOwnerMessage(tc.m); got != tc.want {
				t.Errorf("installed=%v %s: got %v", installed, tc.name, got)
			}
		}
	}
	chatAccess.Store(nil)
	Config.OwnerUserID, Config.OwnerUsername = 0, ""
	if IsPrivateOwnerMessage(&telebot.Message{Sender: &telebot.User{}, Chat: &telebot.Chat{Type: telebot.ChatPrivate}}) {
		t.Fatal("empty usernames conferred authority")
	}
	Config.OwnerUsername = "owner"
	if !IsPrivateOwnerMessage(ownerDM) {
		t.Fatal("uninstalled nonempty legacy identity lost compatibility")
	}
	for _, policy := range []*chatAccessPolicy{{}, {testAllowed: func(_ context.Context, _ int64) bool { return true }}} {
		chatAccess.Store(policy)
		if IsPrivateOwnerMessage(ownerDM) {
			t.Fatal("installed invalid/test policy fell back to username")
		}
	}
}
