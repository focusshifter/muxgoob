package reply

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"log"

	"github.com/focusshifter/muxgoob/internal/videomedia"
	"github.com/focusshifter/muxgoob/registry"
)

type automaticVideoWorker struct{ runner *videomedia.AnalysisJobRunner }

func (p *ReplyPlugin) startAutomaticVideoAnalysis(db *sql.DB) {
	p.videoMu.Lock()
	defer p.videoMu.Unlock()
	p.startAutomaticVideoAnalysisLocked(db)
}

func (p *ReplyPlugin) startAutomaticVideoAnalysisLocked(db *sql.DB) {
	if db == nil || p.videoBackground != nil || p.videoClosed {
		return
	}
	runner := videomedia.NewAnalysisJobRunner(db, func(ctx context.Context, j videomedia.AnalysisJob) error {
		return processAutomaticVideoAnalysis(ctx, db, j)
	})
	if e := runner.Start(); e != nil {
		log.Printf("[reply/video] automatic worker could not start")
		return
	}
	p.videoBackground = &automaticVideoWorker{runner: runner}
	log.Printf("[reply/video] automatic worker started; durable queue, one active analysis")
}

// Graceful bot shutdown stops admission, drains the current analysis and only
// cancels it when the application's drain deadline expires. The app owns the DB.
func (p *ReplyPlugin) Shutdown(ctx context.Context) {
	p.videoMu.Lock()
	p.videoClosed = true
	worker := p.videoBackground
	p.videoMu.Unlock()
	if worker != nil {
		if e := worker.runner.Shutdown(ctx); e != nil {
			log.Printf("[reply/video] automatic worker drain interrupted")
		}
	}
}

func processAutomaticVideoAnalysis(ctx context.Context, db *sql.DB, j videomedia.AnalysisJob) error {
	if !registry.ChatAllowed(ctx, j.ChatID) {
		return videomedia.ErrAnalysisJobDisabled
	}
	src, e := readVideoSource(ctx, db, j.ChatID, j.MessageID)
	if e != nil {
		return videomedia.ErrAnalysisJobStale
	}
	unique := j.FileUniqueID
	if unique == "" {
		h := sha256.Sum256([]byte(j.FileID))
		unique = "file-id:" + hex.EncodeToString(h[:])
	}
	if src.FileID != j.FileID || src.UniqueID != unique {
		return videomedia.ErrAnalysisJobStale
	}
	if !getVideoSettingsInDB(db, j.ChatID).Enabled {
		return videomedia.ErrAnalysisJobDisabled
	}
	if src.Size > maxVideoBytes || src.Duration > 120 {
		return videomedia.ErrAnalysisJobUnsupported
	}
	_, e = ensureVideoAnalysisWithPolicy(ctx, db, j.ChatID, j.MessageID, nil, true, true)
	if e != nil {
		return e
	}
	log.Printf("[reply/video] automatic completed chat=%d msg=%d", j.ChatID, j.MessageID)
	return nil
}
