package reply

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/focusshifter/muxgoob/internal/videomedia"
	"github.com/tucnak/telebot"
	"testing"
	"time"
)

func TestVideoQueueDoesNotDownloadWhileAnalysisSlotBusy(t *testing.T) {
	db := setupVideoAnalysisDB(t)
	storeVideoSource(t, db, 1, 2, "f", "u")
	old := downloadVideoFile
	defer func() { downloadVideoFile = old }()
	downloads := 0
	downloadVideoFile = func(context.Context, videoSource, string) (string, string, error) {
		downloads++
		return "", "", errors.New("download should not start")
	}
	videoAnalysisSlot <- struct{}{}
	defer func() { <-videoAnalysisSlot }()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, e := ensureVideoAnalysis(ctx, 1, 2, nil, true)
	if downloads != 0 || !errors.Is(e, context.DeadlineExceeded) {
		t.Fatalf("waiting video allocated download: downloads=%d err=%v", downloads, e)
	}
}

func TestVideoGlobalCacheHitRejectsSourceEditedDuringDownload(t *testing.T) {
	db := setupVideoAnalysisDB(t)
	storeVideoSource(t, db, 1, 2, "old", "old-u")
	h := sha256.Sum256([]byte("old actual byte fixture"))
	hash := hex.EncodeToString(h[:])
	version := videoPipelineVersion(1)
	a := videomedia.Analysis{Completed: true, Summary: "old clip", Duration: 1, Model: defaultVideoModel, PipelineVersion: version, VisualObservations: []videomedia.VisualObservation{{Start: 0, End: 0, Text: "old frame"}}}
	if e := videomedia.NewStore(db).PutAnalysis(context.Background(), hash, a); e != nil {
		t.Fatal(e)
	}
	old := downloadVideoFile
	defer func() { downloadVideoFile = old }()
	downloadVideoFile = func(context.Context, videoSource, string) (string, string, error) {
		m := telebot.Message{ID: 2, Video: &telebot.Video{File: telebot.File{FileID: "new", FileUniqueID: "new-u"}}}
		raw, _ := json.Marshal(m)
		if _, e := db.Exec(`UPDATE messages SET data=? WHERE chat_id=1 AND id=2`, string(raw)); e != nil {
			t.Fatal(e)
		}
		return "not-read-on-a-cache-hit", hash, nil
	}
	if got, e := ensureVideoAnalysis(context.Background(), 1, 2, nil, true); e == nil || got != nil {
		t.Fatal("returned old cached video after source changed")
	}
	var n int
	if e := db.QueryRow(`SELECT COUNT(*) FROM video_analysis_occurrences`).Scan(&n); e != nil || n != 0 {
		t.Fatal("stale cache linked", n, e)
	}
}
