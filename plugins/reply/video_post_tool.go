package reply

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/focusshifter/muxgoob/internal/videomedia"
)

type videoPostSummary struct {
	URL         string `json:"url"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Truncated   bool   `json:"truncated"`
}

func scopedVideoPost(ctx context.Context, db *sql.DB, chatID int64, messageID int) (videomedia.LinkPreview, error) {
	src, e := readVideoSource(ctx, db, chatID, messageID)
	if e != nil || src.PostURL == "" {
		return videomedia.LinkPreview{}, errors.New("no accessible FixupX post")
	}
	p, e := videomedia.GetLinkPreview(ctx, db, chatID, messageID)
	if e != nil || p.PostURL != src.PostURL || p.State == "pending" {
		return p, errors.New("post preview unavailable")
	}
	return p, nil
}
func videoPostSummaryForMessage(ctx context.Context, db *sql.DB, chatID int64, messageID int) *videoPostSummary {
	p, e := scopedVideoPost(ctx, db, chatID, messageID)
	if e != nil {
		return nil
	}
	out := &videoPostSummary{URL: p.PostURL, Title: truncateReplySource(p.Title, 80), Description: truncateReplySource(p.Description, 240)}
	out.Truncated = out.Title != p.Title || out.Description != p.Description
	for {
		b, _ := json.Marshal(out)
		if len(b) <= 1900 {
			break
		}
		if out.Description != "" {
			r := []rune(out.Description)
			out.Description = string(r[:len(r)-1])
		} else if out.Title != "" {
			r := []rune(out.Title)
			out.Title = string(r[:len(r)-1])
		} else {
			return nil
		}
		out.Truncated = true
	}
	return out
}

type videoPostPage struct {
	Status         string   `json:"status"`
	MessageID      int      `json:"message_id"`
	URL            string   `json:"url"`
	Title          string   `json:"title"`
	TitleTruncated bool     `json:"title_truncated"`
	Chunks         []string `json:"chunks"`
	NextOffset     int      `json:"next_offset"`
	HasMore        bool     `json:"has_more"`
}

func storedVideoPostDetails(ctx context.Context, db *sql.DB, chatID int64, a videoDetailsArgs) (string, error) {
	p, e := scopedVideoPost(ctx, db, chatID, a.MessageID)
	if e != nil {
		return "", e
	}
	text := []rune(p.Description)
	chunks := []string{}
	for len(text) > 0 {
		n := 1000
		if len(text) < n {
			n = len(text)
		}
		chunks = append(chunks, string(text[:n]))
		text = text[n:]
	}
	if a.Offset > len(chunks) {
		return "", errors.New("post offset beyond evidence")
	}
	end := a.Offset + a.Limit
	if end > len(chunks) {
		end = len(chunks)
	}
	out := videoPostPage{Status: "stored_post", MessageID: a.MessageID, URL: p.PostURL, Title: truncateReplySource(p.Title, 160), Chunks: append([]string{}, chunks[a.Offset:end]...), NextOffset: end, HasMore: end < len(chunks)}
	out.TitleTruncated = out.Title != p.Title
	for {
		b, e := json.Marshal(out)
		if e != nil {
			return "", e
		}
		if len(b) <= videomedia.MaxDetailsBytes {
			return string(b), nil
		}
		if len(out.Chunks) <= 1 {
			return "", errors.New("post detail envelope exceeds safe budget")
		}
		out.Chunks = out.Chunks[:len(out.Chunks)-1]
		out.NextOffset = a.Offset + len(out.Chunks)
		out.HasMore = true
	}
}
