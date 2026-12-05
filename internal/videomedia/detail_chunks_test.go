package videomedia

import (
	"context"
	"database/sql"
	_ "github.com/mattn/go-sqlite3"
	"strings"
	"testing"
)

func TestDetailPagesCanReconstructLongTranscriptWithoutLoss(t *testing.T) {
	db, e := sql.Open("sqlite3", ":memory:")
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if e = EnsureSchema(db); e != nil {
		t.Fatal(e)
	}
	store := NewStore(db)
	o := Occurrence{ChatID: 1, MessageID: 2, FileUniqueID: "fixture"}
	text := strings.Repeat("<猫>\x00\"\\\n", 3000)
	a := Analysis{Completed: true, Summary: "fixture", Duration: 1, Model: "fixture", PipelineVersion: "chunks-v1", TranscriptSegments: []TranscriptSegment{{Start: 0, End: 1, Text: text}}}
	if e = store.Save(context.Background(), o, strings.Repeat("a", 64), a); e != nil {
		t.Fatal(e)
	}
	offset := 0
	var got strings.Builder
	for page := 0; page < 100; page++ {
		d, e := store.GetDetails(context.Background(), o, a.PipelineVersion, DetailsQuery{Kind: "transcript", Offset: offset, Limit: 50})
		if e != nil {
			t.Fatal(e)
		}
		for _, x := range d.Items {
			if x.Truncated {
				t.Fatal("detail tail is irretrievably truncated")
			}
			got.WriteString(x.Text)
		}
		if !d.HasMore {
			break
		}
		if d.NextOffset <= offset {
			t.Fatal("pagination stuck")
		}
		offset = d.NextOffset
	}
	if got.String() != text {
		t.Fatalf("full transcript not retrievable: got %d bytes want %d", got.Len(), len(text))
	}
}
