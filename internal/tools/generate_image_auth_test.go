package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/focusshifter/muxgoob/database"
	"github.com/focusshifter/muxgoob/internal/openaicodex"
	"github.com/focusshifter/muxgoob/registry"
	"github.com/tucnak/telebot"
)

func TestImageToolSharedAuthRecovers401WithoutOuterRegeneration(t *testing.T) {
	oldDB, oldConfig := database.DB, registry.Config
	database.DB = nil
	registry.Config.ImageAiModel = "openai/gpt-image-2"
	registry.Config.ImageAiProvider = "openai-codex"
	defer func() { database.DB = oldDB; registry.Config = oldConfig }()
	var posts, refreshes, accepted atomic.Int32
	var mu sync.Mutex
	var bodies [][]byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/token":
			refreshes.Add(1)
			if e := r.ParseForm(); e != nil {
				t.Error(e)
			}
			if r.Form.Get("refresh_token") != "refresh-fixture" {
				t.Error("wrong refresh credential")
			}
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"access_token":"new-fixture","refresh_token":"rotated-fixture"}`)
		case "/responses":
			posts.Add(1)
			body, _ := io.ReadAll(r.Body)
			r.Body.Close()
			mu.Lock()
			bodies = append(bodies, body)
			mu.Unlock()
			if r.Header.Get("Authorization") == "Bearer old-fixture" {
				w.WriteHeader(http.StatusUnauthorized)
				io.WriteString(w, `{"error":{"code":"token_expired"}}`)
				return
			}
			if r.Header.Get("Authorization") != "Bearer new-fixture" {
				t.Error("unexpected access credential")
				w.WriteHeader(403)
				return
			}
			accepted.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"image_generation_call\",\"status\":\"completed\",\"result\":\""+base64.StdEncoding.EncodeToString([]byte("explicit image fixture"))+"\"}}\n\n")
		default:
			t.Error("unexpected endpoint", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	home := t.TempDir()
	if e := os.WriteFile(filepath.Join(home, "auth.json"), []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"old-fixture","refresh_token":"refresh-fixture"}}`), 0600); e != nil {
		t.Fatal(e)
	}
	client := openaicodex.NewClient(openaicodex.WithCodexHome(home), openaicodex.WithBaseURL(server.URL), openaicodex.WithAuthBaseURL(server.URL))
	sends := 0
	tool := &GenerateImageTool{chatID: 123, generator: client, outputDir: t.TempDir(), notify: func(int64, telebot.ChatAction) error { return nil }, send: func(int64, string, string) error { sends++; return nil }}
	if _, e := tool.Execute(context.Background(), `{"prompt":"exact fixture prompt"}`); e != nil {
		t.Fatal(e)
	}
	if _, e := tool.Execute(context.Background(), `{"prompt":"must not regenerate"}`); e == nil {
		t.Fatal("second generation admitted")
	}
	if posts.Load() != 2 || refreshes.Load() != 1 || accepted.Load() != 1 || sends != 1 || !tool.WasSent() {
		t.Fatalf("posts=%d refresh=%d accepted=%d sends=%d", posts.Load(), refreshes.Load(), accepted.Load(), sends)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 || !bytes.Equal(bodies[0], bodies[1]) {
		t.Fatal("auth retry changed image request")
	}
}
