package reply

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"

	"github.com/focusshifter/muxgoob/internal/videomedia"
)

// A model's detail request may wait/read an automatic job, never compete with
// its attempt or turn a failed job into repeated paid/provider work. Historical
// sources with no matching job retain the explicit on-demand path.
func waitForAutomaticVideo(ctx context.Context, db *sql.DB, o videomedia.Occurrence, src videoSource) (*videomedia.Analysis, bool, error) {
	for {
		if e := checkVideoSourceCurrent(ctx, db, o.ChatID, o.MessageID, src); e != nil {
			return nil, true, e
		}
		var state, file, unique string
		e := db.QueryRowContext(ctx, `SELECT status,file_id,file_unique_id FROM video_analysis_jobs WHERE chat_id=? AND message_id=?`, o.ChatID, o.MessageID).Scan(&state, &file, &unique)
		if errors.Is(e, sql.ErrNoRows) {
			return nil, false, nil
		}
		if e != nil {
			return nil, true, e
		}
		if unique == "" {
			h := sha256.Sum256([]byte(file))
			unique = "file-id:" + hex.EncodeToString(h[:])
		}
		if file != src.FileID || unique != src.UniqueID {
			return nil, false, nil
		}
		if a, e := videomedia.NewStore(db).GetLatestForMessage(ctx, o); e == nil {
			if e = checkVideoSourceCurrent(ctx, db, o.ChatID, o.MessageID, src); e != nil {
				return nil, true, e
			}
			return a, true, nil
		} else if !errors.Is(e, sql.ErrNoRows) {
			return nil, true, e
		}
		switch state {
		case "failed":
			return nil, true, errors.New("automatic video analysis failed; this detail request cannot retry the terminal job")
		case "skipped":
			return nil, true, errors.New("automatic video analysis was skipped; no completed evidence is available")
		case "done":
			return nil, true, errors.New("automatic video job finished but its completed evidence is unavailable")
		case "pending", "running":
		default:
			return nil, true, errors.New("invalid automatic video job state")
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, true, ctx.Err()
		case <-timer.C:
		}
	}
}
