package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/focusshifter/muxgoob/internal/fixupx"
	"github.com/focusshifter/muxgoob/internal/telegrammedia"
	"github.com/focusshifter/muxgoob/internal/videomedia"
	"github.com/tucnak/telebot"
)

// SaveIncomingMessage atomically upserts one Telegram message and replaces its
// child entities/media. It is safe to call again for duplicate deliveries or
// edited messages.
func SaveIncomingMessage(ctx context.Context, db *sql.DB, message *telebot.Message) (bool, error) {
	return saveMessage(ctx, db, message, false)
}

// SaveReferencedVideoMessage materializes an unseen video or linked-post parent
// in the trusted current chat. It never dispatches or recursively saves references.
// The bool reports an insertion; known parents and parents without a source are skipped.
func SaveReferencedVideoMessage(ctx context.Context, db *sql.DB, currentChatID int64, parent *telebot.Message) (bool, error) {
	if parent == nil {
		return false, nil
	}
	if currentChatID == 0 || parent.ID == 0 {
		return false, errors.New("current chat and nonzero parent message ID are required")
	}
	if parent.Chat != nil && parent.Chat.ID != currentChatID {
		return false, errors.New("referenced message belongs to another chat")
	}
	if telegrammedia.Video(parent) == nil && parent.VideoNote == nil && len(fixupx.ExtractLinks(parent)) == 0 {
		return false, nil
	}
	message := *parent
	if message.Chat == nil {
		message.Chat = &telebot.Chat{ID: currentChatID}
	}
	return saveMessage(ctx, db, &message, true)
}

