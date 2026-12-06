package cron

import (
	"context"
	"database/sql"
	"github.com/focusshifter/muxgoob/database"
	"github.com/focusshifter/muxgoob/registry"
	"github.com/focusshifter/muxgoob/utils/testutils"
	"github.com/tucnak/telebot"
	"strings"
	"testing"
	"time"
)

func manualRunFixture(t *testing.T) (*CronPlugin, *sql.DB, chan *telebot.Message, *testutils.MockBotWrapper) {
	t.Helper()
	cfg, oldDB, plugins, bot := registry.Config, database.DB, registry.Plugins, registry.Bot
	t.Cleanup(func() { registry.Config = cfg; database.DB = oldDB; registry.Plugins = plugins; registry.Bot = bot })
	db := testutils.SetupTestDB(t)
	database.DB = db
	if _, e := db.Exec(`CREATE TABLE cron_jobs(chat_id INTEGER,alias TEXT,expression TEXT,command TEXT,created_at INTEGER,updated_at INTEGER,PRIMARY KEY(chat_id,alias)); INSERT INTO cron_jobs VALUES(-100,'serbia19','55 20 * * *','нарисуй вечерний мем',1,2),(-200,'serbia19','0 9 * * *','другой чат',3,4);CREATE TABLE chats(id INTEGER,type TEXT,title TEXT,username TEXT,first_name TEXT,last_name TEXT);INSERT INTO chats(id,type)VALUES(-100,'supergroup'),(-200,'supergroup');`); e != nil {
		t.Fatal(e)
	}
	registry.Config.OwnerUserID = 99
	registry.Config.OwnerUsername = "owner"
	registry.Config.TimeLoc = time.UTC
	received := make(chan *telebot.Message, 8)
	registry.Plugins = map[string]registry.MuxPlugin{"capture": capturePlugin{received: received}}
	mock := &testutils.MockBotWrapper{}
	registry.SetTestBot(mock)
	return newPluginForTest(), db, received, mock
}
func manualRunMessage(chat int64, typ telebot.ChatType, text string) *telebot.Message {
	return &telebot.Message{ID: 123, Chat: &telebot.Chat{ID: chat, Type: typ}, Sender: &telebot.User{ID: 99, Username: "owner"}, Text: text}
}
func TestManualCronRunUsesCurrentChatAndPreservesSchedule(t *testing.T) {
	p, db, received, mock := manualRunFixture(t)
	job, e := loadJob(-100, "serbia19")
	if e != nil {
		t.Fatal(e)
	}
	if e = p.scheduler.addOrReplace(job); e != nil {
		t.Fatal(e)
	}
	entries := p.scheduler.cron.Entries()
	entryID := entries[0].ID
	p.Process(manualRunMessage(-100, telebot.ChatSuperGroup, "!cron run serbia19"))
	select {
	case m := <-received:
		if m.Chat.ID != -100 || m.Text != "Губи, нарисуй вечерний мем" || m.Sender.ID != 99 || m.ID != 0 {
			t.Fatalf("incorrect manual dispatch: %+v", m)
		}
	case <-time.After(time.Second):
		t.Fatal("not dispatched")
	}
	select {
	case <-received:
		t.Fatal("duplicate dispatch")
	default:
	}
	if ack, _ := mock.SendWhat.(string); !strings.Contains(ack, "queued") {
		t.Fatal("missing enqueue acknowledgement", ack)
	}
	var expr, command string
	var created, updated int
	if e = db.QueryRow(`SELECT expression,command,created_at,updated_at FROM cron_jobs WHERE chat_id=-100 AND alias='serbia19'`).Scan(&expr, &command, &created, &updated); e != nil {
		t.Fatal(e)
	}
	if expr != job.Expression || command != job.Command || created != 1 || updated != 2 {
		t.Fatal("manual run changed job")
	}
	if e := p.scheduler.cron.Entries(); len(e) != 1 || e[0].ID != entryID {
		t.Fatal("manual run changed scheduled entry")
	}
}
func TestManualCronPrivateOwnerCanChooseTarget(t *testing.T) {
	p, _, received, _ := manualRunFixture(t)
	p.Process(manualRunMessage(99, telebot.ChatPrivate, "!cron run -200 serbia19"))
	select {
	case m := <-received:
		if m.Chat.ID != -200 || m.Text != "Губи, другой чат" {
			t.Fatal("wrong target", m)
		}
	case <-time.After(time.Second):
		t.Fatal("not dispatched")
	}
}
func TestManualCronRejectsUnauthorizedCrossChatAndSynthetic(t *testing.T) {
	for _, kind := range []string{"nonowner", "username_impostor", "group_crosschat", "synthetic", "group_management"} {
		t.Run(kind, func(t *testing.T) {
			p, db, received, mock := manualRunFixture(t)
			m := manualRunMessage(-100, telebot.ChatSuperGroup, "!cron run serbia19")
			switch kind {
			case "nonowner":
				m.Sender = &telebot.User{ID: 1, Username: "other"}
			case "username_impostor":
				m.Sender.ID = 1
			case "group_crosschat":
				m.Text = "!cron run -200 serbia19"
			case "synthetic":
				m.ID = 0
			case "group_management":
				m.Text = `!cron add -100 "0 9 * * *" injected !version`
			}
			p.Process(m)
			select {
			case <-received:
				t.Fatal("unauthorized dispatch")
			default:
			}
			if mock.SendCalled {
				t.Fatal("unauthorized response")
			}
			assertCronJobCount(t, db, 2)
		})
	}
}
func TestManualCronMissingAndDeniedTargets(t *testing.T) {
	p, db, received, mock := manualRunFixture(t)
	p.Process(manualRunMessage(-100, telebot.ChatSuperGroup, "!cron run missing"))
	if s, _ := mock.SendWhat.(string); !strings.Contains(s, "not found") {
		t.Fatal(s)
	}
	restore := registry.SetChatAccessForTest(func(_ context.Context, id int64) bool { return false })
	defer restore()
	if err := registry.InitChatAccess(db, &registry.BotWrapper{Bot: &telebot.Bot{Me: &telebot.User{ID: 7}}}, 99); err != nil {
		t.Fatal(err)
	}
	p.Process(manualRunMessage(99, telebot.ChatPrivate, "!cron run -100 serbia19"))
	if s, _ := mock.SendWhat.(string); !strings.Contains(s, "not allowed") {
		t.Fatal(s)
	}
	select {
	case <-received:
		t.Fatal("denied target dispatched")
	default:
	}
}
