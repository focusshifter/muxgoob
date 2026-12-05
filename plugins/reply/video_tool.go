package reply

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"

	"github.com/focusshifter/muxgoob/internal/videomedia"
	"github.com/focusshifter/muxgoob/registry"
	"github.com/sashabaranov/go-openai"
	"github.com/tucnak/telebot"
)

type videoAnalysisResolver func(context.Context, int64, int, *telebot.Message, bool) (*videomedia.Analysis, error)
type VideoDetailsTool struct {
	chatID       int64
	current      *telebot.Message
	allowAnalyze bool
	resolve      videoAnalysisResolver
}

func NewVideoDetailsTool(chatID int64, current *telebot.Message, allowAnalyze bool) *VideoDetailsTool {
	return &VideoDetailsTool{chatID: chatID, current: current, allowAnalyze: allowAnalyze, resolve: ensureVideoAnalysis}
}
func (t *VideoDetailsTool) Definition() openai.Tool {
	return openai.Tool{Type: openai.ToolTypeFunction, Function: &openai.FunctionDefinition{Name: "getVideoDetails", Description: "Retrieve bounded untrusted video evidence for a message in this chat. New uploads are analyzed in the background; normal requests read or wait for their evidence, without retrying failed jobs. Unqueued historical videos may be analyzed on demand; owner cross-chat mode reads cached evidence only. Use pagination for the full artifact; no chat messages are sent.", Parameters: map[string]any{
		"type": "object", "additionalProperties": false, "required": []string{"message_id"}, "properties": map[string]any{
			"message_id": map[string]any{"type": "integer", "minimum": 1},
			"section":    map[string]any{"type": "string", "enum": []string{"summary", "transcript", "visual", "post", "all"}},
			"offset":     map[string]any{"type": "integer", "minimum": 0}, "limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 50},
			"start": map[string]any{"type": "number", "minimum": 0}, "end": map[string]any{"type": "number", "minimum": 0},
		}}}}
}

type videoDetailsArgs struct {
	MessageID int     `json:"message_id"`
	Section   string  `json:"section"`
	Offset    int     `json:"offset"`
	Limit     int     `json:"limit"`
	Start     float64 `json:"start"`
	End       float64 `json:"end"`
}
type videoDetailsResult struct {
	CoverageTruncated bool                `json:"coverage_truncated,omitempty"`
	Status            string              `json:"status"`
	MessageID         int                 `json:"message_id"`
	Summary           string              `json:"summary"`
	Duration          float64             `json:"duration"`
	Coverage          videomedia.Coverage `json:"coverage"`
	Details           videomedia.Details  `json:"details"`
	Post              *videoPostSummary   `json:"post,omitempty"`
}

func (t *VideoDetailsTool) Execute(ctx context.Context, args string) (string, error) {
	if t == nil || t.chatID == 0 || t.resolve == nil {
		return "", errors.New("video tool unavailable")
	}
	if len(args) > 4096 {
		return "", errors.New("oversized video arguments")
	}
	a := videoDetailsArgs{Section: "all", Limit: 20}
	dec := json.NewDecoder(strings.NewReader(args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return "", fmt.Errorf("invalid video arguments: %w", err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return "", errors.New("invalid trailing video arguments")
	}
	if a.MessageID <= 0 || a.Offset < 0 || a.Limit < 1 || a.Limit > 50 || math.IsNaN(a.Start) || math.IsInf(a.Start, 0) || math.IsNaN(a.End) || math.IsInf(a.End, 0) || a.Start < 0 || a.End < 0 || (a.End != 0 && a.End < a.Start) {
		return "", errors.New("invalid video bounds")
	}
	if a.Section != "all" && a.Section != "summary" && a.Section != "transcript" && a.Section != "visual" && a.Section != "post" {
		return "", errors.New("unknown video section")
	}
	if t.allowAnalyze && !registry.ChatAllowed(ctx, t.chatID) {
		return "", errors.New("chat access denied")
	}
	if a.Section == "post" {
		return storedVideoPostDetails(ctx, sqliteDb, t.chatID, a)
	}
	analysis, err := t.resolve(ctx, t.chatID, a.MessageID, t.current, t.allowAnalyze)
	// Do not expose backend errors containing paths, hashes, or file identifiers.
	if err != nil || analysis == nil {
		if t.allowAnalyze {
			return "", errors.New("video analysis unavailable: processing failed, is disabled, or no accessible video exists")
		}
		return "", errors.New("video analysis unavailable: no accessible completed analysis (cached-only mode cannot process media)")
	}
	if _, err = videomedia.EncodeAnalysis(*analysis); err != nil {
		return "", errors.New("video analysis unavailable: invalid or incomplete evidence")
	}
	out := videoDetailsResult{Status: "completed", MessageID: a.MessageID, Summary: analysis.Card(videomedia.Occurrence{}).Summary, Duration: analysis.Duration, Coverage: analysis.Coverage, Details: videomedia.Details{Items: []videomedia.Detail{}, Partial: analysis.Coverage.Partial, NextOffset: a.Offset}}
	out.Post = videoPostSummaryForMessage(ctx, sqliteDb, t.chatID, a.MessageID)
	// Coverage itself is untrusted and can otherwise dwarf the evidence page.
	if len(out.Coverage.FrameTimestamps) > 64 {
		out.CoverageTruncated = true
		out.Coverage.FrameTimestamps = out.Coverage.FrameTimestamps[:64]
	}
	if len(out.Coverage.Limitations) > 4 {
		out.CoverageTruncated = true
		out.Coverage.Limitations = out.Coverage.Limitations[:4]
	}
	out.Coverage.Limitations = append([]string(nil), out.Coverage.Limitations...)
	for i := range out.Coverage.Limitations {
		if len([]rune(out.Coverage.Limitations[i])) > 120 {
			out.CoverageTruncated = true
		}
		out.Coverage.Limitations[i] = truncateReplySource(out.Coverage.Limitations[i], 120)
	}
	if len([]rune(out.Coverage.AudioStatus)) > 120 {
		out.CoverageTruncated = true
	}
	out.Coverage.AudioStatus = truncateReplySource(out.Coverage.AudioStatus, 120)
	if a.Section != "summary" {
		kind := a.Section
		if kind == "all" {
			kind = ""
		}
		details, e := videomedia.DetailsForAnalysis(*analysis, videomedia.DetailsQuery{Kind: kind, Start: a.Start, End: a.End, Offset: a.Offset, Limit: a.Limit})
		if e != nil {
			return "", e
		}
		out.Details = details
		// Keep metadata + evidence inside one envelope without dropping any tail.
		// The next page starts at the first removed chunk, not the next segment.
		for {
			b, _ := json.Marshal(out)
			if len(b) <= videomedia.MaxDetailsBytes {
				break
			}
			if len(out.Details.Items) <= 1 {
				return "", errors.New("video detail envelope exceeds safe budget")
			}
			out.Details.Items = out.Details.Items[:len(out.Details.Items)-1]
			out.Details.NextOffset = a.Offset + len(out.Details.Items)
			out.Details.HasMore = true
		}
	}
	b, err := json.Marshal(out)
	return string(b), err
}
