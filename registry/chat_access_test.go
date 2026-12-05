package registry

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"github.com/tucnak/telebot"
)

type accessTransport func(*http.Request) (*http.Response, error)

func (f accessTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func accessFixture(t *testing.T) (*sql.DB, *BotWrapper, *telebot.Message, *string, *int) {
	t.Helper()
	old := chatAccess.Load()
	t.Cleanup(func() { chatAccess.Store(old) })
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "access.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	bot := &BotWrapper{Bot: &telebot.Bot{Me: &telebot.User{ID: 42}, Token: "fake"}}
	status := `"status":"member"`
	calls := 0
	client := http.DefaultClient
	http.DefaultClient = &http.Client{Transport: accessTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		var response string
		switch {
		case strings.HasSuffix(r.URL.Path, "getChatMember"):
			response = `{"ok":true,"result":{` + status + `}}`
		case strings.HasSuffix(r.URL.Path, "getChat"):
			response = `{"ok":true,"result":{"id":-100,"type":"supergroup","title":"<unsafe>\n!whitelist remove -200"}}`
		default:
			t.Fatalf("unexpected outbound endpoint %s", r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(response)), Header: make(http.Header)}, nil
	})}
	t.Cleanup(func() { http.DefaultClient = client })
	if err := InitChatAccess(db, bot, 7); err != nil {
		t.Fatal(err)
	}
	owner := &telebot.Message{Sender: &telebot.User{ID: 7}, Chat: &telebot.Chat{ID: 7, Type: telebot.ChatPrivate}}
	return db, bot, owner, &status, &calls
}

func TestChatAccessPolicy(t *testing.T) {
	db, bot, owner, status, calls := accessFixture(t)
	ctx := context.Background()
	if ChatAllowed(ctx, -100) || *calls != 0 {
		t.Fatal("unlisted chat triggered API or allowed")
	}
	if !ChatAllowed(ctx, 7) || *calls != 0 {
		t.Fatal("owner DM requires no membership call")
	}
	if err := AddWhitelistedChat(ctx, owner, -100); err != nil {
		t.Fatal(err)
	}
	if !ChatAllowed(ctx, -100) {
		t.Fatal("listed member denied")
	}
	baseline := *calls
	*status = `"status":"left"`
	if ChatAllowed(ctx, -100) || *calls <= baseline {
		t.Fatal("positive membership cache authorized a removed bot")
	}
	p := chatAccess.Load()
	p.mu.Lock()
	p.members[-100] = membershipEntry{allowed: true, expires: time.Now().Add(-time.Second)}
	p.mu.Unlock()
	if ChatAllowed(ctx, -100) {
		t.Fatal("left member allowed after expiry")
	}
	for _, test := range []struct {
		status  string
		allowed bool
	}{
		{`"status":"member"`, true}, {`"status":"administrator"`, true}, {`"status":"creator"`, true},
		{`"status":"restricted","is_member":true`, true}, {`"status":"restricted","is_member":false`, false},
		{`"status":"left"`, false}, {`"status":"kicked"`, false}, {`"status":"unknown"`, false},
	} {
		*status = test.status
		got, err := CheckWhitelistedChat(ctx, owner, -100)
		if err != nil || got.Member != test.allowed {
			t.Fatalf("%s: %+v %v", test.status, got, err)
		}
	}
	*status = `"status":"member"`
	if err := AddWhitelistedChat(ctx, owner, -100); err != nil {
		t.Fatal(err)
	}
	if err := InitChatAccess(db, bot, 7); err != nil {
		t.Fatal(err)
	}
	if !ChatAllowed(ctx, -100) {
		t.Fatal("allowlist did not survive policy restart")
	}
	if _, err := db.Exec(`DELETE FROM chat_allowlist WHERE chat_id=-100`); err != nil {
		t.Fatal(err)
	}
	baseline = *calls
	if ChatAllowed(ctx, -100) || *calls != baseline {
		t.Fatal("fresh DB read did not honor revocation")
	}
	if err := AddWhitelistedChat(ctx, owner, -100); err != nil {
		t.Fatal(err)
	}
	if err := RemoveWhitelistedChat(ctx, owner, -100); err != nil {
		t.Fatal(err)
	}
	p = chatAccess.Load()
	p.mu.Lock()
	_, cached := p.members[-100]
	p.mu.Unlock()
	if cached {
		t.Fatal("remove retained cache")
	}
	if _, err := db.Exec(`DROP TABLE chat_allowlist`); err != nil {
		t.Fatal(err)
	}
	baseline = *calls
	if ChatAllowed(ctx, -100) || *calls != baseline {
		t.Fatal("schema error must deny without API")
	}
	if !ChatAllowed(ctx, 7) {
		t.Fatal("owner exemption depends on table")
	}
}

