package database

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"strings"
	"time"

	_ "github.com/mattn/go-sqlite3"

	"github.com/focusshifter/muxgoob/internal/imagegeneration"
	chatmemory "github.com/focusshifter/muxgoob/internal/memory"
	"github.com/focusshifter/muxgoob/internal/videomedia"
)

var DB *sql.DB

// TxFn is a function that will be called with an active transaction
type TxFn func(*sql.Tx) error

// WithTx executes the given function within a transaction
func WithTx(ctx context.Context, fn TxFn) error {
	tx, err := DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}

	defer func() {
		if p := recover(); p != nil {
			_ = tx.Rollback()
			panic(p) // re-throw panic after rollback
		}
	}()

	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}

	return tx.Commit()
}

// RetryWithBackoff executes the given function with exponential backoff
func RetryWithBackoff(fn func() error) error {
	backoff := 10 * time.Millisecond
	maxRetries := 3
	for i := 0; i < maxRetries; i++ {
		err := fn()
		if err == nil {
			return nil
		}

		// Check for specific SQLite errors that indicate retrying would help
		errStr := err.Error()
		if errStr != "database is locked" && errStr != "database table is locked" && errStr != "busy" {
			return err
		}

		if i < maxRetries-1 { // Don't sleep on the last iteration
			time.Sleep(backoff)
			backoff *= 2
		}
	}
	return fmt.Errorf("max retries exceeded")
}

// Adding a nullable column never guesses authorship for historical reviews.
func ensureSpotifyReviewGeneratedModel(db *sql.DB) error {
	_, err := db.Exec(`ALTER TABLE spotify_reviews ADD COLUMN generated_by_model TEXT`)
	if err != nil && !strings.Contains(err.Error(), "duplicate column name") {
		return err
	}
	return nil
}

