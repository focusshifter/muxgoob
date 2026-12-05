package registry

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tucnak/telebot"
)

const chatMembershipTTL = 15 * time.Second
const chatAllowlistSchema = `CREATE TABLE IF NOT EXISTS chat_allowlist (
 chat_id INTEGER PRIMARY KEY,
 title TEXT NOT NULL,
 added_by INTEGER NOT NULL,
 added_at INTEGER NOT NULL
)`

type membershipEntry struct {
	allowed bool
	expires time.Time
}
type chatAccessPolicy struct {
	db          *sql.DB
	bot         *BotWrapper
	ownerID     int64
	mu          sync.Mutex
	members     map[int64]membershipEntry
	testAllowed func(context.Context, int64) bool
}

var chatAccess atomic.Pointer[chatAccessPolicy]

// InitChatAccess installs the mandatory runtime policy without importing database.
// Startup must treat any error as fatal, before plugins or polling start.
func InitChatAccess(db *sql.DB, bot *BotWrapper, ownerID int64) error {
	// Install a denying policy even on failed initialization: never fall back to legacy access.
	p := &chatAccessPolicy{}
	chatAccess.Store(p)
	if db == nil || bot == nil || bot.Bot == nil || bot.Me == nil || bot.Me.ID <= 0 || ownerID <= 0 {
		return errors.New("chat access requires a database, initialized bot and positive owner_user_id")
	}
	if _, err := db.Exec(chatAllowlistSchema); err != nil {
		return fmt.Errorf("initialize chat allowlist: %w", err)
	}
	chatAccess.Store(&chatAccessPolicy{db: db, bot: bot, ownerID: ownerID, members: make(map[int64]membershipEntry)})
	return nil
}

// SetChatAccessForTest installs a predicate and returns a cleanup restoring the old policy.
// It must not be used concurrently with other global-policy tests or in production.
func SetChatAccessForTest(allowed func(context.Context, int64) bool) func() {
	old := chatAccess.Swap(&chatAccessPolicy{testAllowed: allowed})
	return func() { chatAccess.Store(old) }
}

// ChatAllowed reads the allowlist fresh on every call. Only membership is cached.
// An uninstalled policy preserves legacy isolated unit tests; startup must install it.
func ChatAllowed(ctx context.Context, chatID int64) bool {
	p := chatAccess.Load()
	if p == nil {
		return true
	}
	if p.testAllowed != nil {
		return p.testAllowed(ctx, chatID)
	}
	if !p.valid() || ctx.Err() != nil || chatID == 0 {
		return false
	}
	if chatID == p.ownerID {
		return true
	}
	listed, err := p.listed(ctx, chatID)
	if err != nil || !listed {
		return false
	}
	allowed, err := p.membership(ctx, chatID, false)
	return err == nil && allowed
}

func (p *chatAccessPolicy) valid() bool {
	return p != nil && p.db != nil && p.bot != nil && p.bot.Bot != nil && p.bot.Me != nil && p.bot.Me.ID > 0 && p.ownerID > 0
}

// IsWhitelistAdmin deliberately ignores mutable usernames and group-admin roles.
func IsWhitelistAdmin(m *telebot.Message) bool {
	p := chatAccess.Load()
	return p.valid() && m != nil && m.Chat != nil && m.Sender != nil &&
		m.Chat.Type == telebot.ChatPrivate && m.Chat.ID == p.ownerID && int64(m.Sender.ID) == p.ownerID
}

