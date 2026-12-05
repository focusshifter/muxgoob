package videomedia

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Config paths are administrator-supplied trusted executables, never media data.
// Zero limits use conservative defaults; explicit limits have hard safety caps.
type Config struct {
	FFmpegPath   string
	FFprobePath  string
	MaxBytes     int64
	MaxDuration  time.Duration
	MaxFrames    int
	Deadline     time.Duration
	TempRoot     string
	ExtractAudio bool
}
type Extractor struct{ config Config }
type Frame struct {
	Timestamp float64 `json:"timestamp"`
	Path      string  `json:"-"`
}
type Extraction struct {
	Duration    float64  `json:"duration"`
	Frames      []Frame  `json:"frames"`
	HasAudio    bool     `json:"has_audio"`
	AudioStatus string   `json:"audio_status"`
	AudioPath   string   `json:"-"`
	ContentHash string   `json:"-"`
	Coverage    Coverage `json:"coverage"`
	dir         string
}

// Cleanup removes only private extracted/snapshot files, never the original.
// The caller owns the returned lifetime and must defer Cleanup immediately.
func (e *Extraction) Cleanup() error {
	if e == nil || e.dir == "" {
		return nil
	}
	return os.RemoveAll(e.dir)
}
func DefaultConfig() Config {
	return Config{MaxBytes: 20 << 20, MaxDuration: 120 * time.Second, MaxFrames: 16, Deadline: 2 * time.Minute, ExtractAudio: true}
}
func NewExtractor(c Config) (*Extractor, error) {
	d := DefaultConfig()
	if c.MaxBytes == 0 {
		c.MaxBytes = d.MaxBytes
	}
	if c.MaxDuration == 0 {
		c.MaxDuration = d.MaxDuration
	}
	if c.MaxFrames == 0 {
		c.MaxFrames = d.MaxFrames
	}
	if c.Deadline == 0 {
		c.Deadline = d.Deadline
	}
	if c.MaxBytes < 1 || c.MaxBytes > 1<<30 || c.MaxDuration <= 0 || c.MaxDuration > 10*time.Minute || c.MaxFrames < 1 || c.MaxFrames > 64 || c.Deadline <= 0 || c.Deadline > 10*time.Minute {
		return nil, errors.New("invalid video extraction limits")
	}
	for _, p := range []string{c.FFmpegPath, c.FFprobePath, resourceLimiterPath} {
		if !filepath.IsAbs(p) {
			return nil, errors.New("trusted absolute ffmpeg/ffprobe paths required")
		}
		s, err := os.Stat(p)
		if err != nil || !s.Mode().IsRegular() || s.Mode().Perm()&0111 == 0 {
			return nil, errors.New("configured media binary is not executable")
		}
	}
	if c.TempRoot != "" && !filepath.IsAbs(c.TempRoot) {
		return nil, errors.New("temporary root must be absolute")
	}
	return &Extractor{config: c}, nil
}

// Only self-contained container demuxers are allowed. HLS, concat, image
// sequences and other manifests cannot fetch remote URLs or local key files.
const containerFormats = "mov,matroska,webm,avi"

func mediaInputArgs(path string) []string {
	return []string{"-protocol_whitelist", "file,pipe", "-format_whitelist", containerFormats, "-i", path}
}

type cappedBuffer struct {
	b        bytes.Buffer
	max      int
	exceeded bool
	discard  bool
}

func (w *cappedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	remaining := w.max - w.b.Len()
	if len(p) > remaining {
		w.b.Write(p[:remaining])
		w.exceeded = true
		if !w.discard {
			return remaining, errors.New("media command output limit exceeded")
		}
		return n, nil
	}
	return w.b.Write(p)
}
func runLocal(ctx context.Context, path, dir string, maxOutput int, args ...string) ([]byte, error) {
	if !filepath.IsAbs(path) {
		return nil, errors.New("trusted absolute media executable required")
	}
	return runPipedCommand(ctx, resourceLimiterPath, dir, maxOutput, resourceLimitArgs(path, args)...)
}

// Pipe/deadline primitive. Production decoding MUST use runLocal's kernel guard.
func runPipedCommand(ctx context.Context, path, dir string, maxOutput int, args ...string) ([]byte, error) {
	out := &cappedBuffer{max: maxOutput}
	logs := &cappedBuffer{max: 16 << 10, discard: true}
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir = dir
	cmd.Stdout = out
	cmd.Stderr = logs
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("local media command failed: %w", err)
	}
	if out.exceeded {
		return nil, errors.New("media output limit exceeded")
	}
	return out.b.Bytes(), nil
}

