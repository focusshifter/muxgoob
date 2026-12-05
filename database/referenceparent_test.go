package database

import (
	"context"
	"github.com/tucnak/telebot"
	"testing"
)

func TestSaveReferencedVideoMessageNilChatAndNoRecursion(t *testing.T) {
	for _, note := range []bool{false, true} {
		db := setupMessageStoreTestDB(t)
		parent := incomingVideoFixture(t, note)
		parent.Chat = nil
		parent.ReplyTo = incomingVideoFixture(t, false)
		parent.ReplyTo.ID = 99
		changed, err := SaveReferencedVideoMessage(context.Background(), db, 10, parent)
		if err != nil || !changed {
			t.Fatalf("save parent: %v %v", changed, err)
		}
		if parent.Chat != nil {
			t.Fatal("mutated supplied parent")
		}
		var count, chat int
		if err := db.QueryRow(`SELECT COUNT(*),chat_id FROM messages`).Scan(&count, &chat); err != nil {
			t.Fatal(err)
		}
		if count != 1 || chat != 10 {
			t.Fatalf("unexpected materialized parents: %d chat %d", count, chat)
		}
		if err := db.QueryRow(`SELECT COUNT(*) FROM media_items`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Fatalf("missing parent media: %d", count)
		}
		db.Close()
	}
}

func TestSaveReferencedVideoMessageRejectsInvalidScope(t *testing.T) {
	db := setupMessageStoreTestDB(t)
	defer db.Close()
	for _, tc := range []struct {
		name   string
		chatID int64
		parent *telebot.Message
	}{
		{"cross chat", 11, incomingVideoFixture(t, false)},
		{"zero message", 10, &telebot.Message{Chat: &telebot.Chat{ID: 10}, Video: &telebot.Video{}}},
		{"zero trusted chat", 0, incomingVideoFixture(t, false)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if changed, err := SaveReferencedVideoMessage(context.Background(), db, tc.chatID, tc.parent); err == nil || changed {
				t.Fatalf("expected rejection, got %v %v", changed, err)
			}
		})
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM messages`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("rejected messages stored: %d", count)
	}
	for _, parent := range []*telebot.Message{nil, {ID: 7, Chat: &telebot.Chat{ID: 10}, Text: "text"}, {ID: 8, Chat: &telebot.Chat{ID: 10}, Photo: &telebot.Photo{}}} {
		if changed, err := SaveReferencedVideoMessage(context.Background(), db, 10, parent); err != nil || changed {
			t.Fatalf("non-video parent should be skipped: %v %v", changed, err)
		}
	}
}

func TestSaveReferencedVideoMessagePreservesKnownMetadataForNewParent(t *testing.T) {
	db := setupMessageStoreTestDB(t)
	defer db.Close()
	ctx := context.Background()
	known := incomingVideoFixture(t, false)
	known.ID = 1
	if _, err := SaveIncomingMessage(ctx, db, known); err != nil {
		t.Fatal(err)
	}
	parent := incomingVideoFixture(t, true)
	parent.Chat = nil
	parent.Sender.Username = ""
	if changed, err := SaveReferencedVideoMessage(ctx, db, 10, parent); err != nil || !changed {
		t.Fatalf("new parent: %v %v", changed, err)
	}
	var title, username string
	if err := db.QueryRow(`SELECT c.title,u.username FROM chats c JOIN users u ON u.id=20 WHERE c.id=10`).Scan(&title, &username); err != nil {
		t.Fatal(err)
	}
	if title != "current" || username != "current" {
		t.Fatalf("sparse parent erased metadata: %q %q", title, username)
	}
}

func TestSaveReferencedVideoMessagePreservesExistingContentAndMetadata(t *testing.T) {
	for _, knownVideo := range []bool{false, true} {
		db := setupMessageStoreTestDB(t)
		ctx := context.Background()
		known := incomingVideoFixture(t, false)
		known.LastEdit = 500
		known.Caption = "latest caption"
		if !knownVideo {
			known.Video = nil
			known.Text = "known text"
		}
		if _, err := SaveIncomingMessage(ctx, db, known); err != nil {
			t.Fatal(err)
		}
		var before string
		if err := db.QueryRow(`SELECT data FROM messages`).Scan(&before); err != nil {
			t.Fatal(err)
		}
		// Abort any update: a skipped stale reference must not touch metadata or children.
		if _, err := db.Exec(`CREATE TRIGGER reject_message_update BEFORE UPDATE ON messages BEGIN SELECT RAISE(ABORT,'must not update'); END;`); err != nil {
			t.Fatal(err)
		}
		stale := incomingVideoFixture(t, true)
		stale.Sender.Username = "stale"
		stale.Chat.Title = "stale"
		stale.LastEdit = 900
		stale.OriginalSender = &telebot.User{ID: 999, Username: "must-not-leak"}
		stale.OriginalChat = &telebot.Chat{ID: -999, Title: "must-not-leak"}
		if changed, err := SaveReferencedVideoMessage(ctx, db, 10, stale); err != nil || changed {
			t.Fatalf("known parent: %v %v", changed, err)
		}
		var after, username, title string
		if err := db.QueryRow(`SELECT m.data,u.username,c.title FROM messages m JOIN users u ON u.id=m.sender_id JOIN chats c ON c.id=m.chat_id`).Scan(&after, &username, &title); err != nil {
			t.Fatal(err)
		}
		if before != after || username != "current" || title != "current" {
			t.Fatalf("known content/metadata overwritten: user=%q title=%q data=%s", username, title, after)
		}
		var count int
		if err := db.QueryRow(`SELECT COUNT(*) FROM media_items WHERE type='video_note'`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatal("stale referenced media inserted")
		}
		for _, table := range []string{"users", "chats"} {
			if err := db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count != 1 {
				t.Fatalf("skipped parent leaked %s metadata: %d", table, count)
			}
		}
		db.Close()
	}
}
