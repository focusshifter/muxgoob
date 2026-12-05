package videomedia

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strings"
)

var ErrAnalysisConflict = errors.New("immutable video analysis already exists with different data")

type Store struct{ db *sql.DB }

func NewStore(db *sql.DB) *Store { return &Store{db: db} }

// EnsureSchema keeps the immutable content cache separate from message ACLs.
// Pipeline versions MUST incorporate the configured model and analysis options.
func EnsureSchema(db *sql.DB) error {
	if db == nil {
		return errors.New("nil video database")
	}
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS video_analysis_cache (
 content_hash TEXT NOT NULL CHECK(length(content_hash)=64), pipeline_version TEXT NOT NULL,
 analysis_json TEXT NOT NULL CHECK(length(analysis_json)<=2097152),
 created_at INTEGER NOT NULL DEFAULT (strftime('%s','now')),
 PRIMARY KEY(content_hash,pipeline_version));
 CREATE TABLE IF NOT EXISTS video_analysis_occurrences (
 chat_id INTEGER NOT NULL, message_id INTEGER NOT NULL, file_unique_id TEXT NOT NULL,
 content_hash TEXT NOT NULL, pipeline_version TEXT NOT NULL,
 PRIMARY KEY(chat_id,message_id,file_unique_id,pipeline_version),
 FOREIGN KEY(content_hash,pipeline_version) REFERENCES video_analysis_cache(content_hash,pipeline_version));
 CREATE INDEX IF NOT EXISTS idx_video_occurrences_chat_file ON video_analysis_occurrences(chat_id,file_unique_id,pipeline_version);`)
	if err != nil {
		return err
	}
	if err := EnsureAnalysisJobs(db); err != nil {
		return err
	}
	return EnsureLinkPreviews(db)
}
func validateHash(hash string) error {
	if len(hash) != 64 || strings.ToLower(hash) != hash {
		return errors.New("expected lowercase SHA-256 of actual media bytes")
	}
	_, err := hex.DecodeString(hash)
	return err
}
func validVersion(version string) error {
	if strings.TrimSpace(version) == "" || len(version) > 128 {
		return errors.New("explicit model/config pipeline version required")
	}
	return nil
}

type execQuerier interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func put(ctx context.Context, db execQuerier, hash string, a Analysis) error {
	if err := validateHash(hash); err != nil {
		return err
	}
	b, err := EncodeAnalysis(a)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO video_analysis_cache(content_hash,pipeline_version,analysis_json) VALUES(?,?,?) ON CONFLICT(content_hash,pipeline_version) DO NOTHING`, hash, a.PipelineVersion, string(b))
	if err != nil {
		return err
	}
	var existing string
	if err := db.QueryRowContext(ctx, `SELECT analysis_json FROM video_analysis_cache WHERE content_hash=? AND pipeline_version=?`, hash, a.PipelineVersion).Scan(&existing); err != nil {
		return err
	}
	if existing != string(b) {
		return ErrAnalysisConflict
	}
	return nil
}

