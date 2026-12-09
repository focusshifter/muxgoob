package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/focusshifter/muxgoob/database"
	"github.com/focusshifter/muxgoob/internal/aiprovider"
	"github.com/focusshifter/muxgoob/internal/imagegeneration"
	"github.com/focusshifter/muxgoob/internal/openaicodex"
	"github.com/focusshifter/muxgoob/registry"
	"github.com/tucnak/telebot"
)

func provenanceDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	if err := imagegeneration.EnsureSchema(db); err != nil {
		t.Fatal(err)
	}
	oldDB, oldBot := database.DB, registry.Bot
	database.DB = db
	t.Cleanup(func() { database.DB, registry.Bot = oldDB, oldBot; db.Close() })
	return db
}

func TestGeneratedImageProvenanceDelivery(t *testing.T) {
	rejection := errors.New("api error: Bad Request: IMAGE_PROCESS_FAILED")
	for _, tc := range []struct {
		name      string
		rejected  int
		invalid   bool
		linkFail  bool
		saveFail  bool
		cancelled bool
		missingID bool
	}{
		{name: "original"}, {name: "clean JPEG", rejected: 1}, {name: "document", rejected: 2},
		{name: "decode failure document", rejected: 1, invalid: true}, {name: "link fails", linkFail: true},
		{name: "save fails", saveFail: true}, {name: "deadline after send", cancelled: true}, {name: "missing message ID", missingID: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := provenanceDB(t)
			if tc.linkFail {
				if _, err := db.Exec(`CREATE TRIGGER reject_link BEFORE INSERT ON image_generation_messages BEGIN SELECT RAISE(FAIL, 'link unavailable'); END`); err != nil {
					t.Fatal(err)
				}
			}
			if tc.saveFail {
				if _, err := db.Exec(`CREATE TRIGGER reject_save BEFORE INSERT ON image_generations BEGIN SELECT RAISE(FAIL, 'save unavailable'); END`); err != nil {
					t.Fatal(err)
				}
			}
			image := recoveryPNG(t)
			if tc.invalid {
				image = []byte("unsupported encoded image")
			}
			prompt := " \n89 400 🌷 розовая закрытая коробка\t\n "
			revised := " \nrevised 精确 🐈 e\u0301\t "
			gen := &imageGeneratorStub{resp: openaicodex.ImageGenerationResponse{Image: image, Extension: "png", Model: "response-model", RevisedPrompt: revised}}
			tool := &GenerateImageTool{chatID: -123, generator: gen, outputDir: t.TempDir(), notify: func(int64, telebot.ChatAction) error { return nil }}
			tool.SetSourceMessageID(87)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			sends := 0
			registry.Bot = &registry.BotWrapper{SendFunc: func(to telebot.Recipient, what interface{}, opts ...interface{}) (*telebot.Message, error) {
				sends++
				if to.Recipient() != "-123" {
					t.Fatal("wrong chat")
				}
				if sends <= tc.rejected {
					return nil, rejection
				}
				if tc.rejected == 2 || tc.invalid {
					if _, ok := what.(*telebot.Document); !ok {
						t.Fatalf("not document: %T", what)
					}
				}
				if tc.cancelled {
					cancel()
				}
				if tc.missingID {
					return nil, nil
				}
				message := &telebot.Message{ID: 456}
				if _, ok := what.(*telebot.Document); ok {
					message.Document = &telebot.Document{File: telebot.File{FileID: "doc-file", FileUniqueID: "doc-unique"}}
				} else {
					message.Photo = &telebot.Photo{File: telebot.File{FileID: "photo-file", FileUniqueID: "photo-unique"}}
				}
				return message, nil
			}}
			args, err := json.Marshal(map[string]string{"prompt": prompt, "quality": "high", "output_format": "webp"})
			if err != nil {
				t.Fatal(err)
			}
			result, err := tool.Execute(ctx, string(args))
			if err != nil || !tool.WasSent() || !strings.Contains(result, `"sent":true`) {
				t.Fatalf("result=%s err=%v sent=%v", result, err, tool.WasSent())
			}
			if strings.Contains(result, "revised") || strings.Contains(result, "89 400") {
				t.Fatal("prompt exposed in ordinary tool result")
			}
			if _, err := tool.Execute(context.Background(), string(args)); err == nil {
				t.Fatal("allowed regeneration")
			}
			if sends != tc.rejected+1 || len(gen.requests) != 1 {
				t.Fatalf("sends=%d generations=%d", sends, len(gen.requests))
			}
			got, err := imagegeneration.GetForMessage(context.Background(), db, -123, 456)
			if err != nil {
				t.Fatal(err)
			}
			if tc.linkFail || tc.saveFail || tc.missingID {
				if got != nil {
					t.Fatalf("unexpected delivery mapping: %#v", got)
				}
				return
			}
			var method, fileID, uniqueID string
			if err := db.QueryRow(`SELECT method, file_id, file_unique_id FROM image_generation_messages WHERE chat_id = ? AND message_id = ?`, -123, 456).Scan(&method, &fileID, &uniqueID); err != nil {
				t.Fatal(err)
			}
			wantMethod, prefix := "photo", "photo"
			if tc.rejected == 2 || tc.invalid {
				wantMethod, prefix = "document", "doc"
			}
			if method != wantMethod || fileID != prefix+"-file" || uniqueID != prefix+"-unique" {
				t.Fatalf("delivery metadata: %q %q %q", method, fileID, uniqueID)
			}
			provider, _, err := aiprovider.Resolve(registry.GetImageAiProvider(&tool.chatID), imageModelForChat(tool.chatID))
			if err != nil {
				t.Fatal(err)
			}
			request := gen.requests[0]
			if got == nil || got.Prompt != prompt || request.Prompt != prompt || got.RevisedPrompt != revised || got.SourceMessageID != 87 || got.ChatID != -123 || got.Provider != string(provider) || got.Model != request.Model || got.Size != request.Size || got.Quality != request.Quality || got.OutputFormat != request.OutputFormat || got.CreatedAt <= 0 {
				t.Fatalf("wrong saved request: %#v request=%#v", got, request)
			}
			if other, err := imagegeneration.GetForMessage(context.Background(), db, 123, 456); other != nil || err != nil {
				t.Fatalf("scope leak: %#v %v", other, err)
			}
		})
	}
}

