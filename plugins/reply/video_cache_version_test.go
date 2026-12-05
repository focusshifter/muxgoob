package reply

import (
	"context"
	"github.com/focusshifter/muxgoob/internal/videomedia"
	"github.com/focusshifter/muxgoob/registry"
	"github.com/tucnak/telebot"
	"strings"
	"testing"
)

func TestCompletedVideoCardKeepsCachedDetailsAfterPipelineChange(t *testing.T) {
	db := setupVideoAnalysisDB(t)
	storeVideoSource(t, db, 1, 2, "file", "unique")
	if _, e := db.Exec(`CREATE TABLE media_items(chat_id INTEGER,message_id INTEGER,type TEXT,file_id TEXT,file_unique_id TEXT,duration INTEGER);INSERT INTO media_items VALUES(1,2,'video','file','unique',1)`); e != nil {
		t.Fatal(e)
	}
	a := videomedia.Analysis{Completed: true, Summary: "old completed evidence", Duration: 1, Model: defaultVideoModel, PipelineVersion: "previous-model-pipeline", VisualObservations: []videomedia.VisualObservation{{Start: 0, End: 0, Text: "visible fixture"}}}
	o := videomedia.Occurrence{ChatID: 1, MessageID: 2, FileUniqueID: "unique"}
	if e := videomedia.NewStore(db).Save(context.Background(), o, strings.Repeat("c", 64), a); e != nil {
		t.Fatal(e)
	}
	registry.Config.VideoAnalysisModel = "openrouter:not-a-codex-route"
	registry.Config.VideoWhisperPath = "/uninstalled/whisper"
	if card := videoContextCard(db, 1, &telebot.Message{ID: 2}); !strings.Contains(card, a.Summary) {
		t.Fatalf("completed card disappeared: %s", card)
	}
	old := downloadVideoFile
	defer func() { downloadVideoFile = old }()
	downloadVideoFile = func(context.Context, videoSource, string) (string, string, error) {
		t.Fatal("cached evidence downloaded again")
		return "", "", nil
	}
	for _, allow := range []bool{false, true} {
		got, e := ensureVideoAnalysis(context.Background(), 1, 2, nil, allow)
		if e != nil || got == nil || got.PipelineVersion != a.PipelineVersion {
			t.Fatalf("old completed details inaccessible: %+v %v", got, e)
		}
	}
	var n int
	if e := db.QueryRow(`SELECT COUNT(*) FROM video_analysis_occurrences`).Scan(&n); e != nil || n != 1 {
		t.Fatal("cached-only retrieval mutated occurrence", n, e)
	}
}
