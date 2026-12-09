package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"

	"github.com/focusshifter/muxgoob/internal/imagegeneration"
	"github.com/focusshifter/muxgoob/utils/testutils"
)

func seedGenerationSearch(t *testing.T, db *sql.DB, chat int64, msg int, ts int64, prompt string, link bool) {
	t.Helper()
	id, e := imagegeneration.Save(context.Background(), db, imagegeneration.Record{ChatID: chat, Prompt: prompt, CreatedAt: ts, Provider: "fixture", Model: "fixture"})
	if e != nil {
		t.Fatal(e)
	}
	if link {
		if e = imagegeneration.Link(context.Background(), db, id, chat, msg, "photo", "file", "unique"); e != nil {
			t.Fatal(e)
		}
	}
}
func TestSearchGeneratedImagesFindsStoredIntentWithoutCaption(t *testing.T) {
	db := testutils.SetupTestDB(t)
	createToolTestTables(t, db)
	if _, e := db.Exec(`CREATE TABLE media_items(chat_id INTEGER,message_id INTEGER,type TEXT,file_id TEXT,file_unique_id TEXT,duration INTEGER)`); e != nil {
		t.Fatal(e)
	}
	if e := imagegeneration.EnsureSchema(db); e != nil {
		t.Fatal(e)
	}
	insertUser(t, db, 1, "bot", "", "")
	for _, c := range []int64{100, 200} {
		insertMessage(t, db, 7, c, 1, 100000, "")
	}
	insertMessage(t, db, 8, 100, 1, 200000, "rareGeneration later caption")
	seedGenerationSearch(t, db, 100, 7, 100000, strings.Repeat("filler ", 3000)+"rareGeneration 89 400 ₽ exact intent", true)
	seedGenerationSearch(t, db, 100, 8, 200000, "rareGeneration later intent", true)
	seedGenerationSearch(t, db, 200, 7, 100000, "foreignOnly secret image intent", true)
	seedGenerationSearch(t, db, 100, 9, 90000, "unlinkedOnly never delivered", false)
	run := func(chat int64, exclude int, args string) searchMessagesResult {
		t.Helper()
		s, e := NewSearchMessagesTool(db, chat, exclude).Execute(context.Background(), args)
		if e != nil {
			t.Fatal(e)
		}
		var out searchMessagesResult
		if e = json.Unmarshal([]byte(s), &out); e != nil {
			t.Fatal(e)
		}
		if strings.Contains(s, strings.Repeat("filler ", 200)) {
			t.Fatal("whole prompt leaked")
		}
		return out
	}
	out := run(100, 0, `{"query":"rareGeneration","sort":"oldest","limit":1}`)
	if out.Count != 1 || out.Results[0].MessageID != 7 || out.Results[0].MediaRef != "getImageGenerationDetails(message_id=7)" || !strings.Contains(out.Results[0].Text, "rareGeneration") {
		t.Fatalf("missing generated evidence: %+v", out)
	}
	out = run(200, 0, `{"query":"rareGeneration"}`)
	if out.Count != 0 {
		t.Fatal("cross-chat prompt leak", out)
	}
	out = run(100, 0, `{"query":"unlinkedOnly"}`)
	if out.Count != 0 {
		t.Fatal("undelivered attempt exposed", out)
	}
	out = run(100, 7, `{"media_type":"generated_image","sort":"oldest","limit":1}`)
	if out.Count != 1 || out.Results[0].MessageID != 8 {
		t.Fatal("discovery exclusion failed", out)
	}
	out = run(100, 0, `{"media_type":"generated_image","before":"1970-01-01"}`)
	if out.Count != 0 {
		t.Fatal("date filter ignored", out)
	}
	out = run(100, 0, `{"query":"rareGeneration","media_type":"video"}`)
	if out.Count != 0 {
		t.Fatal("video filter included generated image", out)
	}
}
