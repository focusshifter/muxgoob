package reply

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/focusshifter/muxgoob/database"
	"github.com/focusshifter/muxgoob/internal/videomedia"
	"github.com/focusshifter/muxgoob/registry"
	openai "github.com/sashabaranov/go-openai"
	"github.com/tucnak/telebot"
)

func automaticVideoTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, e := sql.Open("sqlite3", ":memory:")
	if e != nil {
		t.Fatal(e)
	}
	db.SetMaxOpenConns(1)
	_, e = db.Exec(`CREATE TABLE users(id INTEGER PRIMARY KEY,username TEXT,first_name TEXT,last_name TEXT,data TEXT);CREATE TABLE chats(id INTEGER PRIMARY KEY,type TEXT,title TEXT,username TEXT,first_name TEXT,last_name TEXT,data TEXT);CREATE TABLE messages(id INTEGER,chat_id INTEGER,sender_id INTEGER,reply_to_message_id INTEGER,forward_from_id INTEGER,forward_from_chat_id INTEGER,forward_date INTEGER,edit_date INTEGER,media_group_id TEXT,author_signature TEXT,unixtime INTEGER,text TEXT,caption TEXT,data TEXT,PRIMARY KEY(id,chat_id));CREATE TABLE message_entities(message_id INTEGER,chat_id INTEGER,type TEXT,offset INTEGER,length INTEGER,url TEXT,user_id INTEGER,language TEXT,is_caption BOOLEAN);CREATE TABLE media_items(message_id INTEGER,chat_id INTEGER,type TEXT,file_id TEXT,file_unique_id TEXT,width INTEGER,height INTEGER,duration INTEGER,file_name TEXT,mime_type TEXT,file_size INTEGER,thumb_file_id TEXT,data TEXT);CREATE TABLE plugin_settings(id INTEGER PRIMARY KEY,chat_id INTEGER,plugin_name TEXT,key TEXT,value TEXT);`)
	if e != nil {
		t.Fatal(e)
	}
	if e = videomedia.EnsureSchema(db); e != nil {
		t.Fatal(e)
	}
	return db
}

func TestCaptionlessVideoUploadsAutomaticallyPopulateCacheWithoutReply(t *testing.T) {
	db := automaticVideoTestDB(t)
	defer db.Close()
	oldDB, oldSQL, oldCfg := database.DB, sqliteDb, registry.Config
	database.DB = db
	registry.Config.VideoAnalysisEnabled = true
	registry.Config.VideoAnalysisModel = defaultVideoModel
	defer func() { database.DB = oldDB; sqliteDb = oldSQL; registry.Config = oldCfg }()
	oldD, oldE, oldC := downloadVideoFile, extractVideoFile, completeVideoVision
	defer func() { downloadVideoFile = oldD; extractVideoFile = oldE; completeVideoVision = oldC }()
	content := []byte("byte-identical captionless automatic fixture")
	h := sha256.Sum256(content)
	hash := hex.EncodeToString(h[:])
	downloads, extracts, calls := 0, 0, 0
	frame := filepath.Join(t.TempDir(), "f.jpg")
	f, e := os.Create(frame)
	if e != nil {
		t.Fatal(e)
	}
	if e = jpeg.Encode(f, image.NewRGBA(image.Rect(0, 0, 16, 16)), nil); e != nil {
		t.Fatal(e)
	}
	f.Close()
	downloadVideoFile = func(ctx context.Context, s videoSource, dir string) (string, string, error) {
		downloads++
		p := filepath.Join(dir, "input")
		return p, hash, os.WriteFile(p, content, 0600)
	}
	extractVideoFile = func(context.Context, videoSettings, string, string) (*videomedia.Extraction, error) {
		extracts++
		return &videomedia.Extraction{Duration: 3, ContentHash: hash, Frames: []videomedia.Frame{{Timestamp: 0, Path: frame}}, Coverage: videomedia.Coverage{FrameTimestamps: []float64{0}}}, nil
	}
	completeVideoVision = func(context.Context, openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
		calls++
		return openai.ChatCompletionResponse{Choices: []openai.ChatCompletionChoice{{Message: openai.ChatCompletionMessage{Content: `{"summary":"automatic fixture","observations":[{"start_frame":0,"end_frame":0,"text":"fixture"}]}`}, FinishReason: openai.FinishReasonStop}}}, nil
	}
	p := &ReplyPlugin{}
	p.Start(nil)
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		p.Shutdown(ctx)
	}()
	for i, kind := range []string{"video", "note", "document", "animation"} {
		m := &telebot.Message{ID: i + 1, Chat: &telebot.Chat{ID: 42}, Sender: &telebot.User{ID: 9}}
		file := telebot.File{FileID: kind, FileUniqueID: "unique-" + kind, FileSize: len(content)}
		switch kind {
		case "video":
			m.Video = &telebot.Video{File: file, Duration: 3}
		case "note":
			m.VideoNote = &telebot.VideoNote{File: file, Duration: 3}
		case "document":
			m.Document = &telebot.Document{File: file, MIME: "video/mp4"}
		case "animation":
			m.Animation = &telebot.Animation{File: file, MIME: "video/mp4", Duration: 3}
		}
		if _, e = database.SaveIncomingMessage(context.Background(), db, m); e != nil {
			t.Fatal(e)
		}
	}
	deadline := time.Now().Add(10 * time.Second)
	done := 0
	for time.Now().Before(deadline) {
		if e = db.QueryRow(`SELECT COUNT(*) FROM video_analysis_jobs WHERE status='done'`).Scan(&done); e != nil {
			t.Fatal(e)
		}
		if done == 4 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	p.Shutdown(ctx)
	if done != 4 || downloads != 4 || extracts != 1 || calls != 1 {
		t.Fatalf("automatic uploads not processed once per bytes: done=%d downloads=%d extracts=%d calls=%d", done, downloads, extracts, calls)
	}
	for i := 1; i <= 4; i++ {
		card := videoContextCard(db, 42, &telebot.Message{ID: i})
		if !strings.Contains(card, "automatic fixture") || !strings.Contains(card, "getVideoDetails") {
			t.Fatal("automatic compact card missing", card)
		}
	}
}
