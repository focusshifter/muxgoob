package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/focusshifter/muxgoob/internal/videomedia"
	"github.com/focusshifter/muxgoob/utils/testutils"
)

func TestVideoReviewDiscoveryAndRelevance(t *testing.T) {
	for _, fallback := range []bool{false, true} {
		name := "fts"
		if fallback {
			name = "like fallback"
		}
		t.Run(name, func(t *testing.T) { testVideoReviewDiscoveryAndRelevance(t, fallback) })
	}
}

func testVideoReviewDiscoveryAndRelevance(t *testing.T, fallback bool) {
	db := testutils.SetupTestDB(t)
	defer db.Close()
	createToolTestTables(t, db)
	if _, err := db.Exec(`CREATE TABLE media_items(chat_id INTEGER,message_id INTEGER,type TEXT,file_id TEXT,file_unique_id TEXT,duration INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if err := videomedia.EnsureSchema(db); err != nil {
		t.Fatal(err)
	}
	insertUser(t, db, 1, "alice", "", "")
	insertMessage(t, db, 1, 100, 1, 1000, "quartz beacon old text")
	insertMessage(t, db, 2, 100, 1, 2000, "")
	insertMessage(t, db, 3, 100, 1, 3000, "")
	insertMessage(t, db, 4, 200, 1, 4000, "")
	insertMessage(t, db, 5, 100, 1, 5000, "quartz chatter")
	insertMessage(t, db, 6, 100, 1, 500, "amber whistle")
	insertMessage(t, db, 8, 100, 1, 500, "saffron orbit")
	for i := 10; i < 270; i++ {
		insertMessage(t, db, int64(i), 100, 1, int64(i), "deep chronicle")
	}
	insertMessage(t, db, 9, 100, 1, 100000, "deep chronicle")
	if _, err := db.Exec(`INSERT INTO media_items VALUES(100,2,'video','f','u',10),(100,3,'video_note','n','nu',5),(200,4,'video_note','foreign','foreign',5),(100,9,'video_note','deep','deep',5)`); err != nil {
		t.Fatal(err)
	}
	a := videomedia.Analysis{Completed: true, Summary: "quartz chatter", Duration: 10, Model: "test", PipelineVersion: "v1", TranscriptSegments: []videomedia.TranscriptSegment{{Start: 0, End: 1, Text: "quartz beacon"}, {Start: 1, End: 2, Text: "amber whistle"}, {Start: 2, End: 3, Text: "saffron partial"}}}
	if err := videomedia.NewStore(db).Save(context.Background(), videomedia.Occurrence{ChatID: 100, MessageID: 2, FileUniqueID: "u"}, strings.Repeat("a", 64), a); err != nil {
		t.Fatal(err)
	}
	if fallback {
		if _, err := db.Exec(`CREATE TABLE messages_fts(bogus TEXT)`); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name, args    string
		exclude, want int
	}{
		{"default relevance", `{"query":"quartz beacon","limit":1}`, 0, 2},
		{"text exact beats weak video", `{"query":"saffron orbit","limit":1}`, 0, 8},
		{"oldest filtered before sampling", `{"query":"deep chronicle","media_type":"video_note","sort":"oldest","limit":1}`, 0, 9},
		{"recency tie", `{"query":"amber whistle","limit":1}`, 0, 2},
		{"video type and topic", `{"query":"quartz beacon","media_type":"video","limit":1}`, 0, 2},
		{"video excluded", `{"query":"quartz beacon","limit":1}`, 2, 1},
		{"discovery after", `{"media_type":"video_note","after":"1970-01-03"}`, 0, 0},
		{"discovery before", `{"media_type":"video_note","before":"1970-01-01","limit":1}`, 0, 3},
		{"oldest", `{"query":"quartz beacon","sort":"oldest","limit":1}`, 0, 1},
		{"captionless note", `{"media_type":"video_note","before":"1970-01-01","limit":1}`, 0, 3},
		{"excluded note", `{"media_type":"video_note","before":"1970-01-01","limit":1}`, 3, 0},
		{"topic filter", `{"query":"quartz beacon","media_type":"video_note","limit":1}`, 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := NewSearchMessagesTool(db, 100, tc.exclude).Execute(context.Background(), tc.args)
			if err != nil {
				t.Fatal(err)
			}
			var got searchMessagesResult
			if err := json.Unmarshal([]byte(raw), &got); err != nil {
				t.Fatal(err)
			}
			if tc.want == 0 {
				if got.Count != 0 {
					t.Fatal(raw)
				}
				return
			}
			if got.Count != 1 || got.Results[0].MessageID != tc.want {
				t.Fatal(raw)
			}
			if tc.want == 3 && (!strings.Contains(raw, "анализ не выполнен") || got.Results[0].MediaRef != "getVideoDetails(message_id=3)") {
				t.Fatal(raw)
			}
		})
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM video_analysis_occurrences`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("search mutated analysis: %d %v", count, err)
	}
}
