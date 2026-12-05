package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/focusshifter/muxgoob/internal/videomedia"
	"github.com/tucnak/telebot"
)

const linkPostA = "https://fixupx.com/user/status/123"
const linkPostB = "https://fixupx.com/user/status/456"

func linkMessage() *telebot.Message {
	return &telebot.Message{ID: 91, Chat: &telebot.Chat{ID: -1004, Type: telebot.ChatSuperGroup}, Text: linkPostA, Unixtime: 100}
}

func TestIncomingLinkQueuesOnceAndPreservesMetadata(t *testing.T) {
	db := setupMessageStoreTestDB(t)
	defer db.Close()
	ctx := context.Background()
	m := linkMessage()
	if changed, err := SaveIncomingMessage(ctx, db, m); err != nil || !changed {
		t.Fatalf("save: %v %v", changed, err)
	}
	var typ, file, unique, raw string
	var width, height, duration int
	if err := db.QueryRow(`SELECT type,file_id,file_unique_id,width,height,duration,data FROM media_items`).Scan(&typ, &file, &unique, &width, &height, &duration, &raw); err != nil {
		t.Fatal(err)
	}
	if typ != "video" || file != videomedia.LinkFileID(linkPostA) || unique != videomedia.LinkUniqueID(linkPostA) || width != 0 || height != 0 || duration != 0 {
		t.Fatal("invalid linked media")
	}
	var data map[string]string
	if err := json.Unmarshal([]byte(raw), &data); err != nil || len(data) != 2 || data["kind"] != "fixupx" || data["post_url"] != linkPostA {
		t.Fatalf("media JSON: %s %v", raw, err)
	}
	if err := db.QueryRow(`SELECT data FROM messages`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var stored telebot.Message
	if err := json.Unmarshal([]byte(raw), &stored); err != nil || stored.Video != nil {
		t.Fatal("fake Telegram video")
	}
	var jobFile, jobUnique, state, revision string
	if err := db.QueryRow(`SELECT file_id,file_unique_id,status,revision FROM video_analysis_jobs`).Scan(&jobFile, &jobUnique, &state, &revision); err != nil {
		t.Fatal(err)
	}
	if jobFile != file || jobUnique != unique || state != "pending" {
		t.Fatal("job identity mismatch")
	}
	preview := videomedia.LinkPreview{PostURL: linkPostA, Title: strings.Repeat("界", 2000), Description: strings.Repeat("語", 10000), VideoURL: "https://video.twimg.com/private.mp4", State: "ready"}
	if err := videomedia.SaveLinkPreview(ctx, db, m.Chat.ID, m.ID, preview); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE video_analysis_jobs SET status='done',attempt_count=1`); err != nil {
		t.Fatal(err)
	}
	if changed, err := SaveIncomingMessage(ctx, db, m); err != nil || changed {
		t.Fatalf("duplicate: %v %v", changed, err)
	}
	m.Text = "caption edit " + linkPostA + " " + linkPostB
	if changed, err := SaveIncomingMessage(ctx, db, m); err != nil || !changed {
		t.Fatalf("edit: %v %v", changed, err)
	}
	got, err := videomedia.GetLinkPreview(ctx, db, m.Chat.ID, m.ID)
	if err != nil || got != preview {
		t.Fatalf("same-post edit lost metadata: %v", err)
	}
	var nextRevision string
	if err := db.QueryRow(`SELECT status,revision FROM video_analysis_jobs`).Scan(&state, &nextRevision); err != nil || state != "done" || nextRevision != revision {
		t.Fatal("same-post terminal job retried")
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM media_items`).Scan(&count); err != nil || count != 1 {
		t.Fatal("more than one link scheduled")
	}
	if err := db.QueryRow(`SELECT count(*) FROM video_analysis_cache`).Scan(&count); err != nil || count != 0 {
		t.Fatal("tweet metadata leaked into global artifact")
	}
	m.Text = linkPostB
	if _, err := SaveIncomingMessage(ctx, db, m); err != nil {
		t.Fatal(err)
	}
	got, err = videomedia.GetLinkPreview(ctx, db, m.Chat.ID, m.ID)
	if err != nil || got != (videomedia.LinkPreview{PostURL: linkPostB, State: "pending"}) {
		t.Fatalf("replacement: %+v %v", got, err)
	}
	if err := videomedia.SaveLinkPreview(ctx, db, m.Chat.ID, m.ID, preview); err == nil {
		t.Fatal("stale resolver accepted")
	}
	if err := db.QueryRow(`SELECT status,revision FROM video_analysis_jobs`).Scan(&state, &nextRevision); err != nil || state != "pending" || nextRevision == revision {
		t.Fatal("replacement job not reset")
	}
	m.Text = "removed"
	if _, err := SaveIncomingMessage(ctx, db, m); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"video_link_previews", "media_items", "video_analysis_jobs"} {
		if err := db.QueryRow(`SELECT count(*) FROM ` + table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("obsolete %s survives: %d %v", table, count, err)
		}
	}
	if err := videomedia.SaveLinkPreview(ctx, db, m.Chat.ID, m.ID, preview); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("removed link resurrected: %v", err)
	}
}

