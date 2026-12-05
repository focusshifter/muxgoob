package reply

import (
	"context"
	"encoding/json"
	"github.com/focusshifter/muxgoob/internal/videomedia"
	"github.com/tucnak/telebot"
	"strings"
	"testing"
)

func TestMP4AnimationSourcesAndUnseenCards(t *testing.T) {
	for _, kind := range []string{"document", "animation"} {
		t.Run(kind, func(t *testing.T) {
			db := setupVideoAnalysisDB(t)
			if _, e := db.Exec(`CREATE TABLE media_items(chat_id INTEGER,message_id INTEGER,type TEXT,file_id TEXT,file_unique_id TEXT,duration INTEGER)`); e != nil {
				t.Fatal(e)
			}
			raw := `{"message_id":7,"chat":{"id":11},"` + kind + `":{"file_id":"clip","file_unique_id":"clip-u","mime_type":"video/mp4","file_name":"awkward-sip-jack-reacher.mp4","file_size":93082}}`
			var m telebot.Message
			if e := json.Unmarshal([]byte(raw), &m); e != nil {
				t.Fatal(e)
			}
			if _, e := db.Exec(`INSERT INTO messages(id,chat_id,data)VALUES(7,11,?)`, raw); e != nil {
				t.Fatal(e)
			}
			s, e := readVideoSource(context.Background(), db, 11, 7)
			if e != nil || s.FileID != "clip" || s.UniqueID != "clip-u" || s.Size != 93082 {
				t.Fatalf("MP4 animation source lost: %+v %v", s, e)
			}
			card := videoContextCard(db, 11, &m)
			if !strings.Contains(card, "getVideoDetails(message_id=7)") || strings.Contains(card, "0 с") {
				t.Fatalf("unseen animation card missing or fabricated zero duration: %s", card)
			}
			if _, e = db.Exec(`INSERT INTO media_items VALUES(11,7,'video','clip','clip-u',0)`); e != nil {
				t.Fatal(e)
			}
			a := videomedia.Analysis{Completed: true, Summary: "visible fixture", Duration: 3, Model: defaultVideoModel, PipelineVersion: "fixture", VisualObservations: []videomedia.VisualObservation{{Start: 0, End: 0, Text: "fixture"}}}
			if e = videomedia.NewStore(db).Save(context.Background(), videomedia.Occurrence{ChatID: 11, MessageID: 7, FileUniqueID: "clip-u"}, strings.Repeat("d", 64), a); e != nil {
				t.Fatal(e)
			}
			if card = videoContextCard(db, 11, &m); !strings.Contains(card, "3 с;") {
				t.Fatalf("completed animation duration unavailable: %s", card)
			}
		})
	}
}