func Initialize() {
	var err error
	// Increased busy_timeout to 10 seconds and added other performance settings
	DB, err = sql.Open("sqlite3", "db/muxgoob.sqlite?_journal=WAL&_busy_timeout=10000&_synchronous=NORMAL&cache=shared&_txlock=immediate&_foreign_keys=on")
	if err != nil {
		log.Fatal("[database] Failed to open SQLite DB:", err)
	}

	// Set connection pool settings
	DB.SetMaxOpenConns(2) // Allow 2 connections for better concurrency with WAL mode
	DB.SetMaxIdleConns(2)
	DB.SetConnMaxLifetime(time.Hour) // Recycle connections every hour

	// Create tables if they don't exist
	_, err = DB.Exec(`
		-- Core tables
		CREATE TABLE IF NOT EXISTS users (
			id INTEGER PRIMARY KEY,
			username TEXT,
			first_name TEXT,
			last_name TEXT,
			data TEXT  -- Full JSON for future compatibility
		);

		CREATE TABLE IF NOT EXISTS chats (
			id INTEGER PRIMARY KEY,
			type TEXT,
			title TEXT,
			username TEXT,
			first_name TEXT,
			last_name TEXT,
			data TEXT  -- Full JSON for future compatibility
		);

		CREATE TABLE IF NOT EXISTS messages (
			id INTEGER,
			chat_id INTEGER,
			sender_id INTEGER,  -- References users.id
			reply_to_message_id INTEGER,
			forward_from_id INTEGER,  -- References users.id
			forward_from_chat_id INTEGER,  -- References chats.id
			forward_date INTEGER,
			edit_date INTEGER,
			media_group_id TEXT,
			author_signature TEXT,
			unixtime INTEGER,
			text TEXT,
			caption TEXT,
			data TEXT,  -- Full JSON for future compatibility
			PRIMARY KEY (id, chat_id),
			FOREIGN KEY (chat_id) REFERENCES chats(id),
			FOREIGN KEY (sender_id) REFERENCES users(id),
			FOREIGN KEY (forward_from_id) REFERENCES users(id),
			FOREIGN KEY (forward_from_chat_id) REFERENCES chats(id)
		);

		-- Message content tables
		CREATE TABLE IF NOT EXISTS message_entities (
			message_id INTEGER,
			chat_id INTEGER,
			type TEXT,
			offset INTEGER,
			length INTEGER,
			url TEXT,
			user_id INTEGER,  -- References users.id
			language TEXT,
			is_caption BOOLEAN,  -- true if entity belongs to caption
			FOREIGN KEY (message_id, chat_id) REFERENCES messages(id, chat_id),
			FOREIGN KEY (user_id) REFERENCES users(id)
		);

		CREATE TABLE IF NOT EXISTS media_items (
			message_id INTEGER,
			chat_id INTEGER,
			type TEXT,  -- photo, video, audio, document, sticker, etc.
			file_id TEXT,
			file_unique_id TEXT,
			width INTEGER,  -- for photos/videos
			height INTEGER,  -- for photos/videos
			duration INTEGER,  -- for audio/video
			file_name TEXT,
			mime_type TEXT,
			file_size INTEGER,
			thumb_file_id TEXT,
			data TEXT,  -- Full JSON for future compatibility
			FOREIGN KEY (message_id, chat_id) REFERENCES messages(id, chat_id)
		);

		CREATE TABLE IF NOT EXISTS media_metadata (
			message_id INTEGER NOT NULL,
			chat_id INTEGER NOT NULL,
			media_type TEXT NOT NULL,
			file_id TEXT NOT NULL,
			file_unique_id TEXT,
			model TEXT NOT NULL,
			description TEXT NOT NULL,
			visible_text TEXT,
			tags TEXT,
			status TEXT NOT NULL DEFAULT 'done',
			error TEXT,
			created_at INTEGER DEFAULT (strftime('%s', 'now')),
			updated_at INTEGER DEFAULT (strftime('%s', 'now')),
			PRIMARY KEY (chat_id, message_id, file_id),
			FOREIGN KEY (message_id, chat_id) REFERENCES messages(id, chat_id)
		);

		-- Plugin-specific tables
		CREATE TABLE IF NOT EXISTS birthdays (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			chat_id INTEGER NOT NULL,
			username TEXT NOT NULL,
			birthday TEXT NOT NULL,
			UNIQUE(chat_id, username)
		);

		CREATE TABLE IF NOT EXISTS birthday_notifications (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			chat_id INTEGER NOT NULL DEFAULT 0,
			username TEXT,
			year INTEGER,
			UNIQUE(chat_id, username, year)
		);

		CREATE TABLE IF NOT EXISTS dupe_links (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			url TEXT,
			message_id INTEGER,
			sender_id INTEGER,
			unixtime INTEGER,
			FOREIGN KEY (sender_id) REFERENCES users(id)
		);

		CREATE TABLE IF NOT EXISTS dupe_ignored_domains (
			chat_id INTEGER NOT NULL,
			domain TEXT NOT NULL,
			created_at INTEGER NOT NULL,
			PRIMARY KEY (chat_id, domain)
		);

		-- Twitch streams tables
		CREATE TABLE IF NOT EXISTS helix_streams (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			user_name TEXT,
			started_at DATETIME,
			data TEXT,  -- Full JSON for future compatibility
			UNIQUE(user_name)
		);

		CREATE TABLE IF NOT EXISTS helix_games (
			id TEXT PRIMARY KEY,  -- game_id from Twitch
			data TEXT  -- Full JSON for future compatibility
		);

		-- Stream notifications table
		CREATE TABLE IF NOT EXISTS stream_notifications (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			stream_id TEXT UNIQUE,
			created_at INTEGER DEFAULT (strftime('%s', 'now'))
		);

		-- Spotify reviews table
		CREATE TABLE IF NOT EXISTS spotify_reviews (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			type TEXT NOT NULL,  -- 'album' or 'track'
			item_key TEXT NOT NULL,  -- unique identifier for the item (spotify format)
			review_url TEXT NOT NULL,  -- telegraph URL of the review (may be empty if not published yet)
			review_text TEXT,  -- stored review text
			album_rating REAL,  -- numeric album rating returned by the structured review response
			generated_by_model TEXT,  -- full requested provider/model ID; historical rows remain NULL
			created_at INTEGER DEFAULT (strftime('%s', 'now')),
			UNIQUE(type, item_key)
		);

		CREATE TABLE IF NOT EXISTS person_facts (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			chat_id INTEGER NOT NULL,
			user_id INTEGER NOT NULL,
			facts TEXT NOT NULL,
			version INTEGER NOT NULL,
			created_at INTEGER NOT NULL,
			UNIQUE(chat_id, user_id, version),
			FOREIGN KEY (chat_id) REFERENCES chats(id),
			FOREIGN KEY (user_id) REFERENCES users(id)
		);

		CREATE TABLE IF NOT EXISTS cron_jobs (
			chat_id INTEGER NOT NULL,
			alias TEXT NOT NULL,
			expression TEXT NOT NULL,
			command TEXT NOT NULL,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (chat_id, alias),
			FOREIGN KEY (chat_id) REFERENCES chats(id)
		);

		CREATE INDEX IF NOT EXISTS idx_cron_jobs_chat ON cron_jobs(chat_id);

		CREATE INDEX IF NOT EXISTS idx_messages_unixtime ON messages(unixtime);
		CREATE INDEX IF NOT EXISTS idx_messages_sender ON messages(sender_id);
		CREATE INDEX IF NOT EXISTS idx_media_metadata_chat ON media_metadata(chat_id, status);
		CREATE INDEX IF NOT EXISTS idx_messages_media_group ON messages(media_group_id);
		CREATE INDEX IF NOT EXISTS idx_media_items_file_id ON media_items(file_id);
		CREATE INDEX IF NOT EXISTS idx_dupe_links_url ON dupe_links(url);
		CREATE INDEX IF NOT EXISTS idx_birthday_notifications_username ON birthday_notifications(username);
		CREATE INDEX IF NOT EXISTS idx_helix_streams_user_name ON helix_streams(user_name);
		CREATE INDEX IF NOT EXISTS idx_stream_notifications_stream_id ON stream_notifications(stream_id);
		CREATE INDEX IF NOT EXISTS idx_spotify_reviews_item ON spotify_reviews(type, item_key);
		CREATE INDEX IF NOT EXISTS idx_person_facts_chat_user ON person_facts(chat_id, user_id);
	`)
	if err != nil {
		log.Fatal("[database] Failed to create tables:", err)
	}
	if err := EnsureMediaMessageIndex(DB); err != nil {
		log.Fatal("[database] Failed to create scoped media index:", err)
	}
	if err := imagegeneration.EnsureSchema(DB); err != nil {
		log.Fatal("[database] Failed to create image generation tables:", err)
	}
	if err := videomedia.EnsureSchema(DB); err != nil {
		log.Fatal("[database] Failed to create video analysis tables:", err)
	}
	if err := chatmemory.EnsureSchema(DB); err != nil {
		log.Fatal("[database] Failed to create structured memory tables:", err)
	}

	// Add review_text for older databases (ignore if already exists)
	if _, err := DB.Exec(`ALTER TABLE spotify_reviews ADD COLUMN review_text TEXT`); err != nil {
		if !strings.Contains(err.Error(), "duplicate column name") {
			log.Printf("[database] Failed to add review_text column: %v", err)
		}
	}
	if _, err := DB.Exec(`ALTER TABLE spotify_reviews ADD COLUMN album_rating REAL`); err != nil {
		if !strings.Contains(err.Error(), "duplicate column name") {
			log.Printf("[database] Failed to add album_rating column: %v", err)
		}
	}

	if err := ensureSpotifyReviewGeneratedModel(DB); err != nil {
		log.Fatal("[database] Failed to add review generation model:", err)
	}

	if err := ensureBirthdayNotificationChatScope(); err != nil {
		log.Fatal("[database] Failed to migrate birthday notifications:", err)
	}

	if err := EnsureMessageSearchIndex(DB); err != nil {
		log.Fatal("[database] Failed to initialize message search index:", err)
	}
}

