package reply

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/focusshifter/muxgoob/registry"
	openai "github.com/sashabaranov/go-openai"
)

// Explicit opt-in: real local extraction/Whisper and real subscription vision,
// isolated SQLite + local fixture injection instead of Telegram download/send.
func TestVideoCodexLive(t *testing.T) {
	fixture := os.Getenv("GOOBY_VIDEO_SMOKE_FILE")
	if fixture == "" {
		t.Skip("set GOOBY_VIDEO_SMOKE_FILE for the real unpublished video probe")
	}
	output := os.Getenv("GOOBY_VIDEO_SMOKE_OUTPUT")
	if output == "" {
		t.Fatal("private smoke output directory required")
	}
	if e := os.MkdirAll(output, 0700); e != nil {
		t.Fatal(e)
	}
	save := func(name string, value any) {
		b, e := json.MarshalIndent(value, "", "  ")
		if e != nil {
			t.Fatal(e)
		}
		if e = os.WriteFile(filepath.Join(output, name), b, 0600); e != nil {
			t.Fatal(e)
		}
	}
	db := setupVideoAnalysisDB(t)
	registry.Config.VideoWhisperPath = os.Getenv("GOOBY_VIDEO_WHISPER_BIN")
	registry.Config.VideoWhisperModelPath = os.Getenv("GOOBY_VIDEO_WHISPER_MODEL")
	if m := os.Getenv("GOOBY_VIDEO_SMOKE_MODEL"); m != "" {
		registry.Config.VideoAnalysisModel = m
	}
	if registry.Config.VideoWhisperPath == "" || registry.Config.VideoWhisperModelPath == "" {
		t.Fatal("real local speech binary and model required")
	}
	storeVideoSource(t, db, 11, 7, "local-fixture-1", "local-unique-1")
	storeVideoSource(t, db, 22, 9, "local-fixture-2", "local-unique-2")
	oldDownload, oldComplete := downloadVideoFile, completeVideoVision
	t.Cleanup(func() { downloadVideoFile = oldDownload; completeVideoVision = oldComplete })
	calls := 0
	completeVideoVision = func(ctx context.Context, req openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
		calls++
		save("input-data.json", json.RawMessage(req.Messages[1].MultiContent[0].Text))
		r, e := realCompleteVideoVision(ctx, req)
		save("provider-response.json", r)
		if e != nil {
			save("provider-error.json", map[string]string{"error": e.Error()})
		}
		return r, e
	}
	downloadVideoFile = func(ctx context.Context, _ videoSource, dir string) (string, string, error) {
		in, e := os.Open(fixture)
		if e != nil {
			return "", "", e
		}
		defer in.Close()
		p := filepath.Join(dir, "fixture.mp4")
		out, e := os.Create(p)
		if e != nil {
			return "", "", e
		}
		h := sha256.New()
		n, e := io.Copy(io.MultiWriter(out, h), io.LimitReader(in, maxVideoBytes+1))
		out.Close()
		if e != nil || n <= 0 || n > maxVideoBytes {
			return "", "", os.ErrInvalid
		}
		return p, hex.EncodeToString(h.Sum(nil)), nil
	}
	started := time.Now()
	a, e := ensureVideoAnalysis(context.Background(), 11, 7, nil, true)
	if e != nil {
		t.Fatal(e)
	}
	elapsed := time.Since(started)
	save("analysis.json", a)
	if a.Coverage.AudioStatus != "transcribed" || len(a.TranscriptSegments) == 0 {
		t.Fatal("real speech was not transcribed")
	}
	for _, want := range strings.Split(os.Getenv("GOOBY_VIDEO_SMOKE_EXPECT"), ",") {
		if want != "" {
			raw, _ := json.Marshal(a.VisualObservations)
			if !strings.Contains(strings.ToLower(string(raw)), strings.ToLower(want)) {
				t.Errorf("visual-only fixture fact missing: %q", want)
			}
		}
	}
	second, e := ensureVideoAnalysis(context.Background(), 22, 9, nil, true)
	if e != nil {
		t.Fatal(e)
	}
	if second.Summary != a.Summary || calls != 1 {
		t.Fatal("byte-identical cross-chat fixture did not reuse actual analysis")
	}
	save("provenance.json", map[string]any{"local_fixture": fixture, "telegram_download_mocked": true, "production_database_opened": false, "telegram_messages_sent": 0, "real_whisper": true, "real_codex": true, "model_calls": calls, "second_chat_reused_content": true, "elapsed_seconds": elapsed.Seconds(), "model": a.Model})
	t.Logf("real video analysis %.2fs model=%s transcript_segments=%d frame_samples=%d calls=%d; cross-chat same-byte reuse verified", elapsed.Seconds(), a.Model, len(a.TranscriptSegments), len(a.Coverage.FrameTimestamps), calls)
}
