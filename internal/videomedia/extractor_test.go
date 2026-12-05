package videomedia

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProbeAndSampling(t *testing.T) {
	raw := []byte(`{"format":{"duration":"10.0","format_name":"mov,mp4"},"streams":[{"index":0,"codec_type":"video","width":1920,"height":1080,"avg_frame_rate":"25/1"},{"index":1,"codec_type":"audio"}]}`)
	duration, index, audio, err := parseProbe(raw, 120*time.Second)
	if err != nil || duration != 10 || index != 0 || !audio {
		t.Fatalf("probe %v %d %v %v", duration, index, audio, err)
	}
	pts := make([]float64, 250)
	for i := range pts {
		pts[i] = float64(i) / 25
	}
	indices, err := sampleFrameIndices(pts, 16)
	if err != nil || len(indices) != 16 || indices[0] != 0 || indices[len(indices)-1] != 249 {
		t.Fatalf("sampling %v %v", indices, err)
	}
	for i := 1; i < len(indices); i++ {
		if indices[i] <= indices[i-1] {
			t.Fatal("unordered or duplicate samples")
		}
	}
	for _, bad := range []string{`{}`, `{"format":{"duration":"NaN"}}`, strings.Replace(string(raw), `"10.0"`, `"121"`, 1), strings.Replace(string(raw), `1920`, `100000`, 1)} {
		if _, _, _, err := parseProbe([]byte(bad), 120*time.Second); err == nil {
			t.Fatalf("accepted probe %s", bad)
		}
	}
	if indices, err := sampleFrameIndices([]float64{0}, 16); err != nil || len(indices) != 1 || indices[0] != 0 {
		t.Fatalf("single frame %v %v", indices, err)
	}
}
func TestCappedOutputAndAudio(t *testing.T) {
	b := &cappedBuffer{max: 4}
	if _, err := b.Write([]byte("12345")); err == nil || b.b.Len() != 4 {
		t.Fatal("unbounded stdout")
	}
	b = &cappedBuffer{max: 4, discard: true}
	if n, err := b.Write([]byte("12345")); err != nil || n != 5 || b.b.Len() != 4 {
		t.Fatal("unbounded stderr")
	}
	if !silentPCM(make([]byte, 100)) || silentPCM([]byte{255, 127}) {
		t.Fatal("silence detection")
	}
	path := filepath.Join(t.TempDir(), "audio.wav")
	if err := writeWAV(path, []byte{0, 1, 2, 3}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) != 48 || string(raw[:4]) != "RIFF" {
		t.Fatal("WAV output")
	}
}
func TestExtractorValidation(t *testing.T) {
	if _, err := NewExtractor(Config{FFmpegPath: "ffmpeg", FFprobePath: "ffprobe"}); err == nil {
		t.Fatal("relative executables accepted")
	}
	if _, err := NewExtractor(Config{MaxFrames: 65}); err == nil {
		t.Fatal("unbounded frames accepted")
	}
	if _, err := NewExtractor(Config{MaxBytes: -1}); err == nil {
		t.Fatal("negative limit accepted")
	}
	e := &Extractor{config: DefaultConfig()}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := e.Extract(ctx, "anything"); !errors.Is(err, context.Canceled) {
		t.Fatalf("deadline: %v", err)
	}
	args := strings.Join(mediaInputArgs("/safe/input"), " ")
	if !strings.Contains(args, "-protocol_whitelist file,pipe") || !strings.Contains(args, "-format_whitelist mov,matroska,webm,avi") {
		t.Fatal("missing demuxer/protocol restrictions")
	}
}

// Opt-in local smoke tests do not install binaries or access the network.
func TestLocalFFmpeg(t *testing.T) {
	if os.Getenv("GOOBY_VIDEO_LOCAL_TEST") != "1" {
		t.Skip("set GOOBY_VIDEO_LOCAL_TEST=1 for synthetic local ffmpeg smoke")
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg missing")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe missing")
	}
	for _, audio := range []string{"none", "silent", "tone"} {
		t.Run(audio, func(t *testing.T) {
			root := t.TempDir()
			input := filepath.Join(root, "clip.mp4")
			args := []string{"-nostdin", "-v", "error", "-f", "lavfi", "-i", "color=c=blue:s=96x64:r=10:d=1"}
			if audio == "silent" {
				args = append(args, "-f", "lavfi", "-i", "anullsrc=r=16000:cl=mono")
			}
			if audio == "tone" {
				args = append(args, "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=16000")
			}
			args = append(args, "-t", "1", "-c:v", "mpeg4", "-threads", "1")
			if audio != "none" {
				args = append(args, "-c:a", "aac")
			}
			args = append(args, "-y", input)
			if out, err := exec.Command(ffmpeg, args...).CombinedOutput(); err != nil {
				t.Fatalf("create fixture: %v %s", err, out)
			}
			before, err := os.ReadFile(input)
			if err != nil {
				t.Fatal(err)
			}
			hash := sha256.Sum256(before)
			config := DefaultConfig()
			config.FFmpegPath = ffmpeg
			config.FFprobePath = ffprobe
			config.TempRoot = root
			config.MaxFrames = 4
			e, err := NewExtractor(config)
			if err != nil {
				t.Fatal(err)
			}
			result, err := e.Extract(context.Background(), input)
			if err != nil {
				t.Fatal(err)
			}
			defer result.Cleanup()
			if len(result.Frames) != 4 || result.ContentHash != hex.EncodeToString(hash[:]) {
				t.Fatalf("bad result %+v", result)
			}
			want := map[string]string{"none": "none", "silent": "silent", "tone": "available"}[audio]
			if result.AudioStatus != want {
				t.Fatalf("audio status %s want %s", result.AudioStatus, want)
			}
			for i, f := range result.Frames {
				if i > 0 && f.Timestamp <= result.Frames[i-1].Timestamp {
					t.Fatal("unordered frames")
				}
				info, err := os.Stat(f.Path)
				if err != nil || info.Mode().Perm() != 0600 || info.Size() > 2<<20 {
					t.Fatalf("frame safety %v %v", info, err)
				}
			}
			info, err := os.Stat(result.dir)
			if err != nil || info.Mode().Perm() != 0700 {
				t.Fatal("private directory permissions")
			}
			if audio == "tone" {
				raw, err := os.ReadFile(result.AudioPath)
				if err != nil || len(raw) < 44 || string(raw[8:12]) != "WAVE" {
					t.Fatal("missing WAV")
				}
			}
			encoded, _ := json.Marshal(result)
			if bytes.Contains(encoded, []byte(root)) {
				t.Fatal("local paths leaked in JSON")
			}
			if err := result.Cleanup(); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(result.dir); !os.IsNotExist(err) {
				t.Fatal("temp files remain")
			}
			after, err := os.ReadFile(input)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("original modified")
			}
			config.MaxBytes = 1
			e, _ = NewExtractor(config)
			if _, err := e.Extract(context.Background(), input); err == nil {
				t.Fatal("oversize accepted")
			}
			config.MaxBytes = 20 << 20
			config.MaxDuration = time.Millisecond
			e, _ = NewExtractor(config)
			if _, err := e.Extract(context.Background(), input); err == nil {
				t.Fatal("long video accepted")
			}
			config.MaxDuration = 120 * time.Second
			e, _ = NewExtractor(config)
			manifest := filepath.Join(root, "playlist.mp4")
			if err := os.WriteFile(manifest, []byte("#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"file:///etc/passwd\"\nhttp://127.0.0.1:9/segment.ts\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := e.Extract(context.Background(), manifest); err == nil {
				t.Fatal("manifest accepted")
			}
		})
	}
}
