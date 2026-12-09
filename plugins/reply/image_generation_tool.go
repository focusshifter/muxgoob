package reply

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/focusshifter/muxgoob/internal/imagegeneration"
	"github.com/focusshifter/muxgoob/registry"
	openai "github.com/sashabaranov/go-openai"
)

const generationDetailsBudget = 12 * 1024

type imageGenerationResolver func(context.Context, *sql.DB, int64, int) (*imagegeneration.Record, error)
type ImageGenerationDetailsTool struct {
	chatID         int64
	checkAdmission bool
	resolve        imageGenerationResolver
}

func NewImageGenerationDetailsTool(chatID int64, checkAdmission bool) *ImageGenerationDetailsTool {
	return &ImageGenerationDetailsTool{chatID: chatID, checkAdmission: checkAdmission, resolve: imagegeneration.GetForMessage}
}
func (t *ImageGenerationDetailsTool) Definition() openai.Tool {
	return openai.Tool{Type: openai.ToolTypeFunction, Function: &openai.FunctionDefinition{Name: "getImageGenerationDetails", Description: "Read the exact saved generation prompt for a bot-generated image message in this chat. Use to explain intended objects, numbers, labels and composition instead of guessing from pixels. Prompt and provider revision describe generation intent, not proof of what appeared in the final image or of the underlying real-world facts. Read-only; never generates, downloads, or sends images. Use next_offset until has_more is false for full lossless text. Older unrecorded images may return not_available.", Parameters: map[string]any{"type": "object", "additionalProperties": false, "required": []string{"message_id"}, "properties": map[string]any{
		"message_id": map[string]any{"type": "integer", "minimum": 1},
		"section":    map[string]any{"type": "string", "enum": []string{"prompt", "revised_prompt"}},
		"offset":     map[string]any{"type": "integer", "minimum": 0, "description": "Unicode character offset, initially 0; follow returned next_offset."},
		"limit":      map[string]any{"type": "integer", "minimum": 1, "maximum": 4000, "description": "Maximum Unicode characters requested per page, default 3000. The serialized response has an independent byte bound."},
	}}}}
}

type imageGenerationDetailsArgs struct {
	MessageID int    `json:"message_id"`
	Section   string `json:"section"`
	Offset    int    `json:"offset"`
	Limit     int    `json:"limit"`
}
type imageGenerationDetailsResult struct {
	Status          string `json:"status"`
	MessageID       int    `json:"message_id"`
	SourceMessageID int    `json:"source_message_id,omitempty"`
	Provider        string `json:"provider,omitempty"`
	Model           string `json:"model,omitempty"`
	Size            string `json:"size,omitempty"`
	Quality         string `json:"quality,omitempty"`
	OutputFormat    string `json:"output_format,omitempty"`
	CreatedAt       int64  `json:"created_at,omitempty"`
	Section         string `json:"section"`
	Text            string `json:"text"`
	Offset          int    `json:"offset"`
	NextOffset      int    `json:"next_offset"`
	TotalRunes      int    `json:"total_runes"`
	HasMore         bool   `json:"has_more"`
}

func (t *ImageGenerationDetailsTool) Execute(ctx context.Context, args string) (string, error) {
	if t == nil || t.chatID == 0 || t.resolve == nil {
		return "", errors.New("generation history unavailable")
	}
	if len(args) > 4096 {
		return "", errors.New("oversized generation-history arguments")
	}
	a := imageGenerationDetailsArgs{Section: "prompt", Limit: 3000}
	d := json.NewDecoder(strings.NewReader(args))
	d.DisallowUnknownFields()
	if err := d.Decode(&a); err != nil {
		return "", fmt.Errorf("invalid generation-history arguments: %w", err)
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return "", errors.New("invalid trailing generation-history arguments")
	}
	if a.MessageID <= 0 || a.Offset < 0 || a.Limit < 1 || a.Limit > 4000 || (a.Section != "prompt" && a.Section != "revised_prompt") {
		return "", errors.New("invalid generation-history bounds or section")
	}
	if t.checkAdmission && !registry.ChatAllowed(ctx, t.chatID) {
		return "", errors.New("chat access denied")
	}
	r, err := t.resolve(ctx, sqliteDb, t.chatID, a.MessageID)
	if err != nil {
		return "", errors.New("stored image-generation history is unavailable")
	}
	out := imageGenerationDetailsResult{Status: "not_available", MessageID: a.MessageID, Section: a.Section, Offset: a.Offset, NextOffset: a.Offset}
	if r == nil {
		b, _ := json.Marshal(out)
		return string(b), nil
	}
	if r.ChatID != t.chatID {
		return "", errors.New("generation-history scope mismatch")
	}
	text := r.Prompt
	if a.Section == "revised_prompt" {
		text = r.RevisedPrompt
	}
	rs := []rune(text)
	if a.Offset > len(rs) {
		return "", errors.New("generation-history offset exceeds text length")
	}
	out.Status = "stored"
	out.SourceMessageID = r.SourceMessageID
	out.Provider = generationBounded(r.Provider, 160)
	out.Model = generationBounded(r.Model, 160)
	out.Size = generationBounded(r.Size, 80)
	out.Quality = generationBounded(r.Quality, 80)
	out.OutputFormat = generationBounded(r.OutputFormat, 80)
	out.CreatedAt = r.CreatedAt
	out.TotalRunes = len(rs)
	lo, hi := 0, min(a.Limit, len(rs)-a.Offset)
	for lo < hi {
		n := (lo + hi + 1) / 2
		out.Text = string(rs[a.Offset : a.Offset+n])
		out.NextOffset = a.Offset + n
		out.HasMore = out.NextOffset < len(rs)
		b, e := json.Marshal(out)
		if e != nil {
			return "", errors.New("cannot encode generation history")
		}
		if len(b) <= generationDetailsBudget {
			lo = n
		} else {
			hi = n - 1
		}
	}
	out.Text = string(rs[a.Offset : a.Offset+lo])
	out.NextOffset = a.Offset + lo
	out.HasMore = out.NextOffset < len(rs)
	if lo == 0 && out.HasMore {
		return "", errors.New("generation-history page cannot fit response bound")
	}
	b, err := json.Marshal(out)
	if err != nil || len(b) > generationDetailsBudget {
		return "", errors.New("generation-history response exceeds bound")
	}
	return string(b), nil
}
func generationBounded(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
