package imagegeneration

import (
	"context"
	"database/sql"
	"testing"
)

func TestSearchFiltersBeforeLimitAndKeepsChatScope(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := EnsureSchema(db); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	save := func(chat int64, msg int, at int64, prompt, revised string) {
		t.Helper()
		id, err := Save(ctx, db, Record{ChatID: chat, Prompt: prompt, RevisedPrompt: revised, CreatedAt: at})
		if err != nil {
			t.Fatal(err)
		}
		if msg > 0 {
			if err := Link(ctx, db, id, chat, msg, "photo", "", ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	save(1, 10, 100, "РОЗОВАЯ 🌷 100% _literal\\", "")
	save(1, 11, 200, "other", "Коробка")
	save(1, 12, 300, "new irrelevant", "")
	save(2, 10, 400, "РОЗОВАЯ 🌷", "Коробка")
	save(1, 0, 500, "undelivered розовая", "")
	cases := []struct {
		name string
		opt  SearchOptions
		ids  []int
	}{
		{"filter before limit", SearchOptions{Patterns: []string{"розовая"}, Limit: 1}, []int{10}},
		{"OR revised", SearchOptions{Patterns: []string{"розовая", "коробка"}}, []int{11, 10}},
		{"literal percent", SearchOptions{Patterns: []string{"%"}}, []int{10}},
		{"literal underscore", SearchOptions{Patterns: []string{"_literal\\"}}, []int{10}},
		{"bounded inclusive", SearchOptions{After: 100, Before: 200}, []int{11, 10}},
		{"exclude", SearchOptions{ExcludeMessageID: 12, Limit: 1}, []int{11}},
		{"oldest", SearchOptions{Oldest: true, Limit: 2}, []int{10, 11}},
		{"none", SearchOptions{Patterns: []string{"absent"}}, nil},
		{"list", SearchOptions{}, []int{12, 11, 10}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Search(ctx, db, 1, tc.opt)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tc.ids) {
				t.Fatalf("count=%d want=%v", len(got), tc.ids)
			}
			for i, r := range got {
				if r.MessageID != tc.ids[i] || r.ChatID != 1 {
					t.Fatalf("row=%#v want id=%d", r, tc.ids[i])
				}
			}
		})
	}
	for i := 0; i < 255; i++ {
		save(3, i+1, int64(i+1), "many", "")
	}
	got, err := Search(ctx, db, 3, SearchOptions{Limit: 1000})
	if err != nil || len(got) != 250 {
		t.Fatalf("cap=%d err=%v", len(got), err)
	}
}
