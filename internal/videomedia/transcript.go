package videomedia

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

// ParseWhisperJSON accepts timestamped whisper.cpp (-oj) output or standard
// Whisper segments JSON. It never invokes ASR or interprets transcript text.
// Empty/silent output returns an empty segment list, not a completed analysis.
func ParseWhisperJSON(raw []byte, duration float64) ([]TranscriptSegment, error) {
	if len(raw) > MaxAnalysisBytes || !validTime(duration) || duration <= 0 {
		return nil, errors.New("invalid transcript bounds")
	}
	var doc struct {
		Segments []struct {
			Start *float64 `json:"start"`
			End   *float64 `json:"end"`
			Text  string   `json:"text"`
		} `json:"segments"`
		Transcription []struct {
			Text    string `json:"text"`
			Offsets struct {
				From *int64 `json:"from"`
				To   *int64 `json:"to"`
			} `json:"offsets"`
			Timestamps struct {
				From string `json:"from"`
				To   string `json:"to"`
			} `json:"timestamps"`
		} `json:"transcription"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	if doc.Segments == nil && doc.Transcription == nil {
		return nil, errors.New("unrecognized timestamped Whisper JSON")
	}
	out := []TranscriptSegment{}
	add := func(start, end float64, text string) error {
		if strings.TrimSpace(text) == "" {
			return nil
		}
		if !validTime(start) || !validTime(end) || end < start || end > duration+0.05 {
			return errors.New("invalid Whisper segment timestamps")
		}
		if len(out) > 0 && start < out[len(out)-1].Start {
			return errors.New("unordered Whisper segments")
		}
		out = append(out, TranscriptSegment{Start: start, End: end, Text: text})
		return nil
	}
	if doc.Segments != nil {
		for _, s := range doc.Segments {
			if s.Start == nil || s.End == nil {
				return nil, errors.New("missing Whisper timestamps")
			}
			if err := add(*s.Start, *s.End, s.Text); err != nil {
				return nil, err
			}
		}
	} else {
		for _, s := range doc.Transcription {
			var start, end float64
			if s.Offsets.From != nil && s.Offsets.To != nil {
				start = float64(*s.Offsets.From) / 1000
				end = float64(*s.Offsets.To) / 1000
			} else {
				var err error
				start, err = parseWhisperTime(s.Timestamps.From)
				if err != nil {
					return nil, err
				}
				end, err = parseWhisperTime(s.Timestamps.To)
				if err != nil {
					return nil, err
				}
			}
			if err := add(start, end, s.Text); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}
func parseWhisperTime(raw string) (float64, error) {
	parts := strings.Split(strings.ReplaceAll(raw, ",", "."), ":")
	if len(parts) != 3 {
		return 0, errors.New("invalid Whisper timestamp")
	}
	hours, err := strconv.Atoi(parts[0])
	if err != nil || hours < 0 {
		return 0, errors.New("invalid Whisper hours")
	}
	minutes, err := strconv.Atoi(parts[1])
	if err != nil || minutes < 0 || minutes >= 60 {
		return 0, errors.New("invalid Whisper minutes")
	}
	seconds, err := strconv.ParseFloat(parts[2], 64)
	if err != nil || !validTime(seconds) || seconds >= 60 {
		return 0, errors.New("invalid Whisper seconds")
	}
	return float64(hours)*3600 + float64(minutes)*60 + seconds, nil
}
