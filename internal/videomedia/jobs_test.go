package videomedia

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func enqueueJob(t *testing.T, db *sql.DB, j AnalysisJob) {
	t.Helper()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err = EnqueueAnalysisJobTx(context.Background(), tx, j); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
}
func jobState(t *testing.T, db *sql.DB, j AnalysisJob) (string, int, string) {
	t.Helper()
	var status, code string
	var attempts int
	if err := db.QueryRow(`SELECT status,attempt_count,error_code FROM video_analysis_jobs WHERE chat_id=? AND message_id=?`, j.ChatID, j.MessageID).Scan(&status, &attempts, &code); err != nil {
		t.Fatal(err)
	}
	return status, attempts, code
}
func waitJob(t *testing.T, db *sql.DB, j AnalysisJob, want string) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		s, _, _ := jobState(t, db, j)
		if s == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("job did not become %s", want)
}
func stopRunner(t *testing.T, r *AnalysisJobRunner) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := r.Shutdown(ctx); err != nil {
		t.Error(err)
	}
}

func TestAnalysisJobsValidationAndTransactions(t *testing.T) {
	db := testStore(t).db
	ctx := context.Background()
	good := AnalysisJob{-10, 1, "file", "unique"}
	bad := []AnalysisJob{{0, 1, "file", "unique"}, {1, 0, "file", "unique"}, {1, 1, "", "unique"}, {1, 1, " file", "unique"}, {1, 1, "file", "uni\nque"}}
	legacy := good
	legacy.FileUniqueID = ""
	enqueueJob(t, db, legacy)
	enqueueJob(t, db, good)
	for _, j := range bad {
		tx, _ := db.Begin()
		if err := EnqueueAnalysisJobTx(ctx, tx, j); err == nil {
			t.Errorf("accepted %#v", j)
		}
		tx.Rollback()
	}
	if err := EnqueueAnalysisJobTx(ctx, nil, good); err == nil {
		t.Fatal("nil tx accepted")
	}
	enqueueJob(t, db, good)
	tx, _ := db.Begin()
	if err := DeleteAnalysisJobTx(ctx, tx, good.ChatID, good.MessageID); err != nil {
		t.Fatal(err)
	}
	tx.Rollback()
	jobState(t, db, good)
	tx, _ = db.Begin()
	if err := DeleteAnalysisJobTx(ctx, tx, good.ChatID, good.MessageID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var n int
	db.QueryRow(`SELECT count(*) FROM video_analysis_jobs`).Scan(&n)
	if n != 0 {
		t.Fatal(n)
	}
}
func TestAnalysisJobsDiskRestartRecovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs.db")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := EnsureSchema(db); err != nil {
		t.Fatal(err)
	}
	j := AnalysisJob{1, 1, "file", ""}
	enqueueJob(t, db, j)
	r := NewAnalysisJobRunner(db, func(context.Context, AnalysisJob) error { return nil })
	r.ctx = context.Background()
	if _, err := r.claim(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	reopened.SetMaxOpenConns(1)
	next := NewAnalysisJobRunner(reopened, func(ctx context.Context, got AnalysisJob) error {
		if got != j {
			return errors.New("wrong recovered identity")
		}
		_, err := reopened.ExecContext(ctx, `SELECT 1`)
		return err
	})
	if err := next.Start(); err != nil {
		t.Fatal(err)
	}
	waitJob(t, reopened, j, "done")
	stopRunner(t, next)
	_, attempts, _ := jobState(t, reopened, j)
	if attempts != 2 {
		t.Fatalf("attempts=%d", attempts)
	}
}

