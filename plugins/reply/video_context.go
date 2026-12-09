package reply

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/focusshifter/muxgoob/internal/fixupx"
	"strings"

	"github.com/focusshifter/muxgoob/internal/telegrammedia"
	"github.com/focusshifter/muxgoob/internal/videomedia"
	"github.com/tucnak/telebot"
)

// videoContextCard is read-only. Rendering never downloads or analyzes media,
// and never depends on currently installed ASR or model configuration.
func videoContextCard(db *sql.DB, chatID int64, message *telebot.Message) string {
	if message == nil || chatID == 0 || message.ID <= 0 || (message.Chat != nil && message.Chat.ID != chatID) {
		return ""
	}
	var unique, file string
	var duration int
	if video := telegrammedia.Video(message); video != nil {
		unique, file, duration = video.FileUniqueID, video.FileID, video.Duration
	}
	if message.VideoNote != nil {
		unique, file, duration = message.VideoNote.FileUniqueID, message.VideoNote.FileID, message.VideoNote.Duration
	}
	hasPayload := telegrammedia.Video(message) != nil || message.VideoNote != nil
	postURL := ""
	if !hasPayload {
		if links := fixupx.ExtractLinks(message); len(links) > 0 {
			postURL = links[0]
			file = videomedia.LinkFileID(postURL)
			unique = videomedia.LinkUniqueID(postURL)
			hasPayload = true
		}
	}

	var storedUnique, storedFile string
	var storedDuration int
	if db != nil {
		err := db.QueryRow(`SELECT COALESCE(file_unique_id,''), COALESCE(file_id,''), COALESCE(duration,0) FROM media_items WHERE chat_id=? AND message_id=? AND type IN ('video','video_note') LIMIT 1`, chatID, message.ID).Scan(&storedUnique, &storedFile, &storedDuration)
		if err == nil && !hasPayload {
			unique, file, duration = storedUnique, storedFile, storedDuration
		}
	}
	if !hasPayload && strings.HasPrefix(file, "fixupx:") {
		if p, e := videomedia.GetLinkPreview(context.Background(), db, chatID, message.ID); e == nil && videomedia.LinkFileID(p.PostURL) == file && videomedia.LinkUniqueID(p.PostURL) == unique {
			postURL = p.PostURL
		}
	}
	if !hasPayload && file == "" && unique == "" {
		return ""
	}
	// Legacy media without Telegram's unique ID uses the same host-only file
	// identity tag as the service. It is never proof of byte equality.
	if unique == "" && file != "" {
		unique = fmt.Sprintf("file-id:%x", sha256.Sum256([]byte(file)))
	}
	if storedUnique == "" && storedFile != "" {
		storedUnique = fmt.Sprintf("file-id:%x", sha256.Sum256([]byte(storedFile)))
	}
	ref := fmt.Sprintf("getVideoDetails(message_id=%d)", message.ID)
	status := "анализ не выполнен"
	if db != nil && file != "" {
		var phase string
		if db.QueryRow(`SELECT status FROM video_analysis_jobs WHERE chat_id=? AND message_id=? AND file_id=?`, chatID, message.ID, file).Scan(&phase) == nil {
			switch phase {
			case "pending":
				status = "в очереди на разбор"
			case "running":
				status = "разбирается"
			case "failed":
				status = "разбор не удался"
			case "skipped":
				status = "авторазбор пропущен"
			}
		}
	}
	durationText := "длительность неизвестна"
	if duration > 0 {
		durationText = fmt.Sprintf("%d с", duration)
	}
	// Both occurrence ACL and the current media identity must match. A stale
	// occurrence for a subsequently edited message is not valid context.
	if db != nil && unique != "" && unique == storedUnique && (file == "" || file == storedFile) {
		var raw string
		err := db.QueryRow(`SELECT c.analysis_json FROM video_analysis_occurrences o JOIN video_analysis_cache c ON c.content_hash=o.content_hash AND c.pipeline_version=o.pipeline_version JOIN media_items mi ON mi.chat_id=o.chat_id AND mi.message_id=o.message_id AND (mi.file_unique_id=o.file_unique_id OR (COALESCE(mi.file_unique_id,'')='' AND mi.file_id=?)) AND mi.type IN ('video','video_note') WHERE o.chat_id=? AND o.message_id=? AND o.file_unique_id=? AND length(c.analysis_json)<=? ORDER BY c.created_at DESC, c.rowid DESC LIMIT 1`, storedFile, chatID, message.ID, unique, videomedia.MaxAnalysisBytes).Scan(&raw)
		if err == nil && len(raw) <= videomedia.MaxAnalysisBytes {
			var a videomedia.Analysis
			if json.Unmarshal([]byte(raw), &a) == nil {
				if _, err := videomedia.EncodeAnalysis(a); err == nil {
					status = a.Card(videomedia.Occurrence{ChatID: chatID, MessageID: message.ID, FileUniqueID: unique}).Summary
					if duration <= 0 {
						durationText = fmt.Sprintf("%g с", a.Duration)
					}
					if a.Coverage.Partial {
						status += " (частичный анализ)"
					}
				}
			}
		}
	}
	card := fmt.Sprintf("[Видео, %s; %s; %s]", durationText, status, ref)
	if postURL != "" {
		if post := fixupxPostContext(context.Background(), db, chatID, message.ID, postURL); post != "" {
			card += "\n" + post
		}
	}
	return card
}

func appendVideoContext(text string, message *telebot.Message, chatID int64) string {
	card := combinedMediaContextCard(sqliteDb, chatID, message)
	if card == "" {
		return text
	}
	return strings.TrimSpace(text + "\n" + card)
}

// videoReplyContext includes unseen immediate parents and stored ancestors,
// inheriting only the authenticated current chat when Telegram omits Chat.
func videoReplyContext(current *telebot.Message) string {
	return videoReplyContextWithVideoCards(current, newRequestVideoCards(sqliteDb))
}

func videoReplyContextWithVideoCards(current *telebot.Message, cards *requestVideoCards) string {
	if current == nil || current.Chat == nil {
		return ""
	}
	var lines []string
	seen := map[int]bool{}
	next := current.ReplyTo
	for depth := 0; next != nil && depth < 8; depth++ {
		if next.ID <= 0 || seen[next.ID] || (next.Chat != nil && next.Chat.ID != current.Chat.ID) {
			break
		}
		seen[next.ID] = true
		source := *next
		if sqliteDb != nil {
			if stored := retrieveMessagesByIDs(sqliteDb, current.Chat.ID, map[int]struct{}{next.ID: {}}); len(stored) > 0 {
				source = stored[0]
			}
		}
		if card := cards.card(current.Chat.ID, &source); card != "" {
			lines = append(lines, card)
		}
		next = source.ReplyTo
	}
	return strings.Join(lines, "\n")
}
