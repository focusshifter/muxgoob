package database

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/tucnak/telebot"
)

func animationFixture(t *testing.T, kind string) *telebot.Message {
	t.Helper()
	media := `"file_id":"animation-file","file_unique_id":"animation-unique","file_size":93082,"mime_type":"video/mp4","file_name":"awkward-sip-jack-reacher.mp4","thumbnail":{"file_id":"thumb","file_unique_id":"thumb-unique","width":80,"height":60}`
	if kind == "animation" {
		media += `,"width":320,"height":240,"duration":4`
	}
	var m telebot.Message
	if err := json.Unmarshal([]byte(`{"message_id":71,"chat":{"id":10},"from":{"id":20},"date":100,"caption":"sip","`+kind+`":{`+media+`}}`), &m); err != nil {
		t.Fatal(err)
	}
	return &m
}

func TestMP4AnimationCanonicalPersistence(t *testing.T) {
	for _, kind := range []string{"animation", "document"} {
		t.Run(kind, func(t *testing.T) {
			db := setupMessageStoreTestDB(t)
			defer db.Close()
			ctx := context.Background()
			m := animationFixture(t, kind)
			for i, want := range []bool{true, false} {
				if changed, err := SaveIncomingMessage(ctx, db, m); err != nil || changed != want {
					t.Fatalf("save %d: %v %v", i, changed, err)
				}
			}
			var typ, file, unique, mime, thumb, data, msgData string
			var width, height, duration, size int
			if err := db.QueryRow(`SELECT type,file_id,file_unique_id,width,height,duration,mime_type,file_size,thumb_file_id,data FROM media_items`).Scan(&typ, &file, &unique, &width, &height, &duration, &mime, &size, &thumb, &data); err != nil {
				t.Fatal(err)
			}
			if typ != "video" || file != "animation-file" || unique != "animation-unique" || mime != "video/mp4" || thumb != "thumb" || size != 93082 {
				t.Fatalf("wrong canonical fields: %s %s %s %s %s %d", typ, file, unique, mime, thumb, size)
			}
			if kind == "animation" && (width != 320 || height != 240 || duration != 4) {
				t.Fatal("animation dimensions lost")
			}
			if kind == "document" && (width != 0 || height != 0 || duration != 0) {
				t.Fatal("invented document dimensions")
			}
			if err := db.QueryRow(`SELECT data FROM messages`).Scan(&msgData); err != nil {
				t.Fatal(err)
			}
			var source, whole map[string]any
			if err := json.Unmarshal([]byte(data), &source); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(msgData), &whole); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(source, whole[kind]) || source["file_name"] != "awkward-sip-jack-reacher.mp4" {
				t.Fatalf("original typed source lost: %s", data)
			}
			m.LastEdit = 200
			m.Caption = "edited"
			m.Document = &telebot.Document{MIME: "application/pdf", FileName: "fake.mp4"}
			m.Video = nil

			m.Animation = nil
			if changed, err := SaveIncomingMessage(ctx, db, m); err != nil || !changed {
				t.Fatalf("edit: %v %v", changed, err)
			}
			var n int
			if err := db.QueryRow(`SELECT COUNT(*) FROM media_items`).Scan(&n); err != nil || n != 0 {
				t.Fatalf("stale media after edit: %d %v", n, err)
			}
		})
	}
}

func TestMP4AnimationReferencedParent(t *testing.T) {
	for _, kind := range []string{"animation", "document"} {
		t.Run(kind, func(t *testing.T) {
			db := setupMessageStoreTestDB(t)
			defer db.Close()
			ctx := context.Background()
			m := animationFixture(t, kind)
			m.Chat = nil
			if changed, err := SaveReferencedVideoMessage(ctx, db, 11, m); err != nil || !changed {
				t.Fatalf("reference: %v %v", changed, err)
			}
			if m.Chat != nil {
				t.Fatal("mutated parent chat")
			}
			var before string
			if err := db.QueryRow(`SELECT data FROM messages`).Scan(&before); err != nil {
				t.Fatal(err)
			}
			m.Caption = "stale"
			if changed, err := SaveReferencedVideoMessage(ctx, db, 11, m); err != nil || changed {
				t.Fatalf("overwrote known reference: %v %v", changed, err)
			}
			var after string
			_ = db.QueryRow(`SELECT data FROM messages`).Scan(&after)
			if before != after {
				t.Fatal("known parent overwritten")
			}
			m.Chat = &telebot.Chat{ID: 12}
			if changed, err := SaveReferencedVideoMessage(ctx, db, 11, m); err == nil || changed {
				t.Fatal("cross-chat accepted")
			}
		})
	}
}
