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
	"sort"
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
	if c.MaxBytes < 1 || c.MaxBytes > 1<<30 || c.MaxDuration <= 0 || c.MaxDuration > 10*time.Minute || c.MaxFrames < 1 || c.MaxFrames > 16 || c.Deadline <= 0 || c.Deadline > 10*time.Minute {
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
	Index       int    `json:"index"`
	CodecType   string `json:"codec_type"`
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	Duration    string `json:"duration"`
	Disposition struct {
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

func parseProbe(raw []byte, maxDuration time.Duration) (float64, int, bool, error) {
	var p probeData
	if err := json.Unmarshal(raw, &p); err != nil {
		return 0, 0, false, errors.New("invalid ffprobe JSON")
	}
	duration, _ := strconv.ParseFloat(p.Format.Duration, 64)
	index := -1
	audio := false
	for _, s := range p.Streams {
		if s.CodecType == "audio" {
			audio = true
		}
		if s.CodecType == "video" && s.Disposition.AttachedPic == 0 && index < 0 {
			if s.Width <= 0 || s.Height <= 0 || s.Width > 16384 || s.Height > 16384 || int64(s.Width)*int64(s.Height) > 64<<20 {
				return 0, 0, false, errors.New("video dimensions exceed safety limits")
			}
			index = s.Index
			if duration == 0 {
				duration, _ = strconv.ParseFloat(s.Duration, 64)
			}
		}
	}
	if index < 0 || !validTime(duration) || duration <= 0 {
		return 0, 0, false, errors.New("missing video stream or finite duration")
	}
	if duration > maxDuration.Seconds() {
		return 0, 0, false, errors.New("video duration exceeds limit")
	}
	return duration, index, audio, nil
}

// Enumerate actual decoder output, not packets, average frame rate or duration
// minus epsilon. The bounded JSON and shared deadline fail closed for excessive
// frame counts or clips too expensive to decode. Never truncate before EOF:
// without EOF there is no evidence that we found the last frame.
func decodedFramePTS(raw []byte, maxDuration time.Duration) ([]float64, error) {
	var p struct {
		Frames []struct {
			PTS string `json:"best_effort_timestamp_time"`
		} `json:"frames"`
	}
	if err := json.Unmarshal(raw, &p); err != nil || len(p.Frames) == 0 || len(p.Frames) > 65536 {
		return nil, errors.New("missing or excessive decoded frame timestamps")
	}
	pts := make([]float64, len(p.Frames))
	for i, f := range p.Frames {
		t, err := strconv.ParseFloat(f.PTS, 64)
		if err != nil || !validTime(t) || t > maxDuration.Seconds() || (i > 0 && t < pts[i-1]) {
			return nil, errors.New("invalid or unordered decoded frame timestamp")
		}
		pts[i] = t
	}
	return pts, nil
}

// Reserve both endpoints; interiors target uniform presentation times. Multiple
// targets may resolve to one decoded frame in sparse/VFR clips; dedupe by frame
// index, never by PTS (different decoded frames may legitimately share a PTS).
func sampleFrameIndices(pts []float64, maxFrames int) ([]int, error) {
	if len(pts) == 0 || maxFrames < 1 || maxFrames > 16 {
		return nil, errors.New("invalid frame sampling limits")
	}
	if len(pts) == 1 {
		return []int{0}, nil // One actual frame is both endpoints.
	}
	if maxFrames == 1 {
		return nil, errors.New("MaxFrames=1 cannot include both decoded endpoints")
	}
	indices := []int{0}
	for i := 1; i < maxFrames-1; i++ {
		target := pts[0] + (pts[len(pts)-1]-pts[0])*float64(i)/float64(maxFrames-1)
		n := sort.Search(len(pts), func(j int) bool { return pts[j] >= target })
		if n > 0 && target-pts[n-1] < pts[n]-target {
			n--
		}
		if n > indices[len(indices)-1] && n < len(pts)-1 {
			indices = append(indices, n)
		}
	}
	return append(indices, len(pts)-1), nil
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
	duration, index, audio, err := parseProbe(raw, c.MaxDuration)
	if err != nil {
		return nil, err
	}
	args = []string{"-v", "error", "-threads", "1"}
	args = append(args, mediaInputArgs(snapshot)...)
	args = append(args, "-select_streams", strconv.Itoa(index), "-show_frames", "-show_entries", "frame=best_effort_timestamp_time:frame_side_data=", "-of", "json")
	raw, err = runLocal(ctx, c.FFprobePath, dir, 8<<20, args...)
	if err != nil {
		return nil, fmt.Errorf("enumerate decoded endpoints: %w", err)
	}
	pts, err := decodedFramePTS(raw, c.MaxDuration)
	if err != nil {
		return nil, err
	}
	indices, err := sampleFrameIndices(pts, c.MaxFrames)
	if err != nil {
		return nil, err
	}
	terms := make([]string, len(indices))
	for i, n := range indices {
		terms[i] = fmt.Sprintf("eq(n,%d)", n)
	}
	// A second sequential decode selects exact decoder ordinals, including the
	// final delayed/B-frame emitted at EOF. No seeking, fps conversion, reverse
	// filter or per-decoded-frame disk output. At most 16 selected JPEG files
	// are written; prlimit caps each at 8 MiB, then admission requires <=2 MiB.
	args = []string{"-nostdin", "-v", "error", "-xerror", "-threads", "1"}
	args = append(args, mediaInputArgs(snapshot)...)
	filter := "select='" + strings.Join(terms, "+") + "',scale='min(768,iw)':'min(768,ih)':force_original_aspect_ratio=decrease"
	args = append(args, "-map", fmt.Sprintf("0:%d", index), "-an", "-sn", "-dn", "-vf", filter, "-vsync", "0", "-frames:v", strconv.Itoa(len(indices)), "-threads", "1", "-c:v", "mjpeg", "-q:v", "4", "-start_number", "0", "-f", "image2", filepath.Join(dir, "frame-%03d.jpg"))
	if _, err = runLocal(ctx, c.FFmpegPath, dir, 1024, args...); err != nil {
		return nil, fmt.Errorf("decode mandatory endpoints: %w", err)
	}
	result = &Extraction{Duration: duration, HasAudio: audio, AudioStatus: "none", ContentHash: hex.EncodeToString(h.Sum(nil)), dir: dir, Coverage: Coverage{Partial: true, AudioStatus: "none", Limitations: []string{"First and last decoded frames included; sparse uniform interior samples may miss intervening events.", "Frame timestamps are decoded best-effort presentation timestamps."}}}
	for i, n := range indices {
		path := filepath.Join(dir, fmt.Sprintf("frame-%03d.jpg", i))
		info, statErr := os.Stat(path)
		if statErr != nil || info.Size() <= 0 || info.Size() > 2<<20 {
			return nil, errors.New("missing or oversized selected frame (mandatory endpoints required)")
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return nil, readErr
		}
		image, decodeErr := jpeg.DecodeConfig(bytes.NewReader(data))
		if decodeErr != nil || image.Width > 768 || image.Height > 768 {
			return nil, errors.New("invalid selected frame (mandatory endpoints required)")
		}
		if err = os.Chmod(path, 0600); err != nil {
			return nil, err
		}
		result.Frames = append(result.Frames, Frame{Timestamp: pts[n], Path: path})
		result.Coverage.FrameTimestamps = append(result.Coverage.FrameTimestamps, pts[n])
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
