package imagegeneration

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

type MessageRecord struct {
	Record
	MessageID int
}

type SearchOptions struct {
	Patterns                []string
	After, Before           int64
	ExcludeMessageID, Limit int
	Oldest                  bool
	AllPatterns             bool
	PreferPhrase            string
}

// Search filters delivered artifacts in SQL before ordering and limiting. Search
// copies are Unicode-lowercased at Save; exact original prompts remain untouched.
// Patterns are literal substrings (including %, _ and backslash), not SQL LIKE.
func Search(ctx context.Context, db *sql.DB, chatID int64, opt SearchOptions) ([]MessageRecord, error) {
	if db == nil {
		return nil, errors.New("image generation database is nil")
	}
	limit := opt.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 250 {
		limit = 250
	}
	query := `SELECT g.id, g.chat_id, g.source_message_id, g.prompt, g.revised_prompt,
 g.provider, g.model, g.size, g.quality, g.output_format, g.created_at, m.message_id
 FROM image_generations g JOIN image_generation_messages m ON m.generation_id = g.id AND m.chat_id = g.chat_id
 WHERE m.chat_id = ?`
	args := []interface{}{chatID}
	if opt.After != 0 {
		query += ` AND g.created_at >= ?`
		args = append(args, opt.After)
	}
	if opt.Before != 0 {
		query += ` AND g.created_at <= ?`
		args = append(args, opt.Before)
	}
	if opt.ExcludeMessageID != 0 {
		query += ` AND m.message_id != ?`
		args = append(args, opt.ExcludeMessageID)
	}
	if len(opt.Patterns) > 0 {
		clauses := make([]string, 0, len(opt.Patterns))
		for _, pattern := range opt.Patterns {
			clauses = append(clauses, `(instr(g.prompt_search, ?) > 0 OR instr(g.revised_prompt_search, ?) > 0)`)
			pattern = strings.ToLower(pattern)
			args = append(args, pattern, pattern)
		}
		joiner := " OR "
		if opt.AllPatterns {
			joiner = " AND "
		}
		query += ` AND (` + strings.Join(clauses, joiner) + `)`
	}
	direction := " DESC"
	if opt.Oldest {
		direction = " ASC"
	}
	orderPrefix := ""
	if opt.PreferPhrase != "" && !opt.Oldest {
		orderPrefix = `(instr(g.prompt_search, ?) > 0 OR instr(g.revised_prompt_search, ?) > 0) DESC, `
		phrase := strings.ToLower(opt.PreferPhrase)
		args = append(args, phrase, phrase)
	}
	query += ` ORDER BY ` + orderPrefix + `g.created_at` + direction + `, g.id` + direction + `, m.message_id` + direction + ` LIMIT ?`
	args = append(args, limit)
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	records := make([]MessageRecord, 0)
	for rows.Next() {
		var r MessageRecord
		if err := rows.Scan(&r.ID, &r.ChatID, &r.SourceMessageID, &r.Prompt, &r.RevisedPrompt, &r.Provider, &r.Model, &r.Size, &r.Quality, &r.OutputFormat, &r.CreatedAt, &r.MessageID); err != nil {
			return nil, err
		}
		records = append(records, r)
	}
	return records, rows.Err()
}