func TestLinksInvalidOrNativePriority(t *testing.T) {
	ctx := context.Background()
	for _, text := range []string{"https://x.com/user/status/123", "https://fixupx.com.evil.example/user/status/123", "http://fixupx.com/user/status/123", "https://fixupx.com/not-a-post"} {
		t.Run(text, func(t *testing.T) {
			db := setupMessageStoreTestDB(t)
			defer db.Close()
			m := linkMessage()
			m.Text = text
			if _, err := SaveIncomingMessage(ctx, db, m); err != nil {
				t.Fatal(err)
			}
			for _, table := range []string{"video_link_previews", "media_items", "video_analysis_jobs"} {
				var count int
				if err := db.QueryRow(`SELECT count(*) FROM ` + table).Scan(&count); err != nil || count != 0 {
					t.Fatalf("invalid source persisted %s", table)
				}
			}
		})
	}
	for _, kind := range []string{"video", "video_note", "animation", "document"} {
		t.Run(kind, func(t *testing.T) {
			db := setupMessageStoreTestDB(t)
			defer db.Close()
			m := linkMessage()
			if _, err := SaveIncomingMessage(ctx, db, m); err != nil {
				t.Fatal(err)
			}
			native := incomingJobVideo(t, kind)
			native.Text = linkPostA
			if _, err := SaveIncomingMessage(ctx, db, native); err != nil {
				t.Fatal(err)
			}
			if _, err := videomedia.GetLinkPreview(ctx, db, native.Chat.ID, native.ID); !errors.Is(err, sql.ErrNoRows) {
				t.Fatal("native source kept linked preview")
			}
			var file string
			if err := db.QueryRow(`SELECT file_id FROM video_analysis_jobs`).Scan(&file); err != nil || file != "source-file" {
				t.Fatalf("link took native priority: %s %v", file, err)
			}
		})
	}
}

func TestReferencedLinkScopeAndHistoricalPreview(t *testing.T) {
	db := setupMessageStoreTestDB(t)
	defer db.Close()
	ctx := context.Background()
	m := linkMessage()
	chatID := m.Chat.ID
	if changed, err := SaveReferencedVideoMessage(ctx, db, 42, m); err == nil || changed {
		t.Fatal("cross-chat parent accepted")
	}
	m.Chat = nil
	if changed, err := SaveReferencedVideoMessage(ctx, db, chatID, m); err != nil || !changed {
		t.Fatalf("unseen link: %v %v", changed, err)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM video_analysis_jobs`).Scan(&count); err != nil || count != 0 {
		t.Fatal("historical link autoqueued")
	}
	if err := db.QueryRow(`SELECT count(*) FROM media_items`).Scan(&count); err != nil || count != 1 {
		t.Fatal("historical media missing")
	}
	got, err := videomedia.GetLinkPreview(ctx, db, chatID, m.ID)
	if err != nil || got.State != "pending" || got.PostURL != linkPostA {
		t.Fatalf("historical preview missing: %+v %v", got, err)
	}
	m.Text = linkPostB
	if changed, err := SaveReferencedVideoMessage(ctx, db, chatID, m); err != nil || changed {
		t.Fatal("known parent overwritten")
	}
	got, err = videomedia.GetLinkPreview(ctx, db, chatID, m.ID)
	if err != nil || got.PostURL != linkPostA {
		t.Fatal("known preview changed")
	}
	// Legacy rows have no pending preview. Lazy explicit resolution is permitted
	// only for the current first post and cannot mint a new chat occurrence.
	if _, err := db.Exec(`DELETE FROM video_link_previews`); err != nil {
		t.Fatal(err)
	}
	preview := videomedia.LinkPreview{PostURL: linkPostB, State: "no_video"}
	if err := videomedia.SaveLinkPreview(ctx, db, chatID, m.ID, preview); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("wrong historical post accepted: %v", err)
	}
	preview.PostURL = linkPostA
	if err := videomedia.SaveLinkPreview(ctx, db, chatID, m.ID, preview); err != nil {
		t.Fatal(err)
	}
	if err := videomedia.SaveLinkPreview(ctx, db, 42, m.ID, preview); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("cross-chat lazy write: %v", err)
	}
	got, err = videomedia.GetLinkPreview(ctx, db, chatID, m.ID)
	if err != nil || got != preview {
		t.Fatalf("lazy preview: %+v %v", got, err)
	}
}

func TestIncomingLinkPreviewFailureRollsBackAll(t *testing.T) {
	db := setupMessageStoreTestDB(t)
	defer db.Close()
	if _, err := db.Exec(`CREATE TRIGGER fail_preview BEFORE INSERT ON video_link_previews BEGIN SELECT RAISE(ABORT,'fail'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := SaveIncomingMessage(context.Background(), db, linkMessage()); err == nil {
		t.Fatal("preview error ignored")
	}
	for _, table := range []string{"chats", "messages", "media_items", "video_link_previews", "video_analysis_jobs"} {
		var count int
		if err := db.QueryRow(`SELECT count(*) FROM ` + table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("partial transaction %s: %d %v", table, count, err)
		}
	}
}
