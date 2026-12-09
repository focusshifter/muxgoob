package tools

import (
	"context"
	"encoding/json"
	"github.com/focusshifter/muxgoob/internal/imagegeneration"
	"github.com/focusshifter/muxgoob/utils/testutils"
	"strings"
	"testing"
)

func TestGeneratedImageRelevanceKeepsOldExactMatchPastCandidateLimit(t *testing.T) {
	db := testutils.SetupTestDB(t)
	createToolTestTables(t, db)
	if e := imagegeneration.EnsureSchema(db); e != nil {
		t.Fatal(e)
	}
	insertUser(t, db, 1, "bot", "", "")
	seedGenerationSearch(t, db, 100, 1, 1000, "cat dog original exact", true)
	for i := 2; i < 270; i++ {
		seedGenerationSearch(t, db, 100, i, int64(1000+i), "cat recent partial", true)
	}
	for i := 270; i < 540; i++ {
		seedGenerationSearch(t, db, 100, i, int64(1000+i), "dog "+strings.Repeat("separate ", 100)+"cat dispersed", true)
	}
	for _, args := range []string{`{"query":"cat dog","limit":1}`, `{"query":"cat dog","media_type":"generated_image","limit":1}`} {
		raw, e := NewSearchMessagesTool(db, 100, 0).Execute(context.Background(), args)
		if e != nil {
			t.Fatal(e)
		}
		var out searchMessagesResult
		if e = json.Unmarshal([]byte(raw), &out); e != nil {
			t.Fatal(e)
		}
		if out.Count != 1 || out.Results[0].MessageID != 1 {
			t.Fatal("old strongest match lost behind candidate cap", raw)
		}
	}
}
