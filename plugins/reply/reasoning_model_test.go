package reply

import (
	"encoding/json"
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

func TestReplyBuilderPreservesInlineReasoningAndSearch(t *testing.T) {
	id := setupAllModels(t)
	old := sqliteDb
	sqliteDb = database.DB
	t.Cleanup(func() { sqliteDb = old })
	promptmgr.EnsureTables()
	if _, e := database.DB.Exec(`CREATE TABLE IF NOT EXISTS messages(id INTEGER,chat_id INTEGER,unixtime INTEGER)`); e != nil {
		t.Fatal(e)
	}
	if e := registry.SetAiProvider(id, "openai-codex"); e != nil {
		t.Fatal(e)
	}
	token := "openai/gpt-6.3-astra:medium:online"
	if e := registry.SetAiModel(id, token); e != nil {
		t.Fatal(e)
	}
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	if e := os.WriteFile(filepath.Join(home, "auth.json"), []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"fixture"}}`), 0600); e != nil {
		t.Fatal(e)
	}
	calls := 0
	http.DefaultTransport = allmodelsTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Host != "chatgpt.com" {
			t.Fatal("unexpected provider", r.URL.Host)
		}
		var body struct {
			Model     string `json:"model"`
			Reasoning struct {
				Effort string `json:"effort"`
			} `json:"reasoning"`
			Tools []struct {
				Type string `json:"type"`
			} `json:"tools"`
		}
		if e := json.NewDecoder(r.Body).Decode(&body); e != nil {
			t.Fatal(e)
		}
		if body.Model != "gpt-6.3-astra" || body.Reasoning.Effort != "medium" {
			t.Fatalf("options lost: %+v", body)
		}
		web := false
		for _, tool := range body.Tools {
			if strings.HasPrefix(tool.Type, "web_search") {
				web = true
			}
		}
		if !web {
			t.Fatal("online option lost")
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("event: error\ndata: {\"type\":\"error\",\"error\":{\"message\":\"intentional fixture stop before execution\"}}\n\n"))}, nil
	})
	askChatGptWithMode(&telebot.Message{ID: 20, Text: "Губи, привет", Chat: &telebot.Chat{ID: *id}, Sender: &telebot.User{ID: 42}}, false, nil, false)
	if calls != 1 {
		t.Fatal("unexpected calls", calls)
	}
	if registry.GetAiModel(id) != token {
		t.Fatal("configured token mutated")
	}
}
