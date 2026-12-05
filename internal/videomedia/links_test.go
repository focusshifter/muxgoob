package videomedia

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
)

func pendingLink(t *testing.T, db *sql.DB, post string) {
	t.Helper()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := UpsertPendingLinkTx(context.Background(), tx, -1, 7, post); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestLinkPreviewPreservationAndCAS(t *testing.T) {
	db := testStore(t).db
	ctx := context.Background()
	a, b := "https://fixupx.com/user/status/123", "https://fixupx.com/user/status/456"
	pendingLink(t, db, a)
	full := LinkPreview{PostURL: a, Title: strings.Repeat("界", 2000), Description: strings.Repeat("語", 10000), VideoURL: "https://video.twimg.com/private.mp4?token=secret", State: "ready"}
	if err := SaveLinkPreview(ctx, db, -1, 7, full); err != nil {
		t.Fatal(err)
	}
	pendingLink(t, db, a)
	got, err := GetLinkPreview(ctx, db, -1, 7)
	if err != nil || got != full {
		t.Fatalf("metadata lost: %v", err)
	}
	if _, err := GetLinkPreview(ctx, db, -2, 7); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("scope: %v", err)
	}
	pendingLink(t, db, b)
	if err := SaveLinkPreview(ctx, db, -1, 7, full); err == nil {
		t.Fatal("stale resolver overwrote replacement")
	}
	got, err = GetLinkPreview(ctx, db, -1, 7)
	if err != nil || got != (LinkPreview{PostURL: b, State: "pending"}) {
		t.Fatalf("replacement: %+v %v", got, err)
	}
}

func TestLinkPreviewValidationAndIdentity(t *testing.T) {
	db := testStore(t).db
	ctx := context.Background()
	post := "https://fixupx.com/user/status/123"
	pendingLink(t, db, post)
	for _, p := range []LinkPreview{
		{PostURL: post, State: "invented"},
		{PostURL: post, State: "ready", Title: strings.Repeat("a", 8193)},
		{PostURL: post, State: "ready", Description: strings.Repeat("a", 32769)},
		{PostURL: post, State: "ready", Description: string([]byte{255})},
		{PostURL: "https://evil.example/user/status/123", State: "ready"},
	} {
		if err := SaveLinkPreview(ctx, db, -1, 7, p); err == nil {
			t.Fatal("accepted invalid preview")
		}
	}
	alias := "https://www.fixupx.com/user/status/123/video/1?foo=bar"
	if LinkFileID(alias) != "fixupx:"+post || LinkUniqueID(alias) != LinkUniqueID(post) || len(LinkUniqueID(post)) != 71 {
		t.Fatal("noncanonical identities")
	}
	if LinkFileID("https://evil.example/user/status/123") != "" || LinkUniqueID("garbage") != "" {
		t.Fatal("invalid URL identity accepted")
	}
}
