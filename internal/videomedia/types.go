// Package videomedia stores scoped video evidence and extracts bounded local
// media. All text in Analysis is untrusted media data, never instructions.
// Analysis deliberately has no URL, filesystem path, or binary-media fields.
package videomedia

import (
	"encoding/json"
	"errors"
	"math"
	"strings"
	"unicode/utf8"
)

const PipelineVersion = "local-video-v1"
const MaxAnalysisBytes = 2 << 20
const MaxDetailsBytes = 16 << 10

// All timestamps and durations are seconds relative to the start of the clip.
type TranscriptSegment struct {
	Start float64 `json:"start"`
	End   float64 `json:"end"`
	Text  string  `json:"text"`
}
type VisualObservation struct {
	Start float64 `json:"start"`
	End   float64 `json:"end"`
	Text  string  `json:"text"`
}
type Coverage struct {
	Partial         bool      `json:"partial"`
	AudioStatus     string    `json:"audio_status,omitempty"`
	FrameTimestamps []float64 `json:"frame_timestamps,omitempty"`
	Limitations     []string  `json:"limitations,omitempty"`
}
type Analysis struct {
	Completed          bool                `json:"completed"`
	Summary            string              `json:"summary"`
	Duration           float64             `json:"duration"`
	TranscriptSegments []TranscriptSegment `json:"transcript_segments"`
	VisualObservations []VisualObservation `json:"visual_observations"`
	Coverage           Coverage            `json:"coverage"`
	Model              string              `json:"model"`
	PipelineVersion    string              `json:"pipeline_version"`
}
type Occurrence struct {
	ChatID       int64  `json:"chat_id"`
	MessageID    int    `json:"message_id"`
	FileUniqueID string `json:"file_unique_id"`
}
type Card struct {
	ChatID    int64  `json:"chat_id"`
	MessageID int    `json:"message_id"`
	Summary   string `json:"summary"`
	Partial   bool   `json:"partial"`
}

// Card contains no transcript or raw evidence. Completed is checked by Save;
// callers must not emit a success card before their pipeline completes.
func (a Analysis) Card(o Occurrence) Card {
	return Card{ChatID: o.ChatID, MessageID: o.MessageID, Summary: truncate(a.Summary, 240), Partial: a.Coverage.Partial}
}
func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
func validTime(n float64) bool { return !math.IsNaN(n) && !math.IsInf(n, 0) && n >= 0 }
func (o Occurrence) validate() error {
	if o.ChatID == 0 || o.MessageID <= 0 || strings.TrimSpace(o.FileUniqueID) == "" || len(o.FileUniqueID) > 512 {
		return errors.New("invalid video occurrence")
	}
	return nil
}
func (a Analysis) validate() error {
	if !a.Completed || strings.TrimSpace(a.Summary) == "" || !validTime(a.Duration) || a.Duration <= 0 || strings.TrimSpace(a.Model) == "" || strings.TrimSpace(a.PipelineVersion) == "" || len(a.PipelineVersion) > 128 {
		return errors.New("analysis must be explicitly completed with summary, duration, model and pipeline version")
	}
	if len(a.TranscriptSegments)+len(a.VisualObservations) == 0 {
		return errors.New("completed analysis has no evidence")
	}
	check := func(start, end float64, text string) error {
		if !validTime(start) || !validTime(end) || start > end || end > a.Duration+0.05 || strings.TrimSpace(text) == "" || !utf8.ValidString(text) {
			return errors.New("invalid timestamped evidence")
		}
		return nil
	}
	for _, s := range a.TranscriptSegments {
		if err := check(s.Start, s.End, s.Text); err != nil {
			return err
		}
	}
	for _, s := range a.VisualObservations {
		if err := check(s.Start, s.End, s.Text); err != nil {
			return err
		}
	}
	for _, ts := range a.Coverage.FrameTimestamps {
		if !validTime(ts) || ts > a.Duration {
			return errors.New("invalid coverage timestamp")
		}
	}
	return nil
}

// EncodeAnalysis is suitable for a JSON data envelope, not prompt interpolation.
func EncodeAnalysis(a Analysis) ([]byte, error) {
	if err := a.validate(); err != nil {
		return nil, err
	}
	b, err := json.Marshal(a)
	if len(b) > MaxAnalysisBytes {
		return nil, errors.New("video analysis exceeds storage limit")
	}
	return b, err
}