type probeStream struct {
	Index        int    `json:"index"`
	CodecType    string `json:"codec_type"`
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	Duration     string `json:"duration"`
	AvgFrameRate string `json:"avg_frame_rate"`
	Disposition  struct {
		AttachedPic int `json:"attached_pic"`
	} `json:"disposition"`
}
type probeData struct {
	Format struct {
		Duration   string `json:"duration"`
		FormatName string `json:"format_name"`
	} `json:"format"`
	Streams []probeStream `json:"streams"`
}

func parseProbe(raw []byte, maxDuration time.Duration) (float64, int, bool, float64, error) {
	var p probeData
	if err := json.Unmarshal(raw, &p); err != nil {
		return 0, 0, false, 0, errors.New("invalid ffprobe JSON")
	}
	duration, _ := strconv.ParseFloat(p.Format.Duration, 64)
	index := -1
	audio := false
	interval := 0.1
	for _, s := range p.Streams {
		if s.CodecType == "audio" {
			audio = true
		}
		if s.CodecType == "video" && s.Disposition.AttachedPic == 0 && index < 0 {
			if s.Width <= 0 || s.Height <= 0 || s.Width > 16384 || s.Height > 16384 || int64(s.Width)*int64(s.Height) > 64<<20 {
				return 0, 0, false, 0, errors.New("video dimensions exceed safety limits")
			}
			index = s.Index
			if duration == 0 {
				duration, _ = strconv.ParseFloat(s.Duration, 64)
			}
			rate := strings.Split(s.AvgFrameRate, "/")
			if len(rate) == 2 {
				n, _ := strconv.ParseFloat(rate[0], 64)
				d, _ := strconv.ParseFloat(rate[1], 64)
				if n > 0 && d > 0 && validTime(n) && validTime(d) {
					interval = math.Max(0.001, d/n)
				}
			}
		}
	}
	if index < 0 || !validTime(duration) || duration <= 0 {
		return 0, 0, false, 0, errors.New("missing video stream or finite duration")
	}
	if duration > maxDuration.Seconds() {
		return 0, 0, false, 0, errors.New("video duration exceeds limit")
	}
	return duration, index, audio, interval, nil
}

