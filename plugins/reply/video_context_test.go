package reply

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/focusshifter/muxgoob/internal/videomedia"
	"github.com/focusshifter/muxgoob/utils/testutils"
	"github.com/tucnak/telebot"
)

func videoContextTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db := testutils.SetupTestDB(t)
	t.Cleanup(func() { db.Close() })
	_, err := db.Exec(`CREATE TABLE media_items(chat_id INTEGER,message_id INTEGER,type TEXT,file_id TEXT,file_unique_id TEXT,duration INTEGER); CREATE TABLE messages(chat_id INTEGER,id INTEGER,reply_to_message_id INTEGER,data TEXT,unixtime INTEGER);`)
	if err != nil {
		t.Fatal(err)
	}
	if err = videomedia.EnsureSchema(db); err != nil {
		t.Fatal(err)
	}
	return db
}
func saveVideoContext(t *testing.T, db *sql.DB, chat int64, id int, unique string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO media_items VALUES(?,?,'video',?,?,20)`, chat, id, "file-"+unique, unique); err != nil {
		t.Fatal(err)
	}
	a := videoTestAnalysis()
	a.Summary = strings.Repeat("с", 500)
	if err := videomedia.NewStore(db).Save(context.Background(), videomedia.Occurrence{ChatID: chat, MessageID: id, FileUniqueID: unique}, strings.Repeat("a", 64), *a); err != nil {
		t.Fatal(err)
	}
}
func TestVideoCardsScopedCachedCompactAndEdited(t *testing.T) {
	db := videoContextTestDB(t)
	saveVideoContext(t, db, 1, 7, "u1")
	m := &telebot.Message{ID: 7, Chat: &telebot.Chat{ID: 1}, Video: &telebot.Video{File: telebot.File{FileID: "file-u1", FileUniqueID: "u1"}, Duration: 20}}
	card := videoContextCard(db, 1, m)
	if !strings.Contains(card, "getVideoDetails(message_id=7)") || strings.Contains(card, "анализ не выполнен") || len([]rune(card)) > 340 || strings.Contains(card, "first") {
		t.Fatal(card)
	}
	if got := videoContextCard(db, 2, m); got != "" {
		t.Fatal("explicit different chat accepted: " + got)
	}
	m.Chat = nil
	if got := videoContextCard(db, 2, m); !strings.Contains(got, "анализ не выполнен") {
		t.Fatal("cross-chat occurrence leaked: " + got)
	}
	m.Video.FileUniqueID = "edited"
	m.Video.FileID = "edited-file"
	if got := videoContextCard(db, 1, m); !strings.Contains(got, "анализ не выполнен") {
		t.Fatal("stale raw video accepted: " + got)
	}
	m.Video = nil
	if got := videoContextCard(db, 1, m); strings.Contains(got, "анализ не выполнен") || got == "" {
		t.Fatal("missing SQL-media fallback: " + got)
	}
	if _, err := db.Exec(`UPDATE media_items SET file_unique_id='changed' WHERE chat_id=1 AND message_id=7`); err != nil {
		t.Fatal(err)
	}
	if got := videoContextCard(db, 1, m); !strings.Contains(got, "анализ не выполнен") {
		t.Fatal("stale SQL video accepted: " + got)
	}
}
func TestVideoLegacyIdentityCacheStillChecksActualFile(t *testing.T) {
	db := videoContextTestDB(t)
	if _, err := db.Exec(`INSERT INTO media_items VALUES(1,7,'video','legacy-file','',20)`); err != nil {
		t.Fatal(err)
	}
	u := fmt.Sprintf("file-id:%x", sha256.Sum256([]byte("legacy-file")))
	if err := videomedia.NewStore(db).Save(context.Background(), videomedia.Occurrence{ChatID: 1, MessageID: 7, FileUniqueID: u}, strings.Repeat("a", 64), *videoTestAnalysis()); err != nil {
		t.Fatal(err)
	}
	m := &telebot.Message{ID: 7}
	if got := videoContextCard(db, 1, m); got == "" || strings.Contains(got, "анализ не выполнен") {
		t.Fatal(got)
	}
	if _, err := db.Exec(`UPDATE media_items SET file_id='replacement' WHERE chat_id=1 AND message_id=7`); err != nil {
		t.Fatal(err)
	}
	if got := videoContextCard(db, 1, m); !strings.Contains(got, "анализ не выполнен") {
		t.Fatal("legacy edited occurrence leaked: " + got)
	}
}

func TestVideoCurrentSkippedHistoryStillVisibleAndRoutingUnchanged(t *testing.T) {
	old := sqliteDb
	sqliteDb = nil
	t.Cleanup(func() { sqliteDb = old })
	current := &telebot.Message{ID: 9, Chat: &telebot.Chat{ID: 1}, Sender: &telebot.User{ID: 1, Username: "a"}, Video: &telebot.Video{Duration: 12}}
	before := messagePromptText(current)
	got := buildNoAssPrefill([]telebot.Message{*current}, "active question", "", "", 0, current, nil)
	if strings.Count(got, "getVideoDetails(message_id=9)") != 1 || !strings.Contains(got, "анализ не выполнен") {
		t.Fatal(got)
	}
	if before != "" || messagePromptText(current) != "" || questionExp.MatchString(messagePromptText(current)) || commandExp.MatchString(messagePromptText(current)) {
		t.Fatal("metadata changed Process routing")
	}
}
func TestVideoHistoricalAndStoredAncestorContext(t *testing.T) {
	db := videoContextTestDB(t)
	saveVideoContext(t, db, 11, 1, "stored")
	old := sqliteDb
	sqliteDb = db
	t.Cleanup(func() { sqliteDb = old })
	if _, err := db.Exec(`INSERT INTO messages VALUES(11,1,NULL,'{"message_id":1}',1); INSERT INTO messages VALUES(11,2,1,'{"message_id":2}',2)`); err != nil {
		t.Fatal(err)
	}
	historical := telebot.Message{ID: 1, Sender: &telebot.User{ID: 1, Username: "old"}}
	current := &telebot.Message{ID: 3, Chat: &telebot.Chat{ID: 11}, Sender: &telebot.User{ID: 2, Username: "now"}, ReplyTo: &telebot.Message{ID: 2}}
	got := buildNoAssPrefill([]telebot.Message{historical}, "question", "", "", 0, current, nil)
	if strings.Count(got, "getVideoDetails(message_id=1)") != 2 || strings.Contains(got, "first") {
		t.Fatal(got)
	}
	parent := &telebot.Message{ID: 1, Chat: &telebot.Chat{ID: 12}, Video: &telebot.Video{Duration: 1}}
	current.ReplyTo = parent
	got = formatPrefillMessage("user", "now", "question", current, map[int]*telebot.Message{1: &historical}, 0)
	if strings.Contains(got, "getVideoDetails") {
		t.Fatal("foreign parent replaced with same-ID local video: " + got)
	}
}

func TestVideoReplyParentsNilChatBoundOtherChatRejected(t *testing.T) {
	old := sqliteDb
	sqliteDb = nil
	t.Cleanup(func() { sqliteDb = old })
	ancestor := &telebot.Message{ID: 3, Video: &telebot.Video{Duration: 3}}
	parent := &telebot.Message{ID: 4, VideoNote: &telebot.VideoNote{Duration: 4}, ReplyTo: ancestor}
	current := &telebot.Message{ID: 5, Chat: &telebot.Chat{ID: 99}, ReplyTo: parent}
	got := videoReplyContext(current)
	if !strings.Contains(got, "message_id=3") || !strings.Contains(got, "message_id=4") {
		t.Fatal(got)
	}
	parent.Chat = &telebot.Chat{ID: 100}
	if got := videoReplyContext(current); got != "" {
		t.Fatal("foreign parent accepted: " + got)
	}
}
