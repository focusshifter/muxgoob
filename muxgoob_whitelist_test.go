package main

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/focusshifter/muxgoob/database"
	"github.com/focusshifter/muxgoob/registry"
	"github.com/tucnak/telebot"
)

func TestWhitelistIncomingAndEditsDoNotSaveOrDispatch(t *testing.T) {
	db, e := sql.Open("sqlite3", filepath.Join(t.TempDir(), "incoming.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	createIncomingMessageSchema(t, db)
	oldDB, oldPlugins := database.DB, registry.Plugins
	database.DB = db
	recorder := &recordingPlugin{processed: make(chan *telebot.Message, 4)}
	registry.Plugins = map[string]registry.MuxPlugin{"test": recorder}
	defer func() { database.DB = oldDB; registry.Plugins = oldPlugins }()
	defer registry.SetChatAccessForTest(func(context.Context, int64) bool { return false })()
	m := &telebot.Message{ID: 1, Chat: &telebot.Chat{ID: -20}, Sender: &telebot.User{ID: 2}, Text: "Губи, ответь"}
	handleIncomingMessage(m)
	video := *m
	video.ID = 2
	video.Video = &telebot.Video{File: telebot.File{FileID: "fake-video", FileUniqueID: "fake-unique"}}
	handleIncomingMessage(&video)
	photo := *m
	photo.ID = 3
	photo.Photo = &telebot.Photo{File: telebot.File{FileID: "fake-photo"}}
	handleIncomingMessage(&photo)
	m.LastEdit = 1
	handleEditedMessage(m)
	var count int
	if e = db.QueryRow(`SELECT COUNT(*) FROM messages`).Scan(&count); e != nil {
		t.Fatal(e)
	}
	if count != 0 {
		t.Fatalf("blocked input persisted %d messages", count)
	}
	if e = db.QueryRow(`SELECT COUNT(*) FROM video_analysis_jobs`).Scan(&count); e != nil {
		t.Fatal(e)
	}
	if count != 0 {
		t.Fatalf("blocked input created %d video jobs", count)
	}
	select {
	case <-recorder.processed:
		t.Fatal("blocked input dispatched")
	case <-time.After(20 * time.Millisecond):
	}
}
