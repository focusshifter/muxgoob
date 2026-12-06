package reply

import (
	"github.com/focusshifter/muxgoob/database"
	"github.com/focusshifter/muxgoob/plugins/promptmgr"
	"github.com/focusshifter/muxgoob/registry"
	"github.com/tucnak/telebot"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCodexBackendErrorProducesVisibleFailureNotYesNo(t *testing.T) {
	id := setupAllModels(t)
	oldSQLite := sqliteDb
	sqliteDb = database.DB
	t.Cleanup(func() { sqliteDb = oldSQLite })
	promptmgr.EnsureTables()
	if _, err := database.DB.Exec(`CREATE TABLE IF NOT EXISTS messages(id INTEGER,chat_id INTEGER,unixtime INTEGER)`); err != nil {
		t.Fatal(err)
	}
	registry.SetAiProvider(id, "openai-codex")
	registry.SetAiModel(id, "openai/gpt-6.2-sol")
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"diagnostic-fixture"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	http.DefaultTransport = allmodelsTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Host != "chatgpt.com" {
			t.Fatal("unexpected fallback", r.URL.Host)
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("event: error\ndata: {\"type\":\"error\",\"error\":{\"message\":\"Invalid schema for function 'searchMessages'\"}}\n\n"))}, nil
	})
	m := &telebot.Message{ID: 20, Text: "Губи, жив?", Chat: &telebot.Chat{ID: *id}, Sender: &telebot.User{ID: 42, FirstName: "Fixture"}}
	got := askChatGptWithMode(m, false, nil, false)
	if got != "Не удалось получить ответ от модели. Запрос завершён с ошибкой." {
		t.Fatalf("provider failure became empty/random success: %q", got)
	}
	if calls != 1 {
		t.Fatal("unexpected retry or fallback", calls)
	}
}