func ensureBirthdayNotificationChatScope() error {
	rows, err := DB.Query(`PRAGMA table_info(birthday_notifications)`)
	if err != nil {
		return err
	}
	defer rows.Close()

	hasChatID := false
	for rows.Next() {
		var cid int
		var name string
		var typ string
		var notNull int
		var defaultValue sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notNull, &defaultValue, &pk); err != nil {
			return err
		}
		if name == "chat_id" {
			hasChatID = true
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}

	if !hasChatID {
		if err := WithTx(context.Background(), func(tx *sql.Tx) error {
			if _, err := tx.Exec(`
				CREATE TABLE birthday_notifications_new (
					id INTEGER PRIMARY KEY AUTOINCREMENT,
					chat_id INTEGER NOT NULL DEFAULT 0,
					username TEXT,
					year INTEGER,
					UNIQUE(chat_id, username, year)
				)`); err != nil {
				return err
			}
			if _, err := tx.Exec(`
				INSERT OR IGNORE INTO birthday_notifications_new (id, chat_id, username, year)
				SELECT id, 0, username, year FROM birthday_notifications`); err != nil {
				return err
			}
			if _, err := tx.Exec(`DROP TABLE birthday_notifications`); err != nil {
				return err
			}
			if _, err := tx.Exec(`ALTER TABLE birthday_notifications_new RENAME TO birthday_notifications`); err != nil {
				return err
			}
			return nil
		}); err != nil {
			return err
		}
	}

	_, err = DB.Exec(`
		CREATE INDEX IF NOT EXISTS idx_birthdays_chat ON birthdays(chat_id);
		CREATE INDEX IF NOT EXISTS idx_birthday_notifications_chat_username ON birthday_notifications(chat_id, username);
	`)
	return err
}

func Close() {
	if DB != nil {
		DB.Close()
	}
}
