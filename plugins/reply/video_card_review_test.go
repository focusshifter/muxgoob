package reply

import (
	"strconv"
	"strings"
	"testing"

	"github.com/tucnak/telebot"
)

func TestHistoricUnloadedLongCaptionParentKeepsVideoCard(t *testing.T) {
	old := sqliteDb
	sqliteDb = nil
	t.Cleanup(func() { sqliteDb = old })
	parent := &telebot.Message{ID: 71, Caption: strings.Repeat("я", 2000), VideoNote: &telebot.VideoNote{Duration: 17}}
	historical := telebot.Message{ID: 72, Chat: &telebot.Chat{ID: 100}, Sender: &telebot.User{ID: 1, Username: "alice"}, Text: "historic reply", ReplyTo: parent}
	current := &telebot.Message{ID: 73, Chat: historical.Chat, Sender: historical.Sender}
	got := buildNoAssPrefill([]telebot.Message{historical}, "question", "", "", 0, current, nil)
	card := videoContextCard(nil, 100, parent)
	if !strings.Contains(got, card) {
		t.Fatalf("parent card lost: %s", got)
	}
	start := strings.Index(got, `: "`)
	end := strings.Index(got, `"]: historic reply`)
	if start < 0 || end < 0 {
		t.Fatalf("missing quoted parent: %s", got)
	}
	source, err := strconv.Unquote(got[start+2 : end+1])
	if err != nil || len([]rune(source)) > 1500 {
		t.Fatalf("parent source exceeds final budget: runes=%d err=%v", len([]rune(source)), err)
	}
}
