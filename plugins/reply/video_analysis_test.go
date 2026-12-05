package reply

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/focusshifter/muxgoob/database"
	"github.com/focusshifter/muxgoob/internal/videomedia"
	"github.com/focusshifter/muxgoob/registry"
	openai "github.com/sashabaranov/go-openai"
	"github.com/tucnak/telebot"
)

func setupVideoAnalysisDB(t *testing.T) *sql.DB {
	t.Helper()
	db, e := sql.Open("sqlite3", ":memory:")
	if e != nil {
		t.Fatal(e)
	}
	db.SetMaxOpenConns(1)
	if _, e = db.Exec(`CREATE TABLE messages(id INTEGER,chat_id INTEGER,data TEXT,PRIMARY KEY(chat_id,id));CREATE TABLE plugin_settings(id INTEGER PRIMARY KEY,chat_id INTEGER,plugin_name TEXT,key TEXT,value TEXT);`); e != nil {
		t.Fatal(e)
	}
	if e = videomedia.EnsureSchema(db); e != nil {
		t.Fatal(e)
	}
	oldDB, oldSQLite, oldConfig := database.DB, sqliteDb, registry.Config
	database.DB = db
	sqliteDb = db
	registry.Config.VideoAnalysisEnabled = true
	registry.Config.VideoAnalysisModel = defaultVideoModel
	t.Cleanup(func() { database.DB = oldDB; sqliteDb = oldSQLite; registry.Config = oldConfig; db.Close() })
	return db
}
func storeVideoSource(t *testing.T, db *sql.DB, chat int64, id int, file, unique string) {
	t.Helper()
	m := telebot.Message{ID: id, Chat: &telebot.Chat{ID: chat}, Video: &telebot.Video{File: telebot.File{FileID: file, FileUniqueID: unique}, Duration: 2}}
	b, e := json.Marshal(m)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec(`INSERT INTO messages(id,chat_id,data) VALUES(?,?,?)`, id, chat, string(b)); e != nil {
		t.Fatal(e)
	}
}

func TestVideoAnalysisGlobalByteCacheKeepsChatOccurrenceBoundary(t *testing.T) {
	db := setupVideoAnalysisDB(t)
	storeVideoSource(t, db, 11, 7, "a", "ua")
	storeVideoSource(t, db, 22, 7, "b", "ub")
	storeVideoSource(t, db, 33, 7, "c", "uc")
	oldDownload, oldExtract, oldComplete := downloadVideoFile, extractVideoFile, completeVideoVision
	t.Cleanup(func() {
		downloadVideoFile = oldDownload
		extractVideoFile = oldExtract
		completeVideoVision = oldComplete
	})
	downloads, extractions, calls := 0, 0, 0
	content := []byte("identical actual byte fixture")
	h := sha256.Sum256(content)
	hash := hex.EncodeToString(h[:])
	downloadVideoFile = func(_ context.Context, _ videoSource, dir string) (string, string, error) {
		downloads++
		p := filepath.Join(dir, "video")
		e := os.WriteFile(p, content, 0600)
		return p, hash, e
	}
	frame := filepath.Join(t.TempDir(), "frame.jpg")
	f, e := os.Create(frame)
	if e != nil {
		t.Fatal(e)
	}
	if e = jpeg.Encode(f, image.NewRGBA(image.Rect(0, 0, 32, 32)), nil); e != nil {
		t.Fatal(e)
	}
	f.Close()
	extractVideoFile = func(context.Context, videoSettings, string, string) (*videomedia.Extraction, error) {
		extractions++
		return &videomedia.Extraction{Duration: 2, Frames: []videomedia.Frame{{Timestamp: 0, Path: frame}}, ContentHash: hash, Coverage: videomedia.Coverage{FrameTimestamps: []float64{0}}}, nil
	}
	completeVideoVision = func(_ context.Context, req openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
		calls++
		if req.Model != defaultVideoModel || len(req.Messages[1].MultiContent) != 3 {
			t.Error("actual image payload missing")
		}
		return openai.ChatCompletionResponse{ID: "mock-fixture-only", Choices: []openai.ChatCompletionChoice{{Message: openai.ChatCompletionMessage{Content: `{"summary":"Тёмный кадр","observations":[{"start_frame":0,"end_frame":0,"text":"Тёмный кадр"}]}`}, FinishReason: openai.FinishReasonStop}}}, nil
	}
	for _, chat := range []int64{11, 22} {
		a, e := ensureVideoAnalysis(context.Background(), chat, 7, nil, true)
		if e != nil || a == nil || a.Summary != "Тёмный кадр" {
			t.Fatalf("chat %d: %+v %v", chat, a, e)
		}
	}
	if downloads != 2 || extractions != 1 || calls != 1 {
		t.Fatalf("byte equality did not deduplicate computation: downloads=%d extraction=%d model=%d", downloads, extractions, calls)
	}
	var n int
	if e = db.QueryRow(`SELECT COUNT(*) FROM video_analysis_cache`).Scan(&n); e != nil || n != 1 {
		t.Fatalf("shared records=%d: %v", n, e)
	}
	if e = db.QueryRow(`SELECT COUNT(*) FROM video_analysis_occurrences`).Scan(&n); e != nil || n != 2 {
		t.Fatalf("occurrences=%d: %v", n, e)
	}
	if _, e = ensureVideoAnalysis(context.Background(), 33, 7, nil, false); e == nil {
		t.Fatal("unlinked third chat read a global cached file")
	}
	if downloads != 2 {
		t.Fatal("read-only lookup downloaded media")
	}
	if _, e = ensureVideoAnalysis(context.Background(), 22, 7, nil, false); e != nil {
		t.Fatal(e)
	}
	if downloads != 2 || calls != 1 {
		t.Fatal("cached scoped lookup did external work")
	}
	registry.Config.VideoAnalysisModel = "openrouter:google/gemini-3-flash"
	if _, e = ensureVideoAnalysis(context.Background(), 33, 7, nil, true); e == nil || !strings.Contains(e.Error(), "Codex") {
		t.Fatal("paid router accepted", e)
	}
	if downloads != 2 || calls != 1 {
		t.Fatal("invalid paid route caused work")
	}
}

