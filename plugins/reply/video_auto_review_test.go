package reply

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/focusshifter/muxgoob/database"
	"github.com/focusshifter/muxgoob/registry"
	"github.com/tucnak/telebot"
)

func TestAutomaticVideoFailureCannotBeRerolledByDetails(t *testing.T) {
	db := automaticVideoTestDB(t)
	defer db.Close()
	oldDB, oldSQL, oldCfg := database.DB, sqliteDb, registry.Config
	database.DB = db
	sqliteDb = db
	registry.Config.VideoAnalysisEnabled = true
	registry.Config.VideoAnalysisModel = defaultVideoModel
	defer func() { database.DB = oldDB; sqliteDb = oldSQL; registry.Config = oldCfg }()
	oldD := downloadVideoFile
	defer func() { downloadVideoFile = oldD }()
	calls := 0
	downloadVideoFile = func(context.Context, videoSource, string) (string, string, error) {
		calls++
		return "", "", errors.New("ordinary download failure")
	}
	p := &ReplyPlugin{}
	p.Start(nil)
	defer p.Shutdown(context.Background())
	m := &telebot.Message{ID: 1, Chat: &telebot.Chat{ID: 42}, Video: &telebot.Video{File: telebot.File{FileID: "failed", FileUniqueID: "failed-u"}}}
	if _, e := database.SaveIncomingMessage(context.Background(), db, m); e != nil {
		t.Fatal(e)
	}
	deadline := time.Now().Add(5 * time.Second)
	state := ""
	for time.Now().Before(deadline) {
		if e := db.QueryRow(`SELECT status FROM video_analysis_jobs WHERE chat_id=42 AND message_id=1`).Scan(&state); e != nil {
			t.Fatal(e)
		}
		if state == "failed" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	p.Shutdown(context.Background())
	if state != "failed" || calls != 1 {
		t.Fatal("automatic failure not recorded", state, calls)
	}
	for i := 0; i < 2; i++ {
		if _, e := ensureVideoAnalysis(context.Background(), 42, 1, nil, true); e == nil {
			t.Fatal("failed job was retried")
		}
	}
	if calls != 1 {
		t.Fatalf("details rerolled terminal job: downloads=%d", calls)
	}
}

func TestAutomaticVideoPendingDetailsDoesNotStealAttempt(t *testing.T) {
	db := automaticVideoTestDB(t)
	defer db.Close()
	oldCfg := registry.Config
	registry.Config.VideoAnalysisEnabled = true
	registry.Config.VideoAnalysisModel = defaultVideoModel
	defer func() { registry.Config = oldCfg }()
	oldD := downloadVideoFile
	defer func() { downloadVideoFile = oldD }()
	downloads := 0
	downloadVideoFile = func(context.Context, videoSource, string) (string, string, error) {
		downloads++
		return "", "", errors.New("must not run")
	}
	m := &telebot.Message{ID: 1, Chat: &telebot.Chat{ID: 42}, Video: &telebot.Video{File: telebot.File{FileID: "queued", FileUniqueID: "queued-u"}}}
	if _, e := database.SaveIncomingMessage(context.Background(), db, m); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if _, e := ensureVideoAnalysisInDB(ctx, db, 42, 1, nil, true); !errors.Is(e, context.DeadlineExceeded) {
		t.Fatal("details did not wait for queued job", e)
	}
	if downloads != 0 {
		t.Fatal("detail request stole background attempt", downloads)
	}
}

func TestAutomaticVideoShutdownCannotBeOvertakenByDelayedStart(t *testing.T) {
	db := automaticVideoTestDB(t)
	defer db.Close()
	oldDB, oldSQL := database.DB, sqliteDb
	database.DB = db
	defer func() { database.DB = oldDB; sqliteDb = oldSQL }()
	conn, e := db.Conn(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	defer conn.Close()
	p := &ReplyPlugin{}
	defer p.Shutdown(context.Background())
	started := make(chan struct{})
	stopped := make(chan struct{})
	go func() { p.Start(nil); close(started) }()
	time.Sleep(25 * time.Millisecond)
	go func() { p.Shutdown(context.Background()); close(stopped) }()
	early := false
	select {
	case <-stopped:
		early = true
	case <-time.After(25 * time.Millisecond):
	}
	conn.Close()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("startup blocked")
	}
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown blocked")
	}
	if early && p.videoBackground != nil {
		t.Fatal("worker started after shutdown hook returned")
	}
	if p.videoBackground != nil {
		if e := p.videoBackground.runner.Start(); e == nil {
			t.Fatal("worker remained live after shutdown")
		}
	}
}
