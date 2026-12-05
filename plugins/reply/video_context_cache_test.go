package reply

import (
	"fmt"
	"github.com/tucnak/telebot"
	"testing"
)

func TestPrefillVideoCardChecksAreMemoizedIncludingEmptyResults(t *testing.T) {
	old := sqliteDb
	sqliteDb = nil
	defer func() { sqliteDb = old }()
	chat := &telebot.Chat{ID: 11}
	user := &telebot.User{ID: 9, Username: "u"}
	parent := telebot.Message{ID: 1, Chat: chat, Sender: user, Text: "parent"}
	child := telebot.Message{ID: 2, Chat: chat, Sender: user, Text: "child", ReplyTo: &parent}
	current := telebot.Message{ID: 3, Chat: chat, Sender: user, Text: "followup", ReplyTo: &child}
	cards := newRequestVideoCards(nil)
	counts := map[int]int{}
	cards.render = func(_ int64, m *telebot.Message) string { counts[m.ID]++; return "" }
	buildNoAssPrefillWithVideoCards([]telebot.Message{parent, child, current}, current.Text, "", "", 0, &current, nil, cards)
	for _, id := range []int{1, 2, 3} {
		if counts[id] != 1 {
			t.Fatalf("message %d scanned %d times", id, counts[id])
		}
	}
}
func TestRequestVideoCardCacheDoesNotCrossIdentityChatOrRequest(t *testing.T) {
	makeCards := func() *requestVideoCards {
		c := newRequestVideoCards(nil)
		calls := 0
		c.render = func(chat int64, m *telebot.Message) string { calls++; return fmt.Sprintf("%d:%d", chat, calls) }
		return c
	}
	c := makeCards()
	m := &telebot.Message{ID: 7, Video: &telebot.Video{File: telebot.File{FileID: "A"}}}
	first := c.card(11, m)
	if c.card(11, m) != first {
		t.Fatal("duplicate not memoized")
	}
	m.Video.FileID = "B"
	if c.card(11, m) == first {
		t.Fatal("edited source reused old card")
	}
	if c.card(22, m) == first {
		t.Fatal("cross-chat cache key")
	}
	m.Chat = &telebot.Chat{ID: 22}
	if c.card(11, m) != "" {
		t.Fatal("foreign payload bypassed guard")
	}
	fresh := makeCards()
	if got := fresh.card(22, m); got != "22:1" {
		t.Fatal("cache survived request", got)
	}
}