// PutAnalysis and GetByContentHash are HOST-ONLY cache operations. Never expose
// them as model tools: a hash proves content identity, not chat authorization.
func (s *Store) PutAnalysis(ctx context.Context, hash string, a Analysis) error {
	return put(ctx, s.db, hash, a)
}
func (s *Store) GetByContentHash(ctx context.Context, hash, version string) (*Analysis, error) {
	if err := validateHash(hash); err != nil {
		return nil, err
	}
	if err := validVersion(version); err != nil {
		return nil, err
	}
	return decode(s.db.QueryRowContext(ctx, `SELECT analysis_json FROM video_analysis_cache WHERE content_hash=? AND pipeline_version=?`, hash, version))
}
func link(ctx context.Context, db execQuerier, o Occurrence, hash, version string) error {
	if err := o.validate(); err != nil {
		return err
	}
	if err := validateHash(hash); err != nil {
		return err
	}
	if err := validVersion(version); err != nil {
		return err
	}
	res, err := db.ExecContext(ctx, `INSERT INTO video_analysis_occurrences(chat_id,message_id,file_unique_id,content_hash,pipeline_version) SELECT ?,?,?,content_hash,pipeline_version FROM video_analysis_cache WHERE content_hash=? AND pipeline_version=? ON CONFLICT(chat_id,message_id,file_unique_id,pipeline_version) DO UPDATE SET content_hash=excluded.content_hash`, o.ChatID, o.MessageID, o.FileUniqueID, hash, version)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// SaveOccurrence is host-only: call only after checking that this actual
// message in this actual chat contains the freshly hashed local media bytes.
func (s *Store) SaveOccurrence(ctx context.Context, o Occurrence, hash, version string) error {
	return link(ctx, s.db, o, hash, version)
}

// Save atomically inserts immutable content and registers its authorized occurrence.
func (s *Store) Save(ctx context.Context, o Occurrence, hash string, a Analysis) error {
	if err := o.validate(); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := put(ctx, tx, hash, a); err != nil {
		return err
	}
	if err := link(ctx, tx, o, hash, a.PipelineVersion); err != nil {
		return err
	}
	return tx.Commit()
}
func decode(row *sql.Row) (*Analysis, error) {
	var raw string
	if err := row.Scan(&raw); err != nil {
		return nil, err
	}
	if len(raw) > MaxAnalysisBytes {
		return nil, errors.New("oversized stored video analysis")
	}
	var a Analysis
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		return nil, err
	}
	if err := a.validate(); err != nil {
		return nil, err
	}
	return &a, nil
}
func (s *Store) GetForMessage(ctx context.Context, o Occurrence, version string) (*Analysis, error) {
	if err := o.validate(); err != nil {
		return nil, err
	}
	if err := validVersion(version); err != nil {
		return nil, err
	}
	return decode(s.db.QueryRowContext(ctx, `SELECT c.analysis_json FROM video_analysis_occurrences o JOIN video_analysis_cache c ON c.content_hash=o.content_hash AND c.pipeline_version=o.pipeline_version WHERE o.chat_id=? AND o.message_id=? AND o.file_unique_id=? AND o.pipeline_version=?`, o.ChatID, o.MessageID, o.FileUniqueID, version))
}

// GetLatestForMessage retrieves the exact authorized occurrence even after
// model/config upgrades; a completed context card must keep its evidence readable.
func (s *Store) GetLatestForMessage(ctx context.Context, o Occurrence) (*Analysis, error) {
	if err := o.validate(); err != nil {
		return nil, err
	}
	return decode(s.db.QueryRowContext(ctx, `SELECT c.analysis_json FROM video_analysis_occurrences o JOIN video_analysis_cache c ON c.content_hash=o.content_hash AND c.pipeline_version=o.pipeline_version WHERE o.chat_id=? AND o.message_id=? AND o.file_unique_id=? ORDER BY c.created_at DESC,c.rowid DESC LIMIT 1`, o.ChatID, o.MessageID, o.FileUniqueID))
}

// Get is an alias for scoped GetForMessage, never a global cache lookup.
func (s *Store) Get(ctx context.Context, o Occurrence, version string) (*Analysis, error) {
	return s.GetForMessage(ctx, o, version)
}

// GetCachedForChat only returns content already associated with an occurrence
// in this chat. FileUniqueID is not proof that a new occurrence has equal bytes.
func (s *Store) GetCachedForChat(ctx context.Context, chatID int64, fileUniqueID, version string) (*Analysis, error) {
	if err := (Occurrence{ChatID: chatID, MessageID: 1, FileUniqueID: fileUniqueID}).validate(); err != nil {
		return nil, err
	}
	if err := validVersion(version); err != nil {
		return nil, err
	}
	return decode(s.db.QueryRowContext(ctx, `SELECT c.analysis_json FROM video_analysis_occurrences o JOIN video_analysis_cache c ON c.content_hash=o.content_hash AND c.pipeline_version=o.pipeline_version WHERE o.chat_id=? AND o.file_unique_id=? AND o.pipeline_version=? ORDER BY o.message_id DESC LIMIT 1`, chatID, fileUniqueID, version))
}

