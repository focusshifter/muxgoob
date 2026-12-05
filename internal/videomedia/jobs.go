package videomedia

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	ErrAnalysisJobDisabled    = errors.New("automatic video analysis disabled")
	ErrAnalysisJobUnsupported = errors.New("automatic video analysis unsupported")
	ErrAnalysisJobStale       = errors.New("automatic video analysis source stale")
)

// AnalysisJob identifies a source, not an authorized content-cache result.
// FileUniqueID may be absent on legacy sources; the processor resolves it.
type AnalysisJob struct {
	ChatID               int64
	MessageID            int
	FileID, FileUniqueID string
}

const analysisJobsDDL = `CREATE TABLE IF NOT EXISTS video_analysis_jobs (
 chat_id INTEGER NOT NULL, message_id INTEGER NOT NULL,
 file_id TEXT NOT NULL, file_unique_id TEXT NOT NULL,
 status TEXT NOT NULL DEFAULT 'pending' CHECK(status IN ('pending','running','done','failed','skipped')),
 created_at INTEGER NOT NULL DEFAULT (strftime('%s','now')),
 updated_at INTEGER NOT NULL DEFAULT (strftime('%s','now')),
 started_at INTEGER, finished_at INTEGER,
 attempt_count INTEGER NOT NULL DEFAULT 0,
 error_code TEXT NOT NULL DEFAULT '', revision TEXT NOT NULL DEFAULT (lower(hex(randomblob(16)))),
 PRIMARY KEY(chat_id,message_id));
 CREATE INDEX IF NOT EXISTS idx_video_analysis_jobs_pending ON video_analysis_jobs(status,updated_at);`

// EnsureAnalysisJobs creates only the queue; it never scans historical messages.
func EnsureAnalysisJobs(db *sql.DB) error {
	if db == nil {
		return errors.New("nil video database")
	}
	_, err := db.Exec(analysisJobsDDL)
	return err
}

func validJobToken(s string, max int, empty bool) bool {
	return (empty || s != "") && len(s) <= max && utf8.ValidString(s) && strings.IndexFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) < 0
}

// EnqueueAnalysisJobTx belongs in the transaction saving the source message.
// Duplicate receipts do not retry terminal jobs. An edited identity supersedes
// even an in-flight job; revision also protects an A -> B -> A replacement.
func EnqueueAnalysisJobTx(ctx context.Context, tx *sql.Tx, j AnalysisJob) error {
	if tx == nil || j.ChatID == 0 || j.MessageID <= 0 || !validJobToken(j.FileID, 4096, false) || !validJobToken(j.FileUniqueID, 512, true) {
		return errors.New("invalid video analysis job source")
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO video_analysis_jobs(chat_id,message_id,file_id,file_unique_id) VALUES(?,?,?,?)
 ON CONFLICT(chat_id,message_id) DO UPDATE SET file_id=excluded.file_id,file_unique_id=excluded.file_unique_id,
 status='pending',updated_at=strftime('%s','now'),started_at=NULL,finished_at=NULL,attempt_count=0,error_code='',revision=lower(hex(randomblob(16)))
 WHERE video_analysis_jobs.file_id<>excluded.file_id OR video_analysis_jobs.file_unique_id<>excluded.file_unique_id`, j.ChatID, j.MessageID, j.FileID, j.FileUniqueID)
	return err
}

// DeleteAnalysisJobTx removes work when an edited/deleted source has no video.
func DeleteAnalysisJobTx(ctx context.Context, tx *sql.Tx, chatID int64, messageID int) error {
	if tx == nil || chatID == 0 || messageID <= 0 {
		return errors.New("invalid video analysis job source")
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM video_analysis_jobs WHERE chat_id=? AND message_id=?`, chatID, messageID)
	return err
}

type claimedAnalysisJob struct {
	AnalysisJob
	revision string
}

// AnalysisJobRunner has one serial processor and no in-memory work queue.
// Exactly one runner per database/process is supported. Start recovers running
// jobs on the assumption that the previous process no longer owns them.
type AnalysisJobRunner struct {
	db                           *sql.DB
	process                      func(context.Context, AnalysisJob) error
	mu                           sync.Mutex // serializes lifecycle and short SQL operations, never callbacks
	started, stopping, abandoned bool
	stop, done                   chan struct{}
	ctx                          context.Context
	cancel                       context.CancelFunc
	active                       *claimedAnalysisJob
}

func NewAnalysisJobRunner(db *sql.DB, process func(context.Context, AnalysisJob) error) *AnalysisJobRunner {
	return &AnalysisJobRunner{db: db, process: process, stop: make(chan struct{}), done: make(chan struct{})}
}