// sampleTimes are requested seek timestamps, not a claim of exact decoded PTS.
func sampleTimes(duration, interval float64, maxFrames int) []float64 {
	if maxFrames <= 1 {
		return []float64{0}
	}
	end := math.Max(0, duration-math.Max(0.05, interval))
	times := []float64{}
	for i := 0; i < maxFrames; i++ {
		t := end * float64(i) / float64(maxFrames-1)
		if len(times) == 0 || t-times[len(times)-1] >= 0.001 {
			times = append(times, t)
		}
	}
	return times
}
func (e *Extractor) Extract(ctx context.Context, input string) (result *Extraction, err error) {
	c := e.config
	ctx, cancel := context.WithTimeout(ctx, c.Deadline)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Open once and snapshot bounded bytes, so probing and all seeks see the same
	// immutable content even if the original file changes while we work.
	// O_NONBLOCK prevents a replaced FIFO from hanging before regular-file
	// validation; O_NOFOLLOW excludes symlinks to special files or secrets.
	f, err := openVideoInput(input)
	if err != nil {
		return nil, errors.New("cannot open local video")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("video input must be a regular local file")
	}
	if info.Size() <= 0 || info.Size() > c.MaxBytes {
		return nil, errors.New("video size exceeds limit or is empty")
	}
	dir, err := os.MkdirTemp(c.TempRoot, "gooby-video-")
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			os.RemoveAll(dir)
		}
	}()
	snapshot := filepath.Join(dir, "input.media")
	dst, err := os.OpenFile(snapshot, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(dst, h), io.LimitReader(f, c.MaxBytes+1))
	closeErr := dst.Close()
	if copyErr != nil {
		return nil, copyErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if n <= 0 || n > c.MaxBytes {
		return nil, errors.New("video snapshot exceeds limit")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	args := []string{"-v", "error"}
	args = append(args, mediaInputArgs(snapshot)...)
	args = append(args, "-show_format", "-show_streams", "-of", "json")
	raw, err := runLocal(ctx, c.FFprobePath, dir, 1<<20, args...)
	if err != nil {
		return nil, err
	}
	duration, index, audio, interval, err := parseProbe(raw, c.MaxDuration)
	if err != nil {
		return nil, err
	}
	result = &Extraction{Duration: duration, HasAudio: audio, AudioStatus: "none", ContentHash: hex.EncodeToString(h.Sum(nil)), dir: dir, Coverage: Coverage{Partial: true, AudioStatus: "none", Limitations: []string{"Sparse uniform visual samples; intervening events may be missed.", "Frame timestamps are requested seek positions, not exact decoded presentation timestamps."}}}
	for _, ts := range sampleTimes(duration, interval, c.MaxFrames) {
		args := []string{"-nostdin", "-v", "error", "-threads", "1", "-ss", strconv.FormatFloat(ts, 'f', 6, 64)}
		args = append(args, mediaInputArgs(snapshot)...)
		args = append(args, "-map", fmt.Sprintf("0:%d", index), "-an", "-sn", "-dn", "-frames:v", "1", "-vf", "scale='min(768,iw)':'min(768,ih)':force_original_aspect_ratio=decrease", "-threads", "1", "-c:v", "mjpeg", "-q:v", "4", "-f", "image2pipe", "pipe:1")
		data, runErr := runLocal(ctx, c.FFmpegPath, dir, 2<<20, args...)
		if runErr != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			result.Coverage.Limitations = append(result.Coverage.Limitations, "A requested frame could not be decoded.")
			continue
		}
		image, decodeErr := jpeg.DecodeConfig(bytes.NewReader(data))
		if decodeErr != nil || image.Width > 768 || image.Height > 768 {
			continue
		}
		path := filepath.Join(dir, fmt.Sprintf("frame-%03d.jpg", len(result.Frames)))
		if err = os.WriteFile(path, data, 0600); err != nil {
			return nil, err
		}
		result.Frames = append(result.Frames, Frame{Timestamp: ts, Path: path})
		result.Coverage.FrameTimestamps = append(result.Coverage.FrameTimestamps, ts)
	}
	if len(result.Frames) == 0 {
		return nil, errors.New("no video frames decoded")
	}
	if audio {
		result.AudioStatus = "not_requested"
		if c.ExtractAudio {
			args := []string{"-nostdin", "-v", "error", "-threads", "1"}
			args = append(args, mediaInputArgs(snapshot)...)
			args = append(args, "-map", "0:a:0", "-vn", "-sn", "-dn", "-t", strconv.FormatFloat(duration, 'f', 6, 64), "-ac", "1", "-ar", "16000", "-threads", "1", "-c:a", "pcm_s16le", "-f", "s16le", "pipe:1")
			pcm, audioErr := runLocal(ctx, c.FFmpegPath, dir, int(math.Ceil(duration*32000))+32000, args...)
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if audioErr != nil || len(pcm) == 0 {
				result.AudioStatus = "failed"
				result.Coverage.Limitations = append(result.Coverage.Limitations, "Audio could not be decoded; visual evidence remains available.")
			} else if silentPCM(pcm) {
				result.AudioStatus = "silent"
			} else {
				result.AudioStatus = "available"
				result.AudioPath = filepath.Join(dir, "audio.wav")
				if err = writeWAV(result.AudioPath, pcm); err != nil {
					return nil, err
				}
			}
		}
	} else {
		result.Coverage.Limitations = append(result.Coverage.Limitations, "No audio stream is present.")
	}
	result.Coverage.AudioStatus = result.AudioStatus
	return result, nil
}
func silentPCM(pcm []byte) bool {
	for i := 0; i+1 < len(pcm); i += 2 {
		v := int16(binary.LittleEndian.Uint16(pcm[i:]))
		if v > 100 || v < -100 {
			return false
		}
	}
	return true
}
func writeWAV(path string, pcm []byte) error {
	if len(pcm)%2 != 0 {
		return errors.New("invalid PCM byte length")
	}
	header := make([]byte, 44)
	copy(header, "RIFF")
	binary.LittleEndian.PutUint32(header[4:], uint32(len(pcm)+36))
	copy(header[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(header[16:], 16)
	binary.LittleEndian.PutUint16(header[20:], 1)
	binary.LittleEndian.PutUint16(header[22:], 1)
	binary.LittleEndian.PutUint32(header[24:], 16000)
	binary.LittleEndian.PutUint32(header[28:], 32000)
	binary.LittleEndian.PutUint16(header[32:], 2)
	binary.LittleEndian.PutUint16(header[34:], 16)
	copy(header[36:], "data")
	binary.LittleEndian.PutUint32(header[40:], uint32(len(pcm)))
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, writeErr := io.Copy(f, io.MultiReader(bytes.NewReader(header), bytes.NewReader(pcm)))
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}
