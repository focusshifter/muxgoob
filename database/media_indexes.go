package database

import "database/sql"

// EnsureMediaMessageIndex bounds scoped media lookups and child replacement to
// one message instead of scanning the entire retained media archive.
func EnsureMediaMessageIndex(db *sql.DB) error {
	_, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_media_items_chat_message_type ON media_items(chat_id,message_id,type)`)
	return err
}