func TestGeneratedImageFailureDoesNotAdvertiseDelivery(t *testing.T) {
	for _, stage := range []string{"generation", "delivery"} {
		t.Run(stage, func(t *testing.T) {
			db := provenanceDB(t)
			gen := &imageGeneratorStub{resp: openaicodex.ImageGenerationResponse{Image: recoveryPNG(t), Extension: "png"}}
			if stage == "generation" {
				gen.err = errors.New("rejected prompt")
			}
			registry.Bot = &registry.BotWrapper{SendFunc: func(telebot.Recipient, interface{}, ...interface{}) (*telebot.Message, error) {
				return nil, context.DeadlineExceeded
			}}
			tool := &GenerateImageTool{chatID: -123, generator: gen, outputDir: t.TempDir(), notify: func(int64, telebot.ChatAction) error { return nil }}
			result, err := tool.Execute(context.Background(), `{"prompt":"test"}`)
			if err == nil || tool.WasSent() || result != "" {
				t.Fatalf("result=%s err=%v sent=%v", result, err, tool.WasSent())
			}
			var count int
			if err := db.QueryRow(`SELECT count(*) FROM image_generation_messages`).Scan(&count); err != nil || count != 0 {
				t.Fatalf("delivered=%d %v", count, err)
			}
			if stage == "generation" {
				if err := db.QueryRow(`SELECT count(*) FROM image_generations`).Scan(&count); err != nil || count != 0 {
					t.Fatalf("generated=%d %v", count, err)
				}
			}
		})
	}
}