type DetailsQuery struct {
	Kind   string  // empty, "transcript", or "visual"
	Start  float64 // inclusive overlap filter, seconds
	End    float64 // zero means duration
	Offset int     // offset into the filtered, timestamp-sorted evidence
	Limit  int     // clamped to [1,50], default 20
}
type Detail struct {
	Kind      string  `json:"kind"`
	Start     float64 `json:"start"`
	End       float64 `json:"end"`
	Text      string  `json:"text"`
	Truncated bool    `json:"truncated,omitempty"`
	Part      int     `json:"part,omitempty"`
	Parts     int     `json:"parts,omitempty"`
}
type Details struct {
	Items      []Detail `json:"items"`
	HasMore    bool     `json:"has_more"`
	NextOffset int      `json:"next_offset"`
	Partial    bool     `json:"partial"`
}

// GetDetails bounds both item count and serialized JSON bytes, including escaping.
// Long entries are split losslessly; offsets count the resulting stable chunks.
func (s *Store) GetDetails(ctx context.Context, o Occurrence, version string, q DetailsQuery) (Details, error) {
	a, err := s.GetForMessage(ctx, o, version)
	if err != nil {
		return Details{}, err
	}
	return DetailsForAnalysis(*a, q)
}

// DetailsForAnalysis paginates already-authorized evidence without database access.
// The caller must resolve its chat/message permission before supplying Analysis.
func DetailsForAnalysis(a Analysis, q DetailsQuery) (Details, error) {
	out := Details{Items: []Detail{}}
	if q.Kind != "" && q.Kind != "transcript" && q.Kind != "visual" {
		return out, errors.New("unknown details kind")
	}
	if !validTime(q.Start) || !validTime(q.End) || q.Offset < 0 || (q.End != 0 && q.End < q.Start) {
		return out, errors.New("invalid details bounds")
	}
	if q.Limit <= 0 {
		q.Limit = 20
	}
	if q.Limit > 50 {
		q.Limit = 50
	}
	if err := a.validate(); err != nil {
		return out, err
	}
	out.Partial = a.Coverage.Partial
	end := q.End
	if end == 0 {
		end = a.Duration
	}
	items := []Detail{}
	add := func(kind string, start, stop float64, text string) {
		if start <= end && stop >= q.Start {
			runes := []rune(text)
			parts := (len(runes) + 999) / 1000
			for offset := 0; offset < len(runes); offset += 1000 {
				stopAt := offset + 1000
				if stopAt > len(runes) {
					stopAt = len(runes)
				}
				d := Detail{Kind: kind, Start: start, End: stop, Text: string(runes[offset:stopAt])}
				if parts > 1 {
					d.Part = offset/1000 + 1
					d.Parts = parts
				}
				items = append(items, d)
			}
		}
	}
	if q.Kind != "visual" {
		for _, v := range a.TranscriptSegments {
			add("transcript", v.Start, v.End, v.Text)
		}
	}
	if q.Kind != "transcript" {
		for _, v := range a.VisualObservations {
			add("visual", v.Start, v.End, v.Text)
		}
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].Start < items[j].Start })
	if q.Offset >= len(items) {
		out.NextOffset = q.Offset
		return out, nil
	}
	out.NextOffset = q.Offset
	for i := q.Offset; i < len(items) && len(out.Items) < q.Limit; i++ {
		out.Items = append(out.Items, items[i])
		out.NextOffset = i + 1
		out.HasMore = out.NextOffset < len(items)
		b, err := json.Marshal(out)
		if err != nil {
			return Details{}, err
		}
		if len(b) > MaxDetailsBytes {
			out.Items = out.Items[:len(out.Items)-1]
			out.NextOffset = i
			out.HasMore = true
			break
		}
	}
	return out, nil
}