func TestAnalysisJobsRecoveryAndNoRetry(t *testing.T) {
	db := testStore(t).db
	j := AnalysisJob{-1, 1, "f", "u"}
	enqueueJob(t, db, j)
	if _, err := db.Exec(`UPDATE video_analysis_jobs SET status='running',attempt_count=1`); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	r := NewAnalysisJobRunner(db, func(ctx context.Context, j AnalysisJob) error {
		calls.Add(1)
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM video_analysis_jobs`).Scan(&n); err != nil {
			return err
		}
		return errors.New("secret provider URL/token")
	})
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	waitJob(t, db, j, "failed")
	enqueueJob(t, db, j)
	time.Sleep(1100 * time.Millisecond)
	stopRunner(t, r)
	s, a, c := jobState(t, db, j)
	if s != "failed" || a != 2 || c != "analysis_failed" || calls.Load() != 1 {
		t.Fatalf("%s %d %s calls=%d", s, a, c, calls.Load())
	}
	r2 := NewAnalysisJobRunner(db, func(context.Context, AnalysisJob) error { calls.Add(1); return nil })
	if err := r2.Start(); err != nil {
		t.Fatal(err)
	}
	stopRunner(t, r2)
	if calls.Load() != 1 {
		t.Fatal("terminal job retried")
	}
}
func TestAnalysisJobsReplacementAndSerial(t *testing.T) {
	db := testStore(t).db
	j := AnalysisJob{-1, 1, "old", "u"}
	enqueueJob(t, db, j)
	started := make(chan AnalysisJob, 3)
	release := make(chan struct{})
	var active, max atomic.Int32
	r := NewAnalysisJobRunner(db, func(ctx context.Context, j AnalysisJob) error {
		n := active.Add(1)
		defer active.Add(-1)
		if n > max.Load() {
			max.Store(n)
		}
		started <- j
		if j.FileID == "old" {
			<-release
		}
		return nil
	})
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	<-started
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tx, err := db.Begin()
			if err != nil {
				t.Error(err)
				return
			}
			defer tx.Rollback()
			if err := EnqueueAnalysisJobTx(context.Background(), tx, j); err != nil {
				t.Error(err)
				return
			}
			if err := tx.Commit(); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	replacement := j
	replacement.FileID = "new"
	replacement.FileUniqueID = "newunique"
	enqueueJob(t, db, replacement)
	close(release)
	waitJob(t, db, replacement, "done")
	got := <-started
	if got != replacement {
		t.Fatalf("replacement skipped: %+v", got)
	}
	stopRunner(t, r)
	_, a, _ := jobState(t, db, j)
	if max.Load() != 1 || a != 1 {
		t.Fatalf("max=%d attempts=%d", max.Load(), a)
	}
}
func TestAnalysisJobsSkipCodes(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
	}{{ErrAnalysisJobDisabled, "disabled"}, {ErrAnalysisJobUnsupported, "unsupported"}, {ErrAnalysisJobStale, "stale"}} {
		t.Run(tc.code, func(t *testing.T) {
			db := testStore(t).db
			j := AnalysisJob{1, 1, "f", "u"}
			enqueueJob(t, db, j)
			r := NewAnalysisJobRunner(db, func(context.Context, AnalysisJob) error { return fmt.Errorf("wrapped: %w", tc.err) })
			if err := r.Start(); err != nil {
				t.Fatal(err)
			}
			waitJob(t, db, j, "skipped")
			stopRunner(t, r)
			_, _, code := jobState(t, db, j)
			if code != tc.code {
				t.Fatal(code)
			}
		})
	}
}
func TestAnalysisJobsIdlePolling(t *testing.T) {
	db := testStore(t).db
	var calls atomic.Int32
	r := NewAnalysisJobRunner(db, func(context.Context, AnalysisJob) error { calls.Add(1); return nil })
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	// No archive scan/backfill; only a newly committed queue row is eligible.
	time.Sleep(20 * time.Millisecond)
	j := AnalysisJob{1, 1, "new-file", ""}
	enqueueJob(t, db, j)
	waitJob(t, db, j, "done")
	stopRunner(t, r)
	if calls.Load() != 1 {
		t.Fatalf("calls=%d", calls.Load())
	}
}

func TestAnalysisJobsTerminalDuplicates(t *testing.T) {
	db := testStore(t).db
	for i, status := range []string{"pending", "running", "done", "failed", "skipped"} {
		j := AnalysisJob{1, i + 1, "file", ""}
		enqueueJob(t, db, j)
		if _, err := db.Exec(`UPDATE video_analysis_jobs SET status=?,attempt_count=7 WHERE message_id=?`, status, j.MessageID); err != nil {
			t.Fatal(err)
		}
		enqueueJob(t, db, j)
		got, attempts, _ := jobState(t, db, j)
		if got != status || attempts != 7 {
			t.Fatalf("duplicate reset %s: %s/%d", status, got, attempts)
		}
	}
}

func TestAnalysisJobsSupersededFinish(t *testing.T) {
	for _, edit := range []string{"replace", "roundtrip", "delete-reinsert"} {
		t.Run(edit, func(t *testing.T) {
			db := testStore(t).db
			j := AnalysisJob{1, 1, "old", "unique"}
			enqueueJob(t, db, j)
			r := NewAnalysisJobRunner(db, func(context.Context, AnalysisJob) error { return nil })
			// Exercise the exact production claim/finish guards without timing dependence.
			r.ctx = context.Background()
			old, err := r.claim()
			if err != nil || old == nil {
				t.Fatalf("claim: %v", err)
			}
			switch edit {
			case "replace", "roundtrip":
				newer := j
				newer.FileID = "new"
				enqueueJob(t, db, newer)
				if edit == "roundtrip" {
					enqueueJob(t, db, j)
				}
			case "delete-reinsert":
				tx, err := db.Begin()
				if err != nil {
					t.Fatal(err)
				}
				if err := DeleteAnalysisJobTx(context.Background(), tx, j.ChatID, j.MessageID); err != nil {
					t.Fatal(err)
				}
				if err := tx.Commit(); err != nil {
					t.Fatal(err)
				}
				enqueueJob(t, db, j)
			}
			next, err := r.claim()
			if err != nil || next == nil {
				t.Fatalf("replacement claim: %v", err)
			}
			if err := r.update(context.Background(), old, "done", ""); err != nil {
				t.Fatal(err)
			}
			status, _, _ := jobState(t, db, j)
			if status != "running" {
				t.Fatalf("stale finish clobbered replacement: %s", status)
			}
			if err := r.update(context.Background(), next, "done", ""); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAnalysisJobsShutdownUncooperative(t *testing.T) {
	db := testStore(t).db
	j := AnalysisJob{1, 1, "f", "u"}
	enqueueJob(t, db, j)
	started, release := make(chan struct{}), make(chan struct{})
	r := NewAnalysisJobRunner(db, func(context.Context, AnalysisJob) error { close(started); <-release; return nil })
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	<-started
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := r.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	status, _, _ := jobState(t, db, j)
	if status != "pending" {
		t.Fatalf("not requeued before shutdown returned: %s", status)
	}
	// A late callback must not issue any SQL after Shutdown, even if the database
	// is still available and another lifecycle already picked up the same job.
	if _, err := db.Exec(`CREATE TABLE late_job_writes (n INTEGER); CREATE TRIGGER observe_late_job_write BEFORE UPDATE ON video_analysis_jobs BEGIN INSERT INTO late_job_writes VALUES(1); END;`); err != nil {
		t.Fatal(err)
	}
	close(release)
	select {
	case <-r.done:
	case <-time.After(time.Second):
		t.Fatal("worker did not exit")
	}
	status, _, _ = jobState(t, db, j)
	if status != "pending" {
		t.Fatal(status)
	}
	var writes int
	if err := db.QueryRow(`SELECT count(*) FROM late_job_writes`).Scan(&writes); err != nil {
		t.Fatal(err)
	}
	if writes != 0 {
		t.Fatalf("late writes after shutdown: %d", writes)
	}
}

func TestAnalysisJobsShutdown(t *testing.T) {
	for _, cancelActive := range []bool{false, true} {
		t.Run(fmt.Sprint(cancelActive), func(t *testing.T) {
			db := testStore(t).db
			j := AnalysisJob{1, 1, "f", "u"}
			next := AnalysisJob{1, 2, "f2", "u2"}
			enqueueJob(t, db, j)
			enqueueJob(t, db, next)
			started := make(chan struct{})
			release := make(chan struct{})
			exited := make(chan struct{})
			var calls atomic.Int32
			r := NewAnalysisJobRunner(db, func(ctx context.Context, j AnalysisJob) error {
				calls.Add(1)
				close(started)
				defer close(exited)
				select {
				case <-release:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			})
			if err := r.Start(); err != nil {
				t.Fatal(err)
			}
			<-started
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			errResult := make(chan error, 1)
			go func() { errResult <- r.Shutdown(ctx) }()
			<-r.stop
			if !cancelActive {
				close(release)
			}
			err := <-errResult
			if cancelActive {
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("shutdown=%v", err)
				}
				<-exited
				waitJob(t, db, j, "pending")
			} else {
				if err != nil {
					t.Fatal(err)
				}
				waitJob(t, db, j, "done")
			}
			s, _, _ := jobState(t, db, next)
			if s != "pending" || calls.Load() != 1 {
				t.Fatalf("next=%s calls=%d", s, calls.Load())
			}
		})
	}
}