func TestVideoSpeechTimestampsAndMissingEvidence(t *testing.T) {
	good := []byte(`{"transcription":[{"offsets":{"from":0,"to":500},"text":" hello "},{"offsets":{"from":500,"to":1000},"text":"world"}]}`)
	s, e := parseWhisperVideo(good, 1)
	if e != nil || len(s) != 2 || s[0].Text != " hello " || s[1].Start != 0.5 {
		t.Fatalf("ASR changed source: %+v %v", s, e)
	}
	for _, bad := range []string{`{"transcription":[{"text":"missing time"}]}`, `{"transcription":[{"offsets":{"from":0,"to":99999},"text":"beyond clip"}]}`} {
		if _, e = parseWhisperVideo([]byte(bad), 1); e == nil {
			t.Error("invalid ASR evidence accepted")
		}
	}
	if got, status := transcribeVideo(context.Background(), videoSettings{}, "absent", 1, t.TempDir()); got != nil || status != "unavailable" {
		t.Fatal("missing local model fabricated speech")
	}
}
func TestVideoVisionRejectsUnseenTimestampsAndIncompleteResponses(t *testing.T) {
	old := completeVideoVision
	t.Cleanup(func() { completeVideoVision = old })
	p := filepath.Join(t.TempDir(), "f.jpg")
	if e := os.WriteFile(p, []byte("unit frame bytes; not a live fixture"), 0600); e != nil {
		t.Fatal(e)
	}
	e := &videomedia.Extraction{Duration: 3, Frames: []videomedia.Frame{{Timestamp: 0, Path: p}}}
	for _, raw := range []string{`{"summary":"x","observations":[{"start_frame":1,"end_frame":1,"text":"unsampled"}]}`, `{"summary":"x","observations":[]}`, `{"summary":"x","observations":[{"start_frame":0,"end_frame":0,"text":"x"}],"extra":"not allowed"}`} {
		completeVideoVision = func(context.Context, openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
			return openai.ChatCompletionResponse{Choices: []openai.ChatCompletionChoice{{Message: openai.ChatCompletionMessage{Content: raw}, FinishReason: openai.FinishReasonStop}}}, nil
		}
		if _, err := describeVideoFrames(context.Background(), defaultVideoModel, e, nil, "no_audio"); err == nil {
			t.Error("malformed or unsampled description accepted")
		}
	}
	completeVideoVision = func(context.Context, openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
		return openai.ChatCompletionResponse{}, errors.New("provider timeout with secret URL")
	}
	if _, err := describeVideoFrames(context.Background(), defaultVideoModel, e, nil, "unavailable"); err == nil || strings.Contains(err.Error(), "secret URL") {
		t.Fatal("provider failure not redacted")
	}
}