func (p *chatAccessPolicy) listed(ctx context.Context, chatID int64) (bool, error) {
	var id int64
	err := p.db.QueryRowContext(ctx, `SELECT chat_id FROM chat_allowlist WHERE chat_id = ?`, chatID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (p *chatAccessPolicy) membership(ctx context.Context, chatID int64, fresh bool) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	// Serialize refresh and invalidation so a completed remove cannot leave a stale cache write.
	p.mu.Lock()
	defer p.mu.Unlock()
	// Successful membership is never a reusable admission proof: the bot may
	// have been removed since the last check. Only negative answers are cached.
	if entry, ok := p.members[chatID]; !fresh && ok && !entry.allowed && time.Now().Before(entry.expires) {
		return entry.allowed, nil
	}
	raw, err := p.bot.Bot.Raw("getChatMember", map[string]interface{}{"chat_id": chatID, "user_id": p.bot.Me.ID})
	if err != nil {
		delete(p.members, chatID)
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	var result struct {
		OK     bool `json:"ok"`
		Result struct {
			Status   string `json:"status"`
			IsMember bool   `json:"is_member"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		delete(p.members, chatID)
		return false, err
	}
	if !result.OK {
		delete(p.members, chatID)
		return false, errors.New("getChatMember failed")
	}
	status := result.Result.Status
	allowed := status == "member" || status == "administrator" || status == "creator" || (status == "restricted" && result.Result.IsMember)
	p.members[chatID] = membershipEntry{allowed: allowed, expires: time.Now().Add(chatMembershipTTL)}
	return allowed, nil
}

// ParseWhitelistChatID accepts canonical nonzero decimal Telegram IDs only.
func ParseWhitelistChatID(token string) (int64, error) {
	id, err := strconv.ParseInt(token, 10, 64)
	if err != nil || id == 0 || strconv.FormatInt(id, 10) != token {
		return 0, errors.New("invalid chat_id: use a nonzero canonical decimal ID")
	}
	return id, nil
}

type WhitelistEntry struct {
	ChatID  int64
	Title   string
	AddedBy int64
	AddedAt int64
}
type WhitelistStatus struct {
	Listed      bool
	Member      bool
	OwnerExempt bool
}

// AddWhitelistedChat is callable only with the genuine owner's private message.
func AddWhitelistedChat(ctx context.Context, m *telebot.Message, chatID int64) error {
	p := chatAccess.Load()
	if !IsWhitelistAdmin(m) || chatID == 0 {
		return errors.New("not authorized")
	}
	member, err := p.membership(ctx, chatID, true)
	if err != nil {
		return err
	}
	if !member {
		return errors.New("bot is not a member of that chat")
	}
	raw, err := p.bot.Bot.Raw("getChat", map[string]interface{}{"chat_id": chatID})
	if err != nil {
		return err
	}
	var info struct {
		OK     bool `json:"ok"`
		Result struct {
			ID    int64  `json:"id"`
			Type  string `json:"type"`
			Title string `json:"title"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &info); err != nil {
		return err
	}
	if !info.OK || info.Result.ID != chatID {
		return errors.New("could not verify target chat")
	}
	switch info.Result.Type {
	case "private", "group", "supergroup", "channel":
	default:
		return errors.New("unknown target chat type")
	}
	_, err = p.db.ExecContext(ctx, `INSERT INTO chat_allowlist(chat_id,title,added_by,added_at) VALUES(?,?,?,?) ON CONFLICT(chat_id) DO UPDATE SET title=excluded.title`, chatID, info.Result.Title, p.ownerID, time.Now().Unix())
	if err != nil {
		return err
	}
	var persistedID int64
	return p.db.QueryRowContext(ctx, `SELECT chat_id FROM chat_allowlist WHERE chat_id=?`, chatID).Scan(&persistedID)
}

func RemoveWhitelistedChat(ctx context.Context, m *telebot.Message, chatID int64) error {
	p := chatAccess.Load()
	if !IsWhitelistAdmin(m) {
		return errors.New("not authorized")
	}
	if _, err := p.db.ExecContext(ctx, `DELETE FROM chat_allowlist WHERE chat_id=?`, chatID); err != nil {
		return err
	}
	p.mu.Lock()
	delete(p.members, chatID)
	p.mu.Unlock()
	listed, err := p.listed(ctx, chatID)
	if err != nil {
		return err
	}
	if listed {
		return errors.New("allowlist row was not removed")
	}
	return nil
}

func CheckWhitelistedChat(ctx context.Context, m *telebot.Message, chatID int64) (WhitelistStatus, error) {
	p := chatAccess.Load()
	var status WhitelistStatus
	if !IsWhitelistAdmin(m) {
		return status, errors.New("not authorized")
	}
	status.OwnerExempt = chatID == p.ownerID
	var err error
	status.Listed, err = p.listed(ctx, chatID)
	if err != nil || (!status.Listed && !status.OwnerExempt) {
		return status, err
	}
	if status.OwnerExempt {
		return status, nil
	}
	status.Member, err = p.membership(ctx, chatID, true)
	return status, err
}

// ListWhitelistedChats is bounded; callers paginate with offset, never load all rows.
func ListWhitelistedChats(ctx context.Context, m *telebot.Message, offset int) ([]WhitelistEntry, error) {
	p := chatAccess.Load()
	if !IsWhitelistAdmin(m) || offset < 0 {
		return nil, errors.New("not authorized")
	}
	rows, err := p.db.QueryContext(ctx, `SELECT chat_id,title,added_by,added_at FROM chat_allowlist ORDER BY chat_id LIMIT 50 OFFSET ?`, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var entries []WhitelistEntry
	for rows.Next() {
		var entry WhitelistEntry
		if err := rows.Scan(&entry.ChatID, &entry.Title, &entry.AddedBy, &entry.AddedAt); err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}
