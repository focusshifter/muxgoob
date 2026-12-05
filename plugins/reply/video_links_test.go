package reply

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/focusshifter/muxgoob/database"
	"github.com/focusshifter/muxgoob/internal/fixupx"
	"github.com/focusshifter/muxgoob/internal/videomedia"
	"github.com/focusshifter/muxgoob/registry"
	openai "github.com/sashabaranov/go-openai"
	"github.com/tucnak/telebot"
)

func TestFixupXAutomaticContextAndSharedVideoNeverMixPostText(t *testing.T) {
	db := automaticVideoTestDB(t)
	defer db.Close()
	oldDB, oldSQL, oldCfg := database.DB, sqliteDb, registry.Config
	database.DB = db
	registry.Config.VideoAnalysisEnabled = true
	registry.Config.VideoAnalysisModel = defaultVideoModel
	defer func() { database.DB = oldDB; sqliteDb = oldSQL; registry.Config = oldCfg }()
	oldF, oldD, oldE, oldC := fetchFixupXPreview, downloadVideoFile, extractVideoFile, completeVideoVision
	defer func() {
		fetchFixupXPreview = oldF
		downloadVideoFile = oldD
		extractVideoFile = oldE
		completeVideoVision = oldC
	}()
	content := []byte("shared actual bytes fixture")
	h := sha256.Sum256(content)
	hash := hex.EncodeToString(h[:])
	fetches, downloads, calls := 0, 0, 0
	fetchFixupXPreview = func(ctx context.Context, u string) (fixupx.Preview, error) {
		fetches++
		return fixupx.Preview{URL: u, Title: "author", Description: "POST-PRIVATE-" + u, VideoURL: "https://video.twimg.com/example.mp4"}, nil
	}
	downloadVideoFile = func(ctx context.Context, s videoSource, dir string) (string, string, error) {
		downloads++
		if s.PostURL == "" || s.MediaURL != "https://video.twimg.com/example.mp4" {
			t.Error("unresolved preview reached downloader")
		}
		p := filepath.Join(dir, "input")
		return p, hash, os.WriteFile(p, content, 0600)
	}
	frame := filepath.Join(t.TempDir(), "f.jpg")
	f, e := os.Create(frame)
	if e != nil {
		t.Fatal(e)
	}
	if e = jpeg.Encode(f, image.NewRGBA(image.Rect(0, 0, 16, 16)), nil); e != nil {
		t.Fatal(e)
	}
	f.Close()
	extractVideoFile = func(context.Context, videoSettings, string, string) (*videomedia.Extraction, error) {
		return &videomedia.Extraction{Duration: 3, ContentHash: hash, Frames: []videomedia.Frame{{Timestamp: 0, Path: frame}}, Coverage: videomedia.Coverage{FrameTimestamps: []float64{0}}}, nil
	}
	completeVideoVision = func(ctx context.Context, r openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
		calls++
		b, _ := json.Marshal(r)
		if strings.Contains(string(b), "POST-PRIVATE-") {
			t.Error("post text leaked into shared perception")
		}
		return openai.ChatCompletionResponse{Choices: []openai.ChatCompletionChoice{{Message: openai.ChatCompletionMessage{Content: `{"summary":"clip-only","observations":[{"start_frame":0,"end_frame":0,"text":"fixture"}]}`}, FinishReason: openai.FinishReasonStop}}}, nil
	}
	p := &ReplyPlugin{}
	p.Start(nil)
	defer p.Shutdown(context.Background())
	for i, u := range []string{"https://fixupx.com/alice/status/111", "https://fixupx.com/bob/status/222"} {
		m := &telebot.Message{ID: 1, Chat: &telebot.Chat{ID: int64(42 + i)}, Text: u}
		if _, e = database.SaveIncomingMessage(context.Background(), db, m); e != nil {
			t.Fatal(e)
		}
	}
	done := 0
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if e = db.QueryRow(`SELECT COUNT(*) FROM video_analysis_jobs WHERE status='done'`).Scan(&done); e != nil {
			t.Fatal(e)
		}
		if done == 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	p.Shutdown(context.Background())
	if done != 2 || calls != 1 || fetches != 2 || downloads != 2 {
		t.Fatal("wrong automatic/cache counts", done, calls, fetches, downloads)
	}
	for i, u := range []string{"https://fixupx.com/alice/status/111", "https://fixupx.com/bob/status/222"} {
		chat := int64(42 + i)
		card := videoContextCard(db, chat, &telebot.Message{ID: 1, Text: u})
		if !strings.Contains(card, "POST-PRIVATE-"+u) || !strings.Contains(card, "clip-only") {
			t.Fatal("missing post+video context", card)
		}
		a, e := videomedia.NewStore(db).GetLatestForMessage(context.Background(), videomedia.Occurrence{ChatID: chat, MessageID: 1, FileUniqueID: videomedia.LinkUniqueID(u)})
		if e != nil {
			t.Fatal(e)
		}
		b, _ := json.Marshal(a)
		if strings.Contains(string(b), "POST-PRIVATE-") {
			t.Fatal("post text contaminated global analysis")
		}
	}
}

func TestFixupXPostDetailsAreScopedAndLossless(t *testing.T) {
	db := automaticVideoTestDB(t)
	defer db.Close()
	old := sqliteDb
	sqliteDb = db
	defer func() { sqliteDb = old }()
	u := "https://fixupx.com/alice/status/111"
	m := &telebot.Message{ID: 1, Chat: &telebot.Chat{ID: 42}, Text: u}
	if _, e := database.SaveIncomingMessage(context.Background(), db, m); e != nil {
		t.Fatal(e)
	}
	text := strings.Repeat("Я\n\x00☃", 1600) + "UNLOST-TAIL"
	if e := videomedia.SaveLinkPreview(context.Background(), db, 42, 1, videomedia.LinkPreview{PostURL: u, Title: "author", Description: text, State: "no_video"}); e != nil {
		t.Fatal(e)
	}
	full := ""
	offset := 0
	for i := 0; i < 100; i++ {
		s, e := storedVideoPostDetails(context.Background(), db, 42, videoDetailsArgs{MessageID: 1, Offset: offset, Limit: 50})
		if e != nil {
			t.Fatal(e)
		}
		if len(s) > videomedia.MaxDetailsBytes {
			t.Fatal("post envelope over budget")
		}
		var page videoPostPage
		if e = json.Unmarshal([]byte(s), &page); e != nil {
			t.Fatal(e)
		}
		full += strings.Join(page.Chunks, "")
		if !page.HasMore {
			break
		}
		if page.NextOffset <= offset {
			t.Fatal("post cursor stuck")
		}
		offset = page.NextOffset
	}
	if full != text {
		t.Fatal("post description tail/Unicode lost")
	}
	if _, e := storedVideoPostDetails(context.Background(), db, 43, videoDetailsArgs{MessageID: 1, Limit: 20}); e == nil {
		t.Fatal("cross-chat post disclosure")
	}
}