func (r *AnalysisJobRunner) Start() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopping {
		return errors.New("video analysis runner already stopped")
	}
	if r.started {
		return nil
	}
	if r.db == nil || r.process == nil {
		return errors.New("video analysis runner requires database and processor")
	}
	if err := EnsureAnalysisJobs(r.db); err != nil {
		return err
	}
	if _, err := r.db.Exec(`UPDATE video_analysis_jobs SET status='pending',updated_at=strftime('%s','now'),started_at=NULL,finished_at=NULL,error_code='' WHERE status='running'`); err != nil {
		return err
	}
	r.ctx, r.cancel = context.WithCancel(context.Background())
	r.started = true
	go r.run()
	return nil
}

func (r *AnalysisJobRunner) claim() (*claimedAnalysisJob, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopping {
		return nil, nil
	}
	// Commit and release the connection before invoking any processor. Bound
	// lock/connection contention so lifecycle shutdown cannot wait indefinitely.
	ctx, cancel := context.WithTimeout(r.ctx, time.Second)
	defer cancel()
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var j claimedAnalysisJob
	err = tx.QueryRowContext(ctx, `SELECT chat_id,message_id,file_id,file_unique_id,revision FROM video_analysis_jobs WHERE status='pending' ORDER BY updated_at,chat_id,message_id LIMIT 1`).Scan(&j.ChatID, &j.MessageID, &j.FileID, &j.FileUniqueID, &j.revision)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	res, err := tx.ExecContext(ctx, `UPDATE video_analysis_jobs SET status='running',started_at=strftime('%s','now'),updated_at=strftime('%s','now'),attempt_count=attempt_count+1 WHERE chat_id=? AND message_id=? AND revision=? AND status='pending'`, j.ChatID, j.MessageID, j.revision)
	if err != nil {
		return nil, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n != 1 {
		return nil, nil
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	r.active = &j
	return &j, nil
}

func analysisJobResult(err error) (string, string) {
	switch {
	case err == nil:
		return "done", ""
	case errors.Is(err, ErrAnalysisJobDisabled):
		return "skipped", "disabled"
	case errors.Is(err, ErrAnalysisJobUnsupported):
		return "skipped", "unsupported"
	case errors.Is(err, ErrAnalysisJobStale):
		return "skipped", "stale"
	default:
		return "failed", "analysis_failed"
	}
}

func (r *AnalysisJobRunner) update(ctx context.Context, j *claimedAnalysisJob, status, code string) error {
	_, err := r.db.ExecContext(ctx, `UPDATE video_analysis_jobs SET status=?,error_code=?,updated_at=strftime('%s','now'),finished_at=CASE WHEN ?='pending' THEN NULL ELSE strftime('%s','now') END,started_at=CASE WHEN ?='pending' THEN NULL ELSE started_at END WHERE chat_id=? AND message_id=? AND file_id=? AND file_unique_id=? AND revision=? AND status='running'`, status, code, status, status, j.ChatID, j.MessageID, j.FileID, j.FileUniqueID, j.revision)
	return err
}

func (r *AnalysisJobRunner) run() {
	defer close(r.done)
	for {
		select {
		case <-r.stop:
			return
		default:
		}
		j, err := r.claim()
		if err != nil || j == nil {
			timer := time.NewTimer(time.Second)
			select {
			case <-r.stop:
				timer.Stop()
				return
			case <-timer.C:
			}
			continue
		}
		err = r.process(r.ctx, j.AnalysisJob)
		r.mu.Lock()
		if !r.abandoned {
			status, code := analysisJobResult(err)
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			// A failed persistence leaves running work for restart recovery, not retry.
			_ = r.update(ctx, j, status, code)
			cancel()
		}
		r.active = nil
		r.mu.Unlock()
	}
}

// Shutdown stops claims immediately, then lets the current processor finish.
// At deadline, cancellation and a guarded requeue happen before returning. Once
// abandoned, even an uncooperative callback can never mutate this queue again.
// Callers must keep db open until Shutdown returns.
func (r *AnalysisJobRunner) Shutdown(ctx context.Context) error {
	r.mu.Lock()
	if !r.stopping {
		r.stopping = true
		close(r.stop)
	}
	if !r.started {
		r.mu.Unlock()
		return nil
	}
	r.mu.Unlock()
	select {
	case <-r.done:
		r.cancel()
		return nil
	case <-ctx.Done():
		r.mu.Lock()
		defer r.mu.Unlock()
		r.cancel()
		r.abandoned = true
		if r.active != nil {
			cleanup, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if err := r.update(cleanup, r.active, "pending", ""); err != nil {
				return errors.Join(ctx.Err(), err)
			}
		}
		return ctx.Err()
	}
}
