package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/focusshifter/muxgoob/database"
	"github.com/focusshifter/muxgoob/registry"
	"github.com/focusshifter/muxgoob/utils/testutils"
	"github.com/tucnak/telebot"
)

type animationTestRegistrar struct {
	bot      *telebot.Bot
	finished chan string
}

func (r animationTestRegistrar) Handle(endpoint interface{}, handler interface{}) {
	r.bot.Handle(endpoint, func(m *telebot.Message) {
		handler.(func(*telebot.Message))(m)
		r.finished <- endpoint.(string)
	})
}

func TestSDKMP4AnimationIngestion(t *testing.T) {
	for _, kind := range []string{"animation", "document", "both", "pdf", "filename-only", "gif"} {
		t.Run(kind, func(t *testing.T) {
			db := testutils.SetupTestDB(t)
			defer db.Close()
			createIncomingMessageSchema(t, db)
			oldDB, oldPlugins := database.DB, registry.Plugins
			database.DB = db
			plugin := &recordingPlugin{processed: make(chan *telebot.Message, 10)}
			registry.Plugins = map[string]registry.MuxPlugin{"recording": plugin}
			defer func() { database.DB, registry.Plugins = oldDB, oldPlugins }()
			oldTransport := http.DefaultTransport
			http.DefaultTransport = editTestTransport{}
			bot, err := telebot.NewBot(telebot.Settings{Token: "test", Poller: editTestPoller{}})
			http.DefaultTransport = oldTransport
			if err != nil {
				t.Fatal(err)
			}
			finished := make(chan string, 10)
			registerIncomingMessageHandlers(animationTestRegistrar{bot: bot, finished: finished})
			var lastEndpoint string
			done := make(chan struct{})
			go func() { bot.Start(); close(done) }()
			defer func() { bot.Stop(); <-done }()
			mime := "video/mp4"
			if kind == "pdf" {
				mime = "application/pdf"
			}
			if kind == "filename-only" {
				mime = ""
			}
			if kind == "gif" {
				mime = "image/gif"
			}
			payload := `{"file_id":"animation","file_unique_id":"unique","file_name":"sip.mp4","mime_type":"` + mime + `","file_size":93082,"width":320,"height":240,"duration":4}`
			fields := `"document":` + payload
			if kind == "animation" || kind == "gif" {
				fields = `"animation":` + payload
			}
			if kind == "both" {
				fields = `"animation":` + payload + `,"document":` + payload
			}
			var update telebot.Update
			if err := json.Unmarshal([]byte(`{"update_id":1,"message":{"message_id":43,"chat":{"id":123},"from":{"id":7},"date":100,`+fields+`}}`), &update); err != nil {
				t.Fatal(err)
			}
			deliver := func(u telebot.Update) {
				t.Helper()
				bot.Updates <- u
				select {
				case lastEndpoint = <-finished:
				case <-time.After(time.Second):
					t.Fatal("SDK handler missing")
				}
			}
			deliver(update)
			accepted := kind == "animation" || kind == "document" || kind == "both"
			if accepted {
				select {
				case <-plugin.processed:
				case <-time.After(time.Second):
					t.Fatal("video-like update not dispatched")
				}
			}
			select {
			case <-plugin.processed:
				t.Fatal("unexpected/double dispatch")
			case <-time.After(30 * time.Millisecond):
			}
			if kind == "both" || kind == "animation" || kind == "gif" {
				if lastEndpoint != telebot.OnAnimation || len(finished) != 0 {
					t.Fatal("animation did not take precedence")
				}
			} else if lastEndpoint != telebot.OnDocument || len(finished) != 0 {
				t.Fatal("wrong document endpoint")
			}
			var n int
			if err := db.QueryRow(`SELECT COUNT(*) FROM messages`).Scan(&n); err != nil {
				t.Fatal(err)
			}
			want := 0
			if accepted {
				want = 1
			}
			if n != want {
				t.Fatalf("stored messages: %d want %d", n, want)
			}
			if !accepted {
				return
			}
			deliver(update) // duplicate delivery must not run plugins again
			edited := *update.Message
			edited.LastEdit = 200
			edited.Caption = "edited"
			deliver(telebot.Update{ID: 2, EditedMessage: &edited})
			var caption string
			var count int
			if err := db.QueryRow(`SELECT caption FROM messages WHERE id=43 AND chat_id=123`).Scan(&caption); err != nil || caption != "edited" {
				t.Fatalf("edit missing: %q %v", caption, err)
			}
			if err := db.QueryRow(`SELECT COUNT(*) FROM media_items WHERE type='video'`).Scan(&count); err != nil || count != 1 {
				t.Fatalf("canonical count: %d %v", count, err)
			}
			select {
			case <-plugin.processed:
				t.Fatal("duplicate or edit dispatched")
			case <-time.After(30 * time.Millisecond):
			}
		})
	}
}
