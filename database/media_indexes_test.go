package database

import (
	"database/sql"
	"strings"
	"testing"
)

func TestMediaLookupUsesScopedIndexOnExistingDatabase(t *testing.T) {
	db, e := sql.Open("sqlite3", ":memory:")
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	if _, e = db.Exec(`CREATE TABLE media_items(chat_id INTEGER,message_id INTEGER,type TEXT,file_id TEXT,file_unique_id TEXT,duration INTEGER);INSERT INTO media_items VALUES(11,7,'video','f','u',3)`); e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 2; i++ {
		if e = EnsureMediaMessageIndex(db); e != nil {
			t.Fatal(e)
		}
	}
	rows, e := db.Query(`EXPLAIN QUERY PLAN SELECT COALESCE(file_unique_id,''),COALESCE(file_id,''),COALESCE(duration,0) FROM media_items WHERE chat_id=? AND message_id=? AND type IN ('video','video_note') LIMIT 1`, 11, 7)
	if e != nil {
		t.Fatal(e)
	}
	defer rows.Close()
	plan := ""
	for rows.Next() {
		var a, b, c int
		var detail string
		if e = rows.Scan(&a, &b, &c, &detail); e != nil {
			t.Fatal(e)
		}
		plan += detail
	}
	if !strings.Contains(plan, "idx_media_items_chat_message_type") || strings.Contains(plan, "SCAN media_items") {
		t.Fatal("scoped media lookup not indexed", plan)
	}
}
