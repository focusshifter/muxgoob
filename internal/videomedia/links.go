package videomedia

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"unicode/utf8"

	"github.com/focusshifter/muxgoob/internal/fixupx"
	"github.com/focusshifter/muxgoob/internal/telegrammedia"
	"github.com/tucnak/telebot"
)

// LinkPreview is message-scoped, untrusted source metadata. It must never be
// copied into the global, content-hash-keyed video Analysis artifact. VideoURL
// is private transport data, not an authorization token or a model-facing URL.
type LinkPreview struct{ PostURL, Title, Description, VideoURL, State string }

func canonicalLink(postURL string) string {
	links := fixupx.ExtractLinks(&telebot.Message{Entities: []telebot.MessageEntity{{Type: telebot.EntityTextLink, URL: postURL}}})
	if len(links) != 1 {
		return ""
	}
	return links[0]
}

func LinkFileID(postURL string) string {
	if canonical := canonicalLink(postURL); canonical != "" {
		return "fixupx:" + canonical
	}
	return ""
}

// LinkUniqueID is an opaque source identity, NOT a hash of downloaded bytes.
func LinkUniqueID(postURL string) string {
	canonical := canonicalLink(postURL)
	if canonical == "" {
		return ""
	}
	hash := sha256.Sum256([]byte(canonical))
	return "fixupx:" + hex.EncodeToString(hash[:])
}

func EnsureLinkPreviews(db *sql.DB) error {
	if db == nil {
		return errors.New("nil video database")
	}
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS video_link_previews (
 chat_id INTEGER NOT NULL, message_id INTEGER NOT NULL, post_url TEXT NOT NULL,
 title TEXT NOT NULL DEFAULT '' CHECK(length(CAST(title AS BLOB))<=8192),
 description TEXT NOT NULL DEFAULT '' CHECK(length(CAST(description AS BLOB))<=32768),
 video_url TEXT NOT NULL DEFAULT '',
 state TEXT NOT NULL DEFAULT 'pending' CHECK(state IN ('pending','ready','no_video','failed')),
 PRIMARY KEY(chat_id,message_id));`)
	return err
}

func GetLinkPreview(ctx context.Context, db *sql.DB, chatID int64, messageID int) (LinkPreview, error) {
	var p LinkPreview
	if db == nil || chatID == 0 || messageID <= 0 {
		return p, errors.New("invalid link preview source")
	}
	err := db.QueryRowContext(ctx, `SELECT post_url,title,description,video_url,state FROM video_link_previews WHERE chat_id=? AND message_id=?`, chatID, messageID).Scan(&p.PostURL, &p.Title, &p.Description, &p.VideoURL, &p.State)
	return p, err
}

func validatePreview(p LinkPreview) error {
	if canonicalLink(p.PostURL) != p.PostURL || p.PostURL == "" {
		return errors.New("canonical FixupX post URL required")
	}
	if len(p.Title) > 8192 || len(p.Description) > 32768 || !utf8.ValidString(p.Title) || !utf8.ValidString(p.Description) || !utf8.ValidString(p.VideoURL) {
		return errors.New("invalid or oversized link preview metadata")
	}
	switch p.State {
	case "pending", "ready", "no_video", "failed":
		return nil
	}
	return errors.New("invalid link preview state")
}

// SaveLinkPreview refuses stale resolver results for a different post. The
// absent-row path supports explicit historical resolution only: validate the
// stored source, then use its exact JSON as a SQL compare-and-swap predicate.
// Neither path performs network I/O. Host callers must also check current ACLs.
func SaveLinkPreview(ctx context.Context, db *sql.DB, chatID int64, messageID int, p LinkPreview) error {
	if db == nil || chatID == 0 || messageID <= 0 {
		return errors.New("invalid link preview source")
	}
	if err := validatePreview(p); err != nil {
		return err
	}
	result, err := db.ExecContext(ctx, `UPDATE video_link_previews SET title=?,description=?,video_url=?,state=? WHERE chat_id=? AND message_id=? AND post_url=?`, p.Title, p.Description, p.VideoURL, p.State, chatID, messageID, p.PostURL)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil || n > 0 {
		return err
	}
	var existing string
	err = db.QueryRowContext(ctx, `SELECT post_url FROM video_link_previews WHERE chat_id=? AND message_id=?`, chatID, messageID).Scan(&existing)
	if err == nil {
		return sql.ErrNoRows
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var raw string
	if err := db.QueryRowContext(ctx, `SELECT data FROM messages WHERE chat_id=? AND id=?`, chatID, messageID).Scan(&raw); err != nil {
		return err
	}
	var m telebot.Message
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return err
	}
	links := fixupx.ExtractLinks(&m)
	if telegrammedia.Video(&m) != nil || m.VideoNote != nil || len(links) == 0 || links[0] != p.PostURL {
		return sql.ErrNoRows
	}
	result, err = db.ExecContext(ctx, `INSERT INTO video_link_previews(chat_id,message_id,post_url,title,description,video_url,state)
 SELECT ?,?,?,?,?,?,? FROM messages WHERE chat_id=? AND id=? AND data=?
 ON CONFLICT(chat_id,message_id) DO UPDATE SET title=excluded.title,description=excluded.description,video_url=excluded.video_url,state=excluded.state
 WHERE video_link_previews.post_url=excluded.post_url`, chatID, messageID, p.PostURL, p.Title, p.Description, p.VideoURL, p.State, chatID, messageID, raw)
	if err != nil {
		return err
	}
	n, err = result.RowsAffected()
	if err == nil && n == 0 {
		return sql.ErrNoRows
	}
	return err
}

// UpsertPendingLinkTx preserves metadata and terminal state on same-post edits.
func UpsertPendingLinkTx(ctx context.Context, tx *sql.Tx, chatID int64, messageID int, postURL string) error {
	if tx == nil || chatID == 0 || messageID <= 0 {
		return errors.New("invalid link preview source")
	}
	p := LinkPreview{PostURL: postURL, State: "pending"}
	if err := validatePreview(p); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO video_link_previews(chat_id,message_id,post_url) VALUES(?,?,?)
 ON CONFLICT(chat_id,message_id) DO UPDATE SET post_url=excluded.post_url,title='',description='',video_url='',state='pending'
 WHERE video_link_previews.post_url<>excluded.post_url`, chatID, messageID, postURL)
	return err
}

func DeleteLinkPreviewTx(ctx context.Context, tx *sql.Tx, chatID int64, messageID int) error {
	if tx == nil || chatID == 0 || messageID <= 0 {
		return errors.New("invalid link preview source")
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM video_link_previews WHERE chat_id=? AND message_id=?`, chatID, messageID)
	return err
}
