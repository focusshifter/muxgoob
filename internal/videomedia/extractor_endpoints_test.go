package videomedia

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestDecodedFrameSampling(t *testing.T) {
	for _, tc := range []struct {
		pts  []float64
		max  int
		want []int
	}{
		{[]float64{0}, 1, []int{0}},
		{[]float64{0, 0.001}, 2, []int{0, 1}},
		{[]float64{0, 1, 1.04, 1.08, 10}, 4, []int{0, 3, 4}},
		{[]float64{0, 0}, 16, []int{0, 1}},
	} {
		got, err := sampleFrameIndices(tc.pts, tc.max)
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("%v/%d: %v %v want %v", tc.pts, tc.max, got, err, tc.want)
		}
	}
	if _, err := sampleFrameIndices([]float64{0, 1}, 1); err == nil {
		t.Fatal("silently omitted last endpoint")
	}
	if _, err := NewExtractor(Config{MaxFrames: 17}); err == nil {
		t.Fatal("accepted >16 frames")
	}
	for _, raw := range []string{`{}`, `{"frames":[{}]}`, `{"frames":[{"best_effort_timestamp_time":"NaN"}]}`, `{"frames":[{"best_effort_timestamp_time":"121"}]}`, `{"frames":[{"best_effort_timestamp_time":"1"},{"best_effort_timestamp_time":"0"}]}`} {
		if _, err := decodedFramePTS([]byte(raw), 120*time.Second); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	excessive := `{"frames":[` + strings.Repeat(`{"best_effort_timestamp_time":"0"},`, 65536) + `{"best_effort_timestamp_time":"0"}]}`
	if _, err := decodedFramePTS([]byte(excessive), 120*time.Second); err == nil {
		t.Fatal("excessive decoded frames accepted")
	}
}

// VFR fixture holds the penultimate green frame for most of the clip, then
// emits a single blue last frame. Duration-epsilon/average-rate seeks miss blue.
// Lossless RGB encoding makes the first/last visual identity independent of PTS.
func TestLocalDecodedEndpoints(t *testing.T) {
	if os.Getenv("GOOBY_VIDEO_LOCAL_TEST") != "1" {
		t.Skip("set GOOBY_VIDEO_LOCAL_TEST=1")
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Fatal(err)
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	colors := []color.RGBA{{255, 0, 0, 255}, {0, 255, 0, 255}, {0, 0, 255, 255}}
	for i, c := range colors {
		img := image.NewRGBA(image.Rect(0, 0, 32, 24))
		for y := 0; y < 24; y++ {
			for x := 0; x < 32; x++ {
				img.SetRGBA(x, y, c)
			}
		}
		f, err := os.Create(filepath.Join(root, fmt.Sprintf("%d.png", i)))
		if err != nil {
			t.Fatal(err)
		}
		if err := png.Encode(f, img); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, expr string
		count, max int
		want       []float64
	}{
		{"vfr", "if(eq(N,0),0,if(eq(N,1),1,1001))", 3, 16, []float64{0, 0.001, 1.001}},
		{"short", "N", 2, 2, []float64{0, 0.001}},
		{"single", "N", 1, 1, []float64{0}},
		{"one-budget", "N", 2, 1, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := filepath.Join(root, tc.name+".mkv")
			args := []string{"-nostdin", "-v", "error", "-framerate", "1000", "-i", filepath.Join(root, "%d.png"), "-vf", "settb=1/1000,setpts='" + tc.expr + "'", "-frames:v", fmt.Sprint(tc.count), "-vsync", "0", "-c:v", "ffv1", "-threads", "1", "-y", input}
			if out, err := exec.Command(ffmpeg, args...).CombinedOutput(); err != nil {
				t.Fatalf("fixture: %v %s", err, out)
			}
			c := DefaultConfig()
			c.FFmpegPath = ffmpeg
			c.FFprobePath = ffprobe
			c.TempRoot = root
			c.MaxFrames = tc.max
			c.Deadline = 40 * time.Second
			c.ExtractAudio = false
			e, err := NewExtractor(c)
			if err != nil {
				t.Fatal(err)
			}
			result, err := e.Extract(context.Background(), input)
			if tc.want == nil {
				if err == nil {
					result.Cleanup()
					t.Fatal("MaxFrames=1 silently omitted endpoint")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer result.Cleanup()
			if len(result.Frames) != len(tc.want) {
				t.Fatalf("frames %v want %v", result.Frames, tc.want)
			}
			for i, frame := range result.Frames {
				if math.Abs(frame.Timestamp-tc.want[i]) > 0.000001 {
					t.Fatalf("PTS[%d]=%v want %v", i, frame.Timestamp, tc.want[i])
				}
				if result.Coverage.FrameTimestamps[i] != frame.Timestamp {
					t.Fatal("coverage PTS mismatch")
				}
				f, err := os.Open(frame.Path)
				if err != nil {
					t.Fatal(err)
				}
				img, err := jpeg.Decode(f)
				f.Close()
				if err != nil {
					t.Fatal(err)
				}
				r, g, b, _ := img.At(16, 12).RGBA()
				channels := []uint32{r, g, b}
				if channels[i] < 50000 {
					t.Fatalf("frame %d color %v", i, channels)
				}
				for j, v := range channels {
					if j != i && v > 10000 {
						t.Fatalf("frame %d color %v", i, channels)
					}
				}
			}
			entries, err := os.ReadDir(result.dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != len(result.Frames)+1 {
				t.Fatalf("unbounded extra disk output: %v", entries)
			}
			if tc.name == "vfr" {
				// A command can exit successfully but omit the required last JPEG.
				// Do not turn that into partial-success visual evidence.
				fake := filepath.Join(root, "only-first.sh")
				script := fmt.Sprintf("#!/bin/sh\ncp %q frame-000.jpg\n", result.Frames[0].Path)
				if err := os.WriteFile(fake, []byte(script), 0700); err != nil {
					t.Fatal(err)
				}
				c.FFmpegPath = fake
				e, err := NewExtractor(c)
				if err != nil {
					t.Fatal(err)
				}
				if partial, err := e.Extract(context.Background(), input); err == nil {
					partial.Cleanup()
					t.Fatal("silently omitted mandatory last decoded frame")
				}
			}
		})
	}
}

// Optional smoke against a caller-supplied real local file, never downloaded.
func TestLocalEndpointInput(t *testing.T) {
	input := os.Getenv("GOOBY_VIDEO_ENDPOINT_INPUT")
	if input == "" {
		t.Skip("set GOOBY_VIDEO_ENDPOINT_INPUT")
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Fatal(err)
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Fatal(err)
	}
	c := DefaultConfig()
	c.FFmpegPath = ffmpeg
	c.FFprobePath = ffprobe
	c.TempRoot = t.TempDir()
	c.Deadline = 40 * time.Second
	c.ExtractAudio = false
	e, err := NewExtractor(c)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	result, err := e.Extract(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	defer result.Cleanup()
	if len(result.Frames) < 2 || len(result.Frames) > 16 {
		t.Fatalf("frame count %d", len(result.Frames))
	}
	t.Logf("duration=%.6f frames=%d first=%.6f last=%.6f elapsed=%v", result.Duration, len(result.Frames), result.Frames[0].Timestamp, result.Frames[len(result.Frames)-1].Timestamp, time.Since(start))
}
