package registry

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"github.com/tucnak/telebot"
)

type enforcementTransport func(*http.Request) (*http.Response, error)

func (f enforcementTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func strictEnforcementFixture(t *testing.T) (*sql.DB, *BotWrapper, *atomic.Int32) {
	t.Helper()
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "access.db"))
	if err != nil {
		t.Fatal(err)
	}
	oldPolicy := chatAccess.Load()
	oldClient := http.DefaultClient
	var sends atomic.Int32
	http.DefaultClient = &http.Client{Transport: enforcementTransport(func(r *http.Request) (*http.Response, error) {
		body := `{"ok":true,"result":{"status":"member"}}`
		if !strings.HasSuffix(r.URL.Path, "getChatMember") {
			sends.Add(1)
			return nil, fmt.Errorf("unexpected outbound API: %s", r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})}
	t.Cleanup(func() { chatAccess.Store(oldPolicy); http.DefaultClient = oldClient; db.Close() })
	bot := &BotWrapper{Bot: &telebot.Bot{Me: &telebot.User{ID: 99}, Token: "fake"}}
	if err := InitChatAccess(db, bot, 7); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO chat_allowlist VALUES(-10,'allowed',7,0)`); err != nil {
		t.Fatal(err)
	}
	return db, bot, &sends
}

func TestWhitelistOutboundBlocksEverySurfaceBeforeHooksAndHTTP(t *testing.T) {
	_, bot, sends := strictEnforcementFixture(t)
	var hooks int
	bot.SendFunc = func(telebot.Recipient, interface{}, ...interface{}) (*telebot.Message, error) {
		hooks++
		return nil, nil
	}
	bot.ReplyFunc = func(*telebot.Message, interface{}, ...interface{}) (*telebot.Message, error) {
		hooks++
		return nil, nil
	}
	bot.NotifyFunc = func(telebot.Recipient, telebot.ChatAction) error { hooks++; return nil }
	bot.ReactFunc = func(*telebot.Message, string) error { hooks++; return nil }
	bot.SendPollFunc = func(telebot.Recipient, string, []string, bool, bool) (*telebot.Message, error) {
		hooks++
		return nil, nil
	}
	blocked := &telebot.Chat{ID: -20}
	m := &telebot.Message{ID: 1, Chat: blocked}
	checks := []func() error{
		func() error { _, e := bot.Send(blocked, "text"); return e },
		func() error { _, e := bot.Send(blocked, &telebot.Photo{}); return e },
		func() error { _, e := bot.Send(blocked, &telebot.Document{}); return e },
		func() error { _, e := bot.Reply(m, "reply"); return e },
		func() error { return bot.Notify(blocked, telebot.Typing) },
		func() error { return bot.React(m, "👍") },
		func() error { _, e := bot.SendPoll(blocked, "poll", []string{"a", "b"}, true, false); return e },
		func() error { _, _, e := bot.AvailableReactionEmojis(blocked.ID); return e },
	}
	for i, check := range checks {
		if e := check(); !errors.Is(e, ErrChatNotAllowed) {
			t.Fatalf("surface %d: %v", i, e)
		}
	}
	if hooks != 0 || sends.Load() != 0 {
		t.Fatalf("blocked hooks=%d sends=%d", hooks, sends.Load())
	}
	for _, id := range []int64{-10, 7} {
		if _, e := bot.Send(&telebot.Chat{ID: id}, "allowed"); e != nil {
			t.Fatal(e)
		}
	}
	if hooks != 2 {
		t.Fatalf("allowed and owner hooks=%d", hooks)
	}
}

func TestWhitelistDispatcherRejectsBeforeQueueAndRechecksRevocation(t *testing.T) {
	db, _, _ := strictEnforcementFixture(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	d := NewDispatcher(func() map[string]MuxPlugin {
		return map[string]MuxPlugin{"test": &testPlugin{process: func(m *telebot.Message) {
			calls.Add(1)
			if m.ID == 1 {
				close(started)
				<-release
			}
		}}}
	}, 1, 4)
	if e := d.Dispatch(&telebot.Message{Chat: &telebot.Chat{ID: -20}}); !errors.Is(e, ErrChatNotAllowed) {
		t.Fatalf("blocked dispatch: %v", e)
	}
	d.mu.Lock()
	pending := d.pending
	d.mu.Unlock()
	if pending != 0 {
		t.Fatalf("blocked queued %d", pending)
	}
	for _, id := range []int{1, 2} {
		if e := d.Dispatch(&telebot.Message{ID: id, Chat: &telebot.Chat{ID: -10}}); e != nil {
			t.Fatal(e)
		}
		if id == 1 {
			<-started
		}
	}
	if _, e := db.Exec(`DELETE FROM chat_allowlist WHERE chat_id=-10`); e != nil {
		t.Fatal(e)
	}
	close(release)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if e := d.Shutdown(ctx); e != nil {
		t.Fatal(e)
	}
	if calls.Load() != 1 {
		t.Fatalf("revoked queued message ran: %d", calls.Load())
	}
}
