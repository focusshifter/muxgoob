package imagegeneration

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

func TestStoreExactDurableScopedRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "images.sqlite")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for i := 0; i < 2; i++ {
		if err := EnsureSchema(db); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	want := Record{ChatID: -123, SourceMessageID: 42, Prompt: " \tРозовая коробка 🌷\n89 400\x00\n" + strings.Repeat("图像✨", 10000) + "  ", RevisedPrompt: " \r\nточно e\u0301 / é 🐈\t", Provider: "openrouter", Model: "vendor/exact-model", Size: "2048x1152", Quality: "high", OutputFormat: "webp", CreatedAt: 1234567890}
	id, err := Save(ctx, db, want)
	if err != nil {
		t.Fatal(err)
	}
	want.ID = id
	if got, err := GetForMessage(ctx, db, want.ChatID, 99); err != nil || got != nil {
		t.Fatalf("unlinked=%v err=%v", got, err)
	}
	if err := Link(ctx, db, id, 999, 99, "photo", "file", "unique"); err == nil {
		t.Fatal("cross-chat link accepted")
	}
	for i := 0; i < 2; i++ {
		if err := Link(ctx, db, id, want.ChatID, 99, "photo", "file", "unique"); err != nil {
			t.Fatal(err)
		}
	}
	other := Record{ChatID: 456, Prompt: "other", CreatedAt: 9}
	otherID, err := Save(ctx, db, other)
	if err != nil {
		t.Fatal(err)
	}
	if err := Link(ctx, db, otherID, other.ChatID, 99, "document", "doc", "unique-doc"); err != nil {
		t.Fatal(err)
	}
	conflict, err := Save(ctx, db, Record{ChatID: want.ChatID, Prompt: "cannot overwrite"})
	if err != nil {
		t.Fatal(err)
	}
	if err := Link(ctx, db, conflict, want.ChatID, 99, "photo", "file", "unique"); err == nil {
		t.Fatal("replaced existing provenance")
	}
	if err := Link(ctx, db, id, want.ChatID, 0, "photo", "file", "unique"); err == nil {
		t.Fatal("zero message accepted")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	got, err := GetForMessage(ctx, db, want.ChatID, 99)
	if err != nil || got == nil || *got != want {
		t.Fatalf("exact roundtrip mismatch: got=%#v err=%v", got, err)
	}
	got, err = GetForMessage(ctx, db, other.ChatID, 99)
	if err != nil || got == nil || got.ID != otherID || got.Prompt != "other" || got.SourceMessageID != 0 {
		t.Fatalf("colliding message: %#v %v", got, err)
	}
	if got, err := GetForMessage(ctx, db, 777, 99); err != nil || got != nil {
		t.Fatalf("scope leak: %#v %v", got, err)
	}
}

func TestGetForMessageDefensiveJoinWithoutForeignKeys(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := EnsureSchema(db); err != nil {
		t.Fatal(err)
	}
	id, err := Save(context.Background(), db, Record{ChatID: 1, Prompt: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO image_generation_messages(chat_id, message_id, generation_id, method, file_id, file_unique_id) VALUES(2, 10, ?, 'photo', 'file', 'unique')`, id); err != nil {
		t.Fatal(err)
	}
	if r, err := GetForMessage(context.Background(), db, 2, 10); r != nil || err != nil {
		t.Fatalf("cross-chat row leak: %v %v", r, err)
	}
}