func saveMessage(ctx context.Context, db *sql.DB, message *telebot.Message, insertOnly bool) (bool, error) {
	if db == nil {
		return false, errors.New("database is not initialized")
	}
	if message == nil || message.Chat == nil {
		return false, errors.New("message and chat are required")
	}

	messageData, err := json.Marshal(message)
	if err != nil {
		return false, fmt.Errorf("marshal message: %w", err)
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin message transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var senderID interface{}
	if message.Sender != nil {
		senderID = message.Sender.ID
	}
	users := []*telebot.User{message.Sender, message.OriginalSender}
	for _, entity := range append(append([]telebot.MessageEntity(nil), message.Entities...), message.CaptionEntities...) {
		users = append(users, entity.User)
	}
	for _, user := range users {
		if err := upsertTelegramUser(ctx, tx, user, insertOnly); err != nil {
			return false, err
		}
	}
	if err := upsertTelegramChat(ctx, tx, message.Chat, insertOnly); err != nil {
		return false, err
	}
	if err := upsertTelegramChat(ctx, tx, message.OriginalChat, insertOnly); err != nil {
		return false, err
	}

	messageConflict := `DO NOTHING`
	if !insertOnly {
		messageConflict = `DO UPDATE SET
			sender_id=excluded.sender_id,
			reply_to_message_id=excluded.reply_to_message_id,
			forward_from_id=excluded.forward_from_id,
			forward_from_chat_id=excluded.forward_from_chat_id,
			forward_date=excluded.forward_date,
			edit_date=excluded.edit_date,
			media_group_id=excluded.media_group_id,
			author_signature=excluded.author_signature,
			unixtime=excluded.unixtime,
			text=excluded.text,
			caption=excluded.caption,
			data=excluded.data
		WHERE messages.data <> excluded.data`
	}
	messageResult, err := tx.ExecContext(ctx, `
		INSERT INTO messages (
			id, chat_id, sender_id, reply_to_message_id, forward_from_id,
			forward_from_chat_id, forward_date, edit_date, media_group_id,
			author_signature, unixtime, text, caption, data
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id, chat_id) `+messageConflict,
		message.ID, message.Chat.ID, senderID,
		messageID(message.ReplyTo), userID(message.OriginalSender),
		chatID(message.OriginalChat), message.OriginalUnixtime, message.LastEdit,
		message.AlbumID, message.Signature, message.Time().Unix(),
		message.Text, message.Caption, string(messageData))
	if err != nil {
		return false, fmt.Errorf("upsert message: %w", err)
	}
	changed, err := messageResult.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("inspect message upsert: %w", err)
	}
	if changed == 0 {
		if insertOnly {
			// Roll back even reference metadata writes on a skipped parent.
			return false, nil
		}
		if err := tx.Commit(); err != nil {
			return false, fmt.Errorf("commit duplicate message transaction: %w", err)
		}
		return false, nil
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM message_entities WHERE message_id=? AND chat_id=?`, message.ID, message.Chat.ID); err != nil {
		return false, fmt.Errorf("replace message entities: %w", err)
	}
	if err := insertEntities(ctx, tx, message, message.Entities, false); err != nil {
		return false, err
	}
	if err := insertEntities(ctx, tx, message, message.CaptionEntities, true); err != nil {
		return false, err
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM media_items WHERE message_id=? AND chat_id=?`, message.ID, message.Chat.ID); err != nil {
		return false, fmt.Errorf("replace media items: %w", err)
	}
	if message.Photo != nil {
		photoData, err := json.Marshal(message.Photo)
		if err != nil {
			return false, fmt.Errorf("marshal photo: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO media_items (
				message_id, chat_id, type, file_id, file_unique_id,
				width, height, file_size, data
			) VALUES (?, ?, 'photo', ?, '', ?, ?, ?, ?)`,
			message.ID, message.Chat.ID, message.Photo.FileID,
			message.Photo.Width, message.Photo.Height, message.Photo.FileSize,
			string(photoData)); err != nil {
			return false, fmt.Errorf("insert photo: %w", err)
		}
	}

	if video := telegrammedia.Video(message); video != nil {
		if err := insertVideoMedia(ctx, tx, message, "video", video.File, video.Width, video.Height, video.Duration, video.MIME, video.Thumbnail, telegrammedia.VideoSource(message)); err != nil {
			return false, err
		}
	}
	if message.VideoNote != nil {
		note := message.VideoNote
		// Telegram supplies the source diameter, independently of its thumbnail.
		if err := insertVideoMedia(ctx, tx, message, "video_note", note.File, note.Length, note.Length, note.Duration, "", note.Thumbnail, note); err != nil {
			return false, err
		}
	}

	var source *telebot.File
	if video := telegrammedia.Video(message); video != nil {
		source = &video.File
	} else if message.VideoNote != nil {
		source = &message.VideoNote.File
	} else if links := fixupx.ExtractLinks(message); len(links) > 0 {
		// Only the first linked post is a source. Never synthesize Telegram media
		// in messages.data or turn the source identity into a content-byte hash.
		postURL := links[0]
		if err := videomedia.UpsertPendingLinkTx(ctx, tx, message.Chat.ID, message.ID, postURL); err != nil {
			return false, fmt.Errorf("persist linked preview: %w", err)
		}
		source = &telebot.File{FileID: videomedia.LinkFileID(postURL), FileUniqueID: videomedia.LinkUniqueID(postURL)}
		if err := insertVideoMedia(ctx, tx, message, "video", *source, 0, 0, 0, "", nil, struct {
			Kind    string `json:"kind"`
			PostURL string `json:"post_url"`
		}{"fixupx", postURL}); err != nil {
			return false, err
		}
	}
	if source == nil || telegrammedia.Video(message) != nil || message.VideoNote != nil {
		if err := videomedia.DeleteLinkPreviewTx(ctx, tx, message.Chat.ID, message.ID); err != nil {
			return false, fmt.Errorf("delete obsolete linked preview: %w", err)
		}
	}

	if !insertOnly {
		// Persist work with the source, including edits received without plugin
		// dispatch. Referenced/history parents must never trigger automatic work.
		if source != nil {
			if err := videomedia.EnqueueAnalysisJobTx(ctx, tx, videomedia.AnalysisJob{
				ChatID: message.Chat.ID, MessageID: message.ID,
				FileID: source.FileID, FileUniqueID: source.FileUniqueID,
			}); err != nil {
				return false, fmt.Errorf("enqueue video analysis: %w", err)
			}
		} else if err := videomedia.DeleteAnalysisJobTx(ctx, tx, message.Chat.ID, message.ID); err != nil {
			return false, fmt.Errorf("delete obsolete video analysis job: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit message transaction: %w", err)
	}
	return true, nil
}

func insertVideoMedia(ctx context.Context, tx *sql.Tx, message *telebot.Message, kind string, file telebot.File, width, height, duration int, mime string, thumb *telebot.Photo, media interface{}) error {
	data, err := json.Marshal(media)
	if err != nil {
		return fmt.Errorf("marshal %s: %w", kind, err)
	}
	var thumbID string
	if thumb != nil {
		thumbID = thumb.FileID
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO media_items (
			message_id, chat_id, type, file_id, file_unique_id, width, height,
			duration, mime_type, file_size, thumb_file_id, data
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		message.ID, message.Chat.ID, kind, file.FileID, file.FileUniqueID,
		width, height, duration, mime, file.FileSize, thumbID, string(data)); err != nil {
		return fmt.Errorf("insert %s: %w", kind, err)
	}
	return nil
}

func upsertTelegramUser(ctx context.Context, tx *sql.Tx, user *telebot.User, insertOnly bool) error {
	if user == nil {
		return nil
	}
	data, err := json.Marshal(user)
	if err != nil {
		return fmt.Errorf("marshal user %d: %w", user.ID, err)
	}
	conflict := `DO NOTHING`
	if !insertOnly {
		conflict = `DO UPDATE SET username=excluded.username,first_name=excluded.first_name,last_name=excluded.last_name,data=excluded.data`
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO users (id,username,first_name,last_name,data) VALUES (?,?,?,?,?) ON CONFLICT(id) `+conflict, user.ID, user.Username, user.FirstName, user.LastName, string(data)); err != nil {
		return fmt.Errorf("upsert user %d: %w", user.ID, err)
	}
	return nil
}

func upsertTelegramChat(ctx context.Context, tx *sql.Tx, chat *telebot.Chat, insertOnly bool) error {
	if chat == nil {
		return nil
	}
	data, err := json.Marshal(chat)
	if err != nil {
		return fmt.Errorf("marshal chat %d: %w", chat.ID, err)
	}
	conflict := `DO NOTHING`
	if !insertOnly {
		conflict = `DO UPDATE SET type=excluded.type,title=excluded.title,username=excluded.username,first_name=excluded.first_name,last_name=excluded.last_name,data=excluded.data`
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO chats (id,type,title,username,first_name,last_name,data) VALUES (?,?,?,?,?,?,?) ON CONFLICT(id) `+conflict, chat.ID, chat.Type, chat.Title, chat.Username, chat.FirstName, chat.LastName, string(data)); err != nil {
		return fmt.Errorf("upsert chat %d: %w", chat.ID, err)
	}
	return nil
}

func insertEntities(ctx context.Context, tx *sql.Tx, message *telebot.Message, entities []telebot.MessageEntity, isCaption bool) error {
	for _, entity := range entities {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO message_entities (
				message_id, chat_id, type, offset, length, url, user_id, language, is_caption
			) VALUES (?, ?, ?, ?, ?, ?, ?, '', ?)`,
			message.ID, message.Chat.ID, entity.Type, entity.Offset, entity.Length,
			entity.URL, userID(entity.User), isCaption); err != nil {
			return fmt.Errorf("insert message entity: %w", err)
		}
	}
	return nil
}

func messageID(message *telebot.Message) interface{} {
	if message == nil {
		return nil
	}
	return message.ID
}

func userID(user *telebot.User) interface{} {
	if user == nil {
		return nil
	}
	return user.ID
}

func chatID(chat *telebot.Chat) interface{} {
	if chat == nil {
		return nil
	}
	return chat.ID
}
