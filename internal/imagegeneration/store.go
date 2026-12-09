// Package imagegeneration stores exact generation requests and their delivered messages.
package imagegeneration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

type Record struct {
	ID                                                                  int64
	ChatID                                                              int64
	SourceMessageID                                                     int
	Prompt, RevisedPrompt, Provider, Model, Size, Quality, OutputFormat string
	CreatedAt                                                           int64
}

func EnsureSchema(db *sql.DB) error {
	if db == nil {
		return errors.New("image generation database is nil")
	}
	_, err := db.Exec(`
 CREATE TABLE IF NOT EXISTS image_generations (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 chat_id INTEGER NOT NULL,
 source_message_id INTEGER NOT NULL,
 prompt TEXT NOT NULL,
 revised_prompt TEXT NOT NULL,
 prompt_search TEXT NOT NULL,
 revised_prompt_search TEXT NOT NULL,
 provider TEXT NOT NULL,
 model TEXT NOT NULL,
 size TEXT NOT NULL,
 quality TEXT NOT NULL,
 output_format TEXT NOT NULL,
 created_at INTEGER NOT NULL,
 UNIQUE(id, chat_id)
 );
 CREATE TABLE IF NOT EXISTS image_generation_messages (
 chat_id INTEGER NOT NULL,
 message_id INTEGER NOT NULL CHECK(message_id > 0),
 generation_id INTEGER NOT NULL,
 method TEXT NOT NULL,
 file_id TEXT NOT NULL,
 file_unique_id TEXT NOT NULL,
 PRIMARY KEY(chat_id, message_id),
 FOREIGN KEY(generation_id, chat_id) REFERENCES image_generations(id, chat_id)
 );
 CREATE INDEX IF NOT EXISTS image_generations_chat_created ON image_generations(chat_id, created_at, id);
 CREATE INDEX IF NOT EXISTS image_generation_messages_generation ON image_generation_messages(generation_id, chat_id);`)
	return err
}

func Save(ctx context.Context, db *sql.DB, record Record) (int64, error) {
	if db == nil {
		return 0, errors.New("image generation database is nil")
	}
	if record.ChatID == 0 || record.SourceMessageID < 0 || strings.TrimSpace(record.Prompt) == "" || record.CreatedAt < 0 {
		return 0, errors.New("invalid image generation record")
	}
	if record.CreatedAt == 0 {
		record.CreatedAt = time.Now().Unix()
	}
	result, err := db.ExecContext(ctx, `INSERT INTO image_generations
 (chat_id, source_message_id, prompt, revised_prompt, provider, model, size, quality, output_format, created_at, prompt_search, revised_prompt_search)
 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, record.ChatID, record.SourceMessageID, record.Prompt, record.RevisedPrompt, record.Provider, record.Model, record.Size, record.Quality, record.OutputFormat, record.CreatedAt, strings.ToLower(record.Prompt), strings.ToLower(record.RevisedPrompt))
	if err != nil {
		return 0, err
	}
	return result.LastInsertId()
}

// Link binds a successful Telegram delivery without permitting cross-chat records
// or silently replacing an existing message's provenance. Repeating a link is safe.
func Link(ctx context.Context, db *sql.DB, generationID int64, chatID int64, messageID int, method, fileID, fileUniqueID string) error {
	if db == nil {
		return errors.New("image generation database is nil")
	}
	if messageID <= 0 || generationID <= 0 {
		return errors.New("invalid image generation delivery ID")
	}
	result, err := db.ExecContext(ctx, `INSERT INTO image_generation_messages(chat_id, message_id, generation_id, method, file_id, file_unique_id)
 SELECT chat_id, ?, id, ?, ?, ? FROM image_generations WHERE id = ? AND chat_id = ?
 ON CONFLICT(chat_id, message_id) DO UPDATE SET generation_id = excluded.generation_id
 WHERE image_generation_messages.generation_id = excluded.generation_id`, messageID, method, fileID, fileUniqueID, generationID, chatID)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("image generation delivery scope mismatch or conflicting link")
	}
	return nil
}

func GetForMessage(ctx context.Context, db *sql.DB, chatID int64, messageID int) (*Record, error) {
	if db == nil {
		return nil, errors.New("image generation database is nil")
	}
	var r Record
	err := db.QueryRowContext(ctx, `SELECT g.id, g.chat_id, g.source_message_id, g.prompt, g.revised_prompt,
 g.provider, g.model, g.size, g.quality, g.output_format, g.created_at
 FROM image_generations g JOIN image_generation_messages m ON m.generation_id = g.id AND m.chat_id = g.chat_id
 WHERE m.chat_id = ? AND m.message_id = ?`, chatID, messageID).Scan(&r.ID, &r.ChatID, &r.SourceMessageID, &r.Prompt, &r.RevisedPrompt, &r.Provider, &r.Model, &r.Size, &r.Quality, &r.OutputFormat, &r.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}
