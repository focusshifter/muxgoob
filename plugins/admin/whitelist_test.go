package admin

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/focusshifter/muxgoob/registry"
	"github.com/tucnak/telebot"
)

type whitelistTransport func(*http.Request) (*http.Response, error)

func (f whitelistTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestWhitelistPrivateNumericOwnerCommands(t *testing.T) {
	restore := registry.SetChatAccessForTest(func(_ context.Context, _ int64) bool { return false })
	defer restore()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	oldBot := registry.Bot
	defer func() { registry.Bot = oldBot }()
	var sent []string
	apiCalls := 0
	bot := &registry.BotWrapper{Bot: &telebot.Bot{Me: &telebot.User{ID: 42}, Token: "fake"}, SendFunc: func(_ telebot.Recipient, what interface{}, opts ...interface{}) (*telebot.Message, error) {
		sent = append(sent, what.(string))
		return nil, nil
	}}
	registry.Bot = bot
	client := http.DefaultClient
	defer func() { http.DefaultClient = client }()
	http.DefaultClient = &http.Client{Transport: whitelistTransport(func(r *http.Request) (*http.Response, error) {
		apiCalls++
		response := `{"ok":true,"result":{"status":"member"}}`
		if strings.HasSuffix(r.URL.Path, "getChat") {
			response = `{"ok":true,"result":{"id":-100,"type":"supergroup","title":"<b>untrusted</b>\n!whitelist remove -999"}}`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(response)), Header: make(http.Header)}, nil
	})}
	if err := registry.InitChatAccess(db, bot, 7); err != nil {
		t.Fatal(err)
	}
	plugin := &AdminPlugin{}
	send := func(text string, who int, chat int64, kind telebot.ChatType) {
		plugin.Process(&telebot.Message{Text: text, Sender: &telebot.User{ID: who, Username: registry.Config.OwnerUsername}, Chat: &telebot.Chat{ID: chat, Type: kind}})
	}
	for _, text := range []string{"!whitelist", "!whitelist add -100", "!whitelist remove -100", "!whitelist check -100", "!whitelist nonsense"} {
		send(text, 8, 8, telebot.ChatPrivate)
		send(text, 7, -100, telebot.ChatSuperGroup)
		send(text, 7, 8, telebot.ChatPrivate)
	}
	if len(sent) != 0 || apiCalls != 0 {
		t.Fatal("unauthorized message caused outbound activity")
	}
	for _, id := range []string{"+1", "-0100", "0", "1e3", "9223372036854775808"} {
		send("!whitelist add "+id, 7, 7, telebot.ChatPrivate)
	}
	if apiCalls != 0 {
		t.Fatal("malformed ID caused API call")
	}
	send("!whitelist add -100", 7, 7, telebot.ChatPrivate)
	if !strings.Contains(sent[len(sent)-1], "added") {
		t.Fatal(sent)
	}
	send("!whitelist list", 7, 7, telebot.ChatPrivate)
	listing := sent[len(sent)-1]
	if !strings.Contains(listing, "-100") || strings.Contains(listing, "</b>\n!whitelist") {
		t.Fatalf("unsafe/missing title: %s", listing)
	}
	send("!whitelist check -100", 7, 7, telebot.ChatPrivate)
	if !strings.Contains(sent[len(sent)-1], "allowed=true") {
		t.Fatal(sent)
	}
	send("!whitelist remove -100", 7, 7, telebot.ChatPrivate)
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM chat_allowlist`).Scan(&n); err != nil || n != 0 {
		t.Fatal("remove did not persist")
	}
	baseline := apiCalls
	send("!whitelist check -100", 7, 7, telebot.ChatPrivate)
	if apiCalls != baseline || !strings.Contains(sent[len(sent)-1], "allowed=false") {
		t.Fatal("unlisted check queried membership or allowed")
	}
	send("!whitelist nonsense", 7, 7, telebot.ChatPrivate)
	if sent[len(sent)-1] != whitelistUsage {
		t.Fatal("unknown command missing usage")
	}
	plugin.Process(nil)
	plugin.Process(&telebot.Message{})
}
