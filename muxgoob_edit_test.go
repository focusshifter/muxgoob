package main

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/focusshifter/muxgoob/database"
	"github.com/focusshifter/muxgoob/registry"
	"github.com/focusshifter/muxgoob/utils/testutils"
	"github.com/tucnak/telebot"
)

type editTestTransport struct{}

func (editTestTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if !strings.HasSuffix(r.URL.Path, "/getMe") {
		return nil, fmt.Errorf("unexpected Telegram request: %s", r.URL.Path)
	}
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":{"id":99,"is_bot":true,"username":"test_bot"}}`)), Request: r}, nil
}

type editTestPoller struct{}

func (editTestPoller) Poll(_ *telebot.Bot, _ chan telebot.Update, stop chan struct{}) {
	<-stop
	close(stop)
}

type editTestRegistrar struct {
	bot      *telebot.Bot
	finished chan struct{}
}

func (r editTestRegistrar) Handle(endpoint interface{}, handler interface{}) {
	// Observe completion without changing which endpoints production registers.
	r.bot.Handle(endpoint, func(m *telebot.Message) {
		handler.(func(*telebot.Message))(m)
		r.finished <- struct{}{}
	})
}

func TestSDKEditedMessagePersistsWithoutDispatch(t *testing.T) {
	for _, kind := range []string{"text", "photo", "video", "video_note"} {
		t.Run(kind, func(t *testing.T) {
			db := testutils.SetupTestDB(t)
			defer db.Close()
			createIncomingMessageSchema(t, db)
			oldDB, oldPlugins := database.DB, registry.Plugins
			database.DB = db
			plugin := &recordingPlugin{processed: make(chan *telebot.Message, 10)}
			registry.Plugins = map[string]registry.MuxPlugin{"recording": plugin}
			defer func() { database.DB, registry.Plugins = oldDB, oldPlugins }()

			// This SDK has no ProcessUpdate API: Start consumes the public Updates
			// channel and calls its real incomingUpdate/OnEdited dispatch path.
			oldTransport := http.DefaultTransport
			http.DefaultTransport = editTestTransport{}
			bot, err := telebot.NewBot(telebot.Settings{Token: "test", Poller: editTestPoller{}})
			http.DefaultTransport = oldTransport
			if err != nil {
				t.Fatal(err)
			}
			finished := make(chan struct{}, 1)
			registerIncomingMessageHandlers(editTestRegistrar{bot: bot, finished: finished})
			deliver := func(update telebot.Update) {
				t.Helper()
				bot.Updates <- update
				select {
				case <-finished:
				case <-time.After(time.Second):
					t.Fatalf("SDK update %d did not reach a registered handler", update.ID)
				}
			}
			done := make(chan struct{})
			go func() { bot.Start(); close(done) }()
			defer func() { bot.Stop(); <-done }()

			makeMessage := func(identity string, edit int64) *telebot.Message {
				m := &telebot.Message{ID: 43, Chat: &telebot.Chat{ID: 123}, Sender: &telebot.User{ID: 7}, Unixtime: 100, LastEdit: edit, Caption: identity}
				file := telebot.File{FileID: "file-" + identity, FileUniqueID: identity}
				switch kind {
				case "text":
					m.Text, m.Caption = identity, ""
				case "photo":
					m.Photo = &telebot.Photo{File: file, Width: 640, Height: 360}
				case "video":
					m.Video = &telebot.Video{File: file, Width: 640, Height: 360, Duration: 3}
				case "video_note":
					m.VideoNote = &telebot.VideoNote{File: file, Duration: 3}
				}
				return m
			}
			original := makeMessage("A", 0)
			deliver(telebot.Update{ID: 1, Message: original})
			select {
			case <-plugin.processed:
			case <-time.After(time.Second):
				t.Fatal("original SDK message not dispatched")
			}
			deliver(telebot.Update{ID: 2, Message: original})
			select {
			case <-plugin.processed:
				t.Fatal("duplicate original dispatched")
			case <-time.After(30 * time.Millisecond):
			}
			edited := makeMessage("B", 200)
			deliver(telebot.Update{ID: 3, EditedMessage: edited})
			var edit int64
			var text, caption string
			if err := db.QueryRow(`SELECT edit_date, text, caption FROM messages WHERE id=43 AND chat_id=123`).Scan(&edit, &text, &caption); err != nil {
				t.Fatal(err)
			}
			if edit != 200 || (text != "B" && caption != "B") {
				t.Fatalf("SDK edit not persisted: edit=%d text=%q caption=%q", edit, text, caption)
			}
			deliver(telebot.Update{ID: 4, EditedMessage: edited})
			select {
			case <-plugin.processed:
				t.Fatal("edited message redispatched to ordinary plugins")
			case <-time.After(30 * time.Millisecond):
			}
			if kind != "text" {
				var count int
				var fileID, uniqueID string
				if err := db.QueryRow(`SELECT COUNT(*), file_id, file_unique_id FROM media_items WHERE message_id=43 AND chat_id=123`).Scan(&count, &fileID, &uniqueID); err != nil {
					t.Fatal(err)
				}
				if count != 1 || fileID != "file-B" || (kind != "photo" && uniqueID != "B") {
					t.Fatalf("edited media identity not replaced: count=%d file=%q unique=%q", count, fileID, uniqueID)
				}
			}
		})
	}
}
