package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/tucnak/telebot"
)

// Decode actual Telegram payload shapes, including document rather than a
// synthetic Video, so the ingestion boundary exercises canonical source lookup.
func incomingJobVideo(t *testing.T, kind string) *telebot.Message {
	t.Helper()
	var m telebot.Message
	raw := fmt.Sprintf(`{"message_id":91,"chat":{"id":-1004,"type":"supergroup"},"from":{"id":28},"date":100,"%s":{"file_id":"source-file","file_unique_id":"source-unique","mime_type":"video/mp4","file_name":"clip.mp4","width":640,"height":360,"length":360,"duration":3}}`, kind)
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	return &m
}

func saveJobMessage(t *testing.T, db *sql.DB, m *telebot.Message, wantChanged bool) {
	t.Helper()
	if changed, err := SaveIncomingMessage(context.Background(), db, m); err != nil || changed != wantChanged {
		t.Fatalf("save: changed=%v want=%v err=%v", changed, wantChanged, err)
	}
}

func jobCount(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM video_analysis_jobs`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Compare every persisted field: caption/duplicate deliveries must not silently
// refresh timestamps, clear failures, or revoke a worker's running lease.
func jobSnapshot(t *testing.T, db *sql.DB) []any {
	t.Helper()
	rows, err := db.Query(`SELECT * FROM video_analysis_jobs`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	if !rows.Next() {
		t.Fatal("missing analysis job")
	}
	values := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range values {
		ptrs[i] = &values[i]
	}
	if err := rows.Scan(ptrs...); err != nil {
		t.Fatal(err)
	}
	if rows.Next() {
		t.Fatal("unexpected extra analysis job")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return values
}

func TestIncomingVideoAutomaticallyEnqueuesWithoutCaption(t *testing.T) {
	for _, kind := range []string{"video", "video_note", "animation", "document"} {
		t.Run(kind, func(t *testing.T) {
			db := setupMessageStoreTestDB(t)
			defer db.Close()
			m := incomingJobVideo(t, kind)
			if m.Caption != "" || m.Text != "" || (kind == "document" && (m.Document == nil || m.Video != nil)) {
				t.Fatal("fixture must model an unprompted Telegram media receipt")
			}
			saveJobMessage(t, db, m, true)
			var chat int64
			var id int
			var file, unique, state string
			if err := db.QueryRow(`SELECT chat_id,message_id,file_id,file_unique_id,status FROM video_analysis_jobs`).Scan(&chat, &id, &file, &unique, &state); err != nil {
				t.Fatal(err)
			}
			if chat != m.Chat.ID || id != m.ID || file != "source-file" || unique != "source-unique" || state != "pending" {
				t.Fatalf("wrong queued source: %d/%d %q %q %q", chat, id, file, unique, state)
			}
			if n := jobCount(t, db); n != 1 {
				t.Fatalf("jobs=%d, want 1", n)
			}
		})
	}
}

func TestIncomingVideoDuplicateAndCaptionEditPreserveJob(t *testing.T) {
	for _, state := range []string{"pending", "running", "done", "failed"} {
		t.Run(state, func(t *testing.T) {
			db := setupMessageStoreTestDB(t)
			defer db.Close()
			m := incomingJobVideo(t, "video")
			saveJobMessage(t, db, m, true)
			if _, err := db.Exec(`UPDATE video_analysis_jobs SET status=?`, state); err != nil {
				t.Fatal(err)
			}
			before := jobSnapshot(t, db)
			// Reject even an identical UPDATE; equality alone could hide resets
			// of timestamps when both operations happen in the same second.
			if _, err := db.Exec(`CREATE TRIGGER reject_job_update BEFORE UPDATE ON video_analysis_jobs BEGIN SELECT RAISE(ABORT, 'unexpected job update'); END`); err != nil {
				t.Fatal(err)
			}
			saveJobMessage(t, db, m, false)
			m.Caption = "caption only"
			m.LastEdit = 101
			saveJobMessage(t, db, m, true)
			if after := jobSnapshot(t, db); !reflect.DeepEqual(before, after) {
				t.Fatalf("job changed on same source: before=%v after=%v", before, after)
			}
		})
	}
}

func TestIncomingVideoSourceEditResetsJob(t *testing.T) {
	for _, field := range []string{"file_id", "file_unique_id"} {
		t.Run(field, func(t *testing.T) {
			db := setupMessageStoreTestDB(t)
			defer db.Close()
			m := incomingJobVideo(t, "video")
			saveJobMessage(t, db, m, true)
			if _, err := db.Exec(`UPDATE video_analysis_jobs SET status='done', attempt_count=3, error_code='previous_failure', started_at=101, finished_at=102`); err != nil {
				t.Fatal(err)
			}
			var previousRevision string
			if err := db.QueryRow(`SELECT revision FROM video_analysis_jobs`).Scan(&previousRevision); err != nil {
				t.Fatal(err)
			}
			if field == "file_id" {
				m.Video.FileID = "replaced-file"
			} else {
				m.Video.FileUniqueID = "replaced-unique"
			}
			m.LastEdit = 102
			saveJobMessage(t, db, m, true)
			var file, unique, state string
			if err := db.QueryRow(`SELECT file_id,file_unique_id,status FROM video_analysis_jobs`).Scan(&file, &unique, &state); err != nil {
				t.Fatal(err)
			}
			if state != "pending" || file != m.Video.FileID || unique != m.Video.FileUniqueID || jobCount(t, db) != 1 {
				t.Fatalf("replacement not queued: %q %q %q", file, unique, state)
			}
			var attempts int
			var revision, code string
			var started, finished sql.NullInt64
			if err := db.QueryRow(`SELECT attempt_count,revision,error_code,started_at,finished_at FROM video_analysis_jobs`).Scan(&attempts, &revision, &code, &started, &finished); err != nil {
				t.Fatal(err)
			}
			if attempts != 0 || revision == "" || revision == previousRevision || code != "" || started.Valid || finished.Valid {
				t.Fatalf("replacement retained old execution metadata: attempts=%d revision=%q code=%q started=%v finished=%v", attempts, revision, code, started, finished)
			}
		})
	}
}

func TestIncomingVideoEditedToUnsupportedClearsJob(t *testing.T) {
	for _, kind := range []string{"text", "pdf", "gif"} {
		t.Run(kind, func(t *testing.T) {
			db := setupMessageStoreTestDB(t)
			defer db.Close()
			m := incomingJobVideo(t, "video")
			saveJobMessage(t, db, m, true)
			m.Video = nil
			m.LastEdit = 103
			switch kind {
			case "text":
				m.Text = "now text"
			case "pdf":
				m.Document = &telebot.Document{File: telebot.File{FileID: "pdf-file", FileUniqueID: "pdf-unique"}, MIME: "application/pdf"}
			case "gif":
				m.Animation = &telebot.Animation{File: telebot.File{FileID: "gif-file", FileUniqueID: "gif-unique"}, MIME: "image/gif"}
			}
			saveJobMessage(t, db, m, true)
			if n := jobCount(t, db); n != 0 {
				t.Fatalf("unsupported edit retained %d jobs", n)
			}
		})
	}
}

func TestIncomingVideoJobFailureRollsBackEntireIngestion(t *testing.T) {
	for _, action := range []string{"insert", "update", "delete"} {
		t.Run(action, func(t *testing.T) {
			db := setupMessageStoreTestDB(t)
			defer db.Close()
			m := incomingJobVideo(t, "video")
			var before []any
			var rawBefore string
			if action != "insert" {
				saveJobMessage(t, db, m, true)
				before = jobSnapshot(t, db)
				if err := db.QueryRow(`SELECT data FROM messages`).Scan(&rawBefore); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := db.Exec(fmt.Sprintf(`CREATE TRIGGER reject_job BEFORE %s ON video_analysis_jobs BEGIN SELECT RAISE(ABORT, 'job failure'); END`, action)); err != nil {
				t.Fatal(err)
			}
			m.LastEdit = 104
			m.Sender.Username = "must roll back"
			if action == "update" {
				m.Video.FileID = "new-file"
			} else if action == "delete" {
				m.Video = nil
				m.Text = "unsupported"
			}
			if changed, err := SaveIncomingMessage(context.Background(), db, m); err == nil || changed {
				t.Fatalf("expected atomic failure: changed=%v err=%v", changed, err)
			}
			if action == "insert" {
				for _, table := range []string{"users", "chats", "messages", "message_entities", "media_items", "video_analysis_jobs"} {
					var n int
					if err := db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil || n != 0 {
						t.Fatalf("rollback %s: count=%d err=%v", table, n, err)
					}
				}
			} else {
				var raw, file, username string
				if err := db.QueryRow(`SELECT data FROM messages`).Scan(&raw); err != nil {
					t.Fatal(err)
				}
				if err := db.QueryRow(`SELECT file_id FROM media_items`).Scan(&file); err != nil {
					t.Fatal(err)
				}
				if err := db.QueryRow(`SELECT username FROM users`).Scan(&username); err != nil {
					t.Fatal(err)
				}
				if raw != rawBefore || file != "source-file" || username != "" || !reflect.DeepEqual(before, jobSnapshot(t, db)) {
					t.Fatalf("partial edit survived rollback: data=%q file=%q username=%q", raw, file, username)
				}
			}
		})
	}
}

func TestIncomingVideoInvalidJobSourceRollsBack(t *testing.T) {
	for _, invalid := range []string{"nil_chat", "zero_chat", "zero_message", "negative_message", "empty_file", "invalid_file", "invalid_unique"} {
		t.Run(invalid, func(t *testing.T) {
			db := setupMessageStoreTestDB(t)
			defer db.Close()
			m := incomingJobVideo(t, "video")
			switch invalid {
			case "nil_chat":
				m.Chat = nil
			case "zero_chat":
				m.Chat.ID = 0
			case "zero_message":
				m.ID = 0
			case "negative_message":
				m.ID = -1
			case "empty_file":
				m.Video.FileID = ""
			case "invalid_file":
				m.Video.FileID = "invalid file"
			case "invalid_unique":
				m.Video.FileUniqueID = "invalid\nunique"
			}
			if changed, err := SaveIncomingMessage(context.Background(), db, m); err == nil || changed {
				t.Fatalf("expected invalid source rejection: changed=%v err=%v", changed, err)
			}
			for _, table := range []string{"users", "chats", "messages", "message_entities", "media_items", "video_analysis_jobs"} {
				var n int
				if err := db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil || n != 0 {
					t.Fatalf("partial invalid ingestion in %s: count=%d err=%v", table, n, err)
				}
			}
		})
	}
}

func TestIncomingVideoLegacyMissingUniqueIDCanQueue(t *testing.T) {
	db := setupMessageStoreTestDB(t)
	defer db.Close()
	m := incomingJobVideo(t, "video")
	m.Video.FileUniqueID = ""
	saveJobMessage(t, db, m, true)
	if n := jobCount(t, db); n != 1 {
		t.Fatalf("legacy source jobs=%d, want 1", n)
	}
}

func TestReferencedVideoNeverQueuesAutomaticJob(t *testing.T) {
	for _, kind := range []string{"video", "video_note", "animation", "document"} {
		t.Run(kind, func(t *testing.T) {
			db := setupMessageStoreTestDB(t)
			defer db.Close()
			m := incomingJobVideo(t, kind)
			if changed, err := SaveReferencedVideoMessage(context.Background(), db, m.Chat.ID, m); err != nil || !changed {
				t.Fatalf("materialize parent: changed=%v err=%v", changed, err)
			}
			if n := jobCount(t, db); n != 0 {
				t.Fatalf("history/reference import queued %d jobs", n)
			}
		})
	}
}