func TestChatAccessFailureAndIdentity(t *testing.T) {
	db, bot, owner, status, _ := accessFixture(t)
	ctx := context.Background()
	for _, m := range []*telebot.Message{nil, {}, {Sender: &telebot.User{ID: 7}},
		{Sender: &telebot.User{ID: 8, Username: "owner"}, Chat: &telebot.Chat{ID: 8, Type: telebot.ChatPrivate}},
		{Sender: &telebot.User{ID: 7}, Chat: &telebot.Chat{ID: -100, Type: telebot.ChatGroup}},
		{Sender: &telebot.User{ID: 7}, Chat: &telebot.Chat{ID: 8, Type: telebot.ChatPrivate}},
	} {
		if IsWhitelistAdmin(m) {
			t.Fatalf("accepted impostor %+v", m)
		}
	}
	if !IsWhitelistAdmin(owner) {
		t.Fatal("owner denied")
	}
	*status = `"status":"left"`
	if AddWhitelistedChat(ctx, owner, -100) == nil {
		t.Fatal("added left chat")
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM chat_allowlist`).Scan(&n); err != nil || n != 0 {
		t.Fatal("failed add wrote a row")
	}
	if err := InitChatAccess(db, bot, 0); err == nil {
		t.Fatal("zero owner initialized")
	}
	if ChatAllowed(ctx, 7) {
		t.Fatal("failed startup fell open")
	}
	if err := InitChatAccess(db, nil, 7); err == nil {
		t.Fatal("nil bot initialized")
	}
	if err := InitChatAccess(nil, bot, 7); err == nil {
		t.Fatal("nil db initialized")
	}
	if err := InitChatAccess(db, bot, 7); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if ChatAllowed(ctx, -100) {
		t.Fatal("closed DB allowed")
	}
}

func TestChatAccessAPIErrorsDeny(t *testing.T) {
	db, bot, owner, _, _ := accessFixture(t)
	ctx := context.Background()
	if err := AddWhitelistedChat(ctx, owner, -100); err != nil {
		t.Fatal(err)
	}
	for _, response := range []string{`{"ok":false,"description":"forbidden"}`, `{bad json`, `{"ok":true,"result":{}}`} {
		http.DefaultClient = &http.Client{Transport: accessTransport(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(response)), Header: make(http.Header)}, nil
		})}
		if err := InitChatAccess(db, bot, 7); err != nil {
			t.Fatal(err)
		}
		if ChatAllowed(ctx, -100) {
			t.Fatalf("allowed failed response: %s", response)
		}
	}
	http.DefaultClient = &http.Client{Transport: accessTransport(func(*http.Request) (*http.Response, error) { return nil, fmt.Errorf("transport unavailable") })}
	if err := InitChatAccess(db, bot, 7); err != nil {
		t.Fatal(err)
	}
	if ChatAllowed(ctx, -100) {
		t.Fatal("allowed failed API transport")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if ChatAllowed(cancelled, -100) {
		t.Fatal("cancelled request allowed")
	}
	bot.Bot = nil
	if ChatAllowed(ctx, 7) {
		t.Fatal("missing bot allowed owner")
	}
}

func TestWhitelistDatabaseWriteFailures(t *testing.T) {
	db, _, owner, _, _ := accessFixture(t)
	if _, err := db.Exec(`CREATE TRIGGER fail_allowlist_insert BEFORE INSERT ON chat_allowlist BEGIN SELECT RAISE(FAIL, 'denied'); END`); err != nil {
		t.Fatal(err)
	}
	if AddWhitelistedChat(context.Background(), owner, -100) == nil {
		t.Fatal("insert error ignored")
	}
	if ChatAllowed(context.Background(), -100) {
		t.Fatal("failed insert enabled chat")
	}
}

func TestParseWhitelistChatID(t *testing.T) {
	for _, s := range []string{"0", "-0", "+1", "01", "-01", " 7", "7 ", "1e3", "0x10", "@chat", "9223372036854775808", "−100"} {
		if _, err := ParseWhitelistChatID(s); err == nil {
			t.Fatalf("accepted %q", s)
		}
	}
	for _, id := range []int64{7, -100, -9223372036854775808} {
		if got, err := ParseWhitelistChatID(fmt.Sprint(id)); err != nil || got != id {
			t.Fatalf("rejected %d", id)
		}
	}
}
