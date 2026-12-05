package database

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/tucnak/telebot"
)

func incomingVideoFixture(t *testing.T, note bool) *telebot.Message {
	t.Helper()
	kind := "video"
	media := `"width":640,"height":360,"mime_type":"video/mp4",`
	if note {
		kind = "video_note"
		media = `"length":360,`
	}
	var msg telebot.Message
	raw := `{"message_id":71,"chat":{"id":10,"type":"group","title":"current"},"from":{"id":20,"username":"current"},"date":100,"caption":"watch","` + kind + `":{` + media + `"file_id":"video-file","file_unique_id":"stable-video","file_size":9876,"duration":12,"thumb":{"file_id":"thumb-file","file_unique_id":"stable-thumb","width":160,"height":90}}}`
	if err := json.Unmarshal([]byte(raw), &msg); err != nil {
		t.Fatal(err)
	}
	return &msg
}

func TestSaveIncomingVideoPersistsTelegramFields(t *testing.T) {
	for _, note := range []bool{false, true} {
		kind := "video"
		if note {
			kind = "video_note"
		}
		t.Run(kind, func(t *testing.T) {
			db := setupMessageStoreTestDB(t)
			defer db.Close()
			msg := incomingVideoFixture(t, note)
			if changed, err := SaveIncomingMessage(context.Background(), db, msg); err != nil || !changed {
				t.Fatalf("save: %v %v", changed, err)
			}
			var typ, file, unique, mime, thumb, data, messageData string
			var width, height, duration, size int
			err := db.QueryRow(`SELECT type,file_id,file_unique_id,width,height,duration,mime_type,file_size,thumb_file_id,data FROM media_items`).Scan(&typ, &file, &unique, &width, &height, &duration, &mime, &size, &thumb, &data)
			if err != nil {
				t.Fatal(err)
			}
			if typ != kind || file != "video-file" || unique != "stable-video" || duration != 12 || size != 9876 || thumb != "thumb-file" {
				t.Fatalf("incomplete video: %s %s %s %d %d %s", typ, file, unique, duration, size, thumb)
			}
			if !note && (width != 640 || height != 360 || mime != "video/mp4") {
				t.Fatalf("video dimensions/MIME: %d %d %q", width, height, mime)
			}
			if note && (width != 360 || height != 360 || mime != "") {
				t.Fatalf("video-note source length lost: %d %d %q", width, height, mime)
			}
			var stored map[string]interface{}
			if err := json.Unmarshal([]byte(data), &stored); err != nil {
				t.Fatal(err)
			}
			if note && stored["length"] != float64(360) {
				t.Fatal("video-note length missing from preserved media JSON")
			}
			if stored["file_unique_id"] != "stable-video" || stored["thumb"].(map[string]interface{})["file_unique_id"] != "stable-thumb" {
				t.Fatalf("raw media identifiers lost: %s", data)
			}
			if err := db.QueryRow(`SELECT data FROM messages`).Scan(&messageData); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(messageData), &stored); err != nil {
				t.Fatal(err)
			}
			if stored[kind].(map[string]interface{})["file_unique_id"] != "stable-video" {
				t.Fatalf("message identifier lost: %s", messageData)
			}
		})
	}
}

func TestSaveIncomingVideoDuplicateAndEditedReplacement(t *testing.T) {
	db := setupMessageStoreTestDB(t)
	defer db.Close()
	ctx := context.Background()
	msg := incomingVideoFixture(t, false)
	for i, expected := range []bool{true, false} {
		if changed, err := SaveIncomingMessage(ctx, db, msg); err != nil || changed != expected {
			t.Fatalf("save %d: %v %v", i, changed, err)
		}
	}
	msg.Video = nil
	msg.VideoNote = incomingVideoFixture(t, true).VideoNote
	msg.LastEdit = 200
	msg.Caption = "edited"
	msg.CaptionEntities = []telebot.MessageEntity{{Type: telebot.EntityBold, Length: 6}}
	if changed, err := SaveIncomingMessage(ctx, db, msg); err != nil || !changed {
		t.Fatalf("edit: %v %v", changed, err)
	}
	var count int
	var typ string
	if err := db.QueryRow(`SELECT COUNT(*),type FROM media_items`).Scan(&count, &typ); err != nil {
		t.Fatal(err)
	}
	if count != 1 || typ != "video_note" {
		t.Fatalf("stale children: %d %s", count, typ)
	}
	msg.VideoNote = nil
	msg.Caption = ""
	msg.CaptionEntities = nil
	msg.Text = "now text"
	msg.LastEdit = 300
	if changed, err := SaveIncomingMessage(ctx, db, msg); err != nil || !changed {
		t.Fatalf("text edit: %v %v", changed, err)
	}
	for _, table := range []string{"media_items", "message_entities"} {
		if err := db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("stale %s: %d", table, count)
		}
	}
}
