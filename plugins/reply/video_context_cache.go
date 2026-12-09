package reply

import (
	"database/sql"
	"github.com/tucnak/telebot"
	"strings"
)

type videoCardKey struct {
	chatID                                               int64
	messageID                                            int
	source                                               videoSource
	hasSource                                            bool
	noteFile, noteUnique                                 string
	noteDuration                                         int
	photoFile, photoUnique, documentFile, documentUnique string
}

// Request-local only: edits, new completed analysis and policy changes are never
// hidden by a cache retained across replies. Payload identity distinguishes two
// versions of the same message even within a single prefill construction.
type requestVideoCards struct {
	cards  map[videoCardKey]string
	render func(int64, *telebot.Message) string
}

func newRequestVideoCards(db *sql.DB) *requestVideoCards {
	return &requestVideoCards{cards: make(map[videoCardKey]string), render: func(chatID int64, m *telebot.Message) string { return combinedMediaContextCard(db, chatID, m) }}
}
func (c *requestVideoCards) card(chatID int64, m *telebot.Message) string {
	if m == nil || m.ID <= 0 || chatID == 0 || (m.Chat != nil && m.Chat.ID != chatID) {
		return ""
	}
	src, ok := videoSourceFromMessage(m)
	key := videoCardKey{chatID: chatID, messageID: m.ID, source: src, hasSource: ok}
	if m.VideoNote != nil {
		key.noteFile = m.VideoNote.FileID
		key.noteUnique = m.VideoNote.FileUniqueID
		key.noteDuration = m.VideoNote.Duration
	}
	if m.Photo != nil {
		key.photoFile = m.Photo.FileID
		key.photoUnique = m.Photo.FileUniqueID
	}
	if m.Document != nil {
		key.documentFile = m.Document.FileID
		key.documentUnique = m.Document.FileUniqueID
	}
	if s, found := c.cards[key]; found {
		return s
	}
	s := c.render(chatID, m)
	c.cards[key] = s
	return s
}
func (c *requestVideoCards) append(text string, m *telebot.Message, chatID int64) string {
	card := c.card(chatID, m)
	if card == "" {
		return text
	}
	return strings.TrimSpace(text + "\n" + card)
}
