package telegrammedia

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/tucnak/telebot"
)

func TestVideoPayloads(t *testing.T) {
	for _, key := range []string{"animation", "document"} {
		for _, thumbKey := range []string{"thumbnail", "thumb"} {
			t.Run(key+"/"+thumbKey, func(t *testing.T) {
				var update telebot.Update
				raw := `{"edited_message":{"message_id":2,"reply_to_message":{"message_id":1,"` + key + `":{"file_id":"id","file_unique_id":"unique","file_size":93082,"width":320,"height":240,"duration":4,"mime_type":"video/mp4","file_name":"sip.mp4","` + thumbKey + `":{"file_id":"thumb","file_unique_id":"thumb-unique","width":80,"height":60}}}}}`
				if err := json.Unmarshal([]byte(raw), &update); err != nil {
					t.Fatal(err)
				}
				m := update.EditedMessage.ReplyTo
				before, _ := json.Marshal(m)
				v := Video(m)
				after, _ := json.Marshal(m)
				if v == nil || v.FileID != "id" || v.FileUniqueID != "unique" || v.FileSize != 93082 || v.Thumbnail == nil || v.Thumbnail.FileUniqueID != "thumb-unique" {
					t.Fatalf("payload lost: %#v", v)
				}
				if string(before) != string(after) || m.Chat != nil || m.Video != nil {
					t.Fatal("mutated source")
				}
				var source any
				if key == "animation" {
					source = m.Animation
					if v.Width != 320 || v.Height != 240 || v.Duration != 4 {
						t.Fatal("animation dimensions lost")
					}
				} else {
					source = m.Document
					if v.Width != 0 || v.Height != 0 || v.Duration != 0 {
						t.Fatal("invented dimensions")
					}
				}
				if VideoSource(m) != source {
					t.Fatal("source is not original pointer")
				}
			})
		}
	}
}

func TestVideoSelectionAndRejections(t *testing.T) {
	original := &telebot.Video{Width: 640}
	m := &telebot.Message{Video: original, Animation: &telebot.Animation{MIME: "video/mp4"}, Document: &telebot.Document{MIME: "video/mp4"}}
	if Video(m) != original || VideoSource(m) != original {
		t.Fatal("existing video must win")
	}
	m.Video = nil
	if VideoSource(m) != m.Animation {
		t.Fatal("animation must win over compatibility document")
	}
	for _, m := range []*telebot.Message{nil, {}, {VideoNote: &telebot.VideoNote{}}, {Photo: &telebot.Photo{}}, {Document: &telebot.Document{MIME: "application/pdf", FileName: "fake.mp4"}}, {Document: &telebot.Document{FileName: "fake.mp4"}}, {Document: &telebot.Document{MIME: "video/webm"}}, {Animation: &telebot.Animation{MIME: "image/gif"}}, {Animation: &telebot.Animation{MIME: "image/gif"}, Document: &telebot.Document{MIME: "video/mp4"}}} {
		if got := Video(m); got != nil {
			t.Fatalf("accepted non-MP4: %#v", m)
		}
		if !reflect.DeepEqual(VideoSource(m), nil) {
			t.Fatal("nonvideo source retained")
		}
	}
}
