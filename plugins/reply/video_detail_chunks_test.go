package reply

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/focusshifter/muxgoob/internal/videomedia"
	"github.com/tucnak/telebot"
	"strings"
	"testing"
)

func TestVideoToolTranscriptPagesAreLossless(t *testing.T) {
	text := strings.Repeat("<猫>\x00\"\\\n", 3000)
	a := &videomedia.Analysis{Completed: true, Summary: strings.Repeat("\x00", 240), Duration: 1, Model: "fixture", PipelineVersion: "fixture", TranscriptSegments: []videomedia.TranscriptSegment{{Start: 0, End: 1, Text: text}}, Coverage: videomedia.Coverage{AudioStatus: strings.Repeat("\x00", 120), Limitations: []string{strings.Repeat("\x00", 120), strings.Repeat("\x00", 120), strings.Repeat("\x00", 120), strings.Repeat("\x00", 120)}}}
	tool := NewVideoDetailsTool(1, nil, false)
	tool.resolve = func(context.Context, int64, int, *telebot.Message, bool) (*videomedia.Analysis, error) { return a, nil }
	offset := 0
	var got strings.Builder
	for n := 0; n < 100; n++ {
		raw, e := tool.Execute(context.Background(), fmt.Sprintf(`{"message_id":2,"section":"transcript","offset":%d,"limit":50}`, offset))
		if e != nil {
			t.Fatal(e)
		}
		if len(raw) > videomedia.MaxDetailsBytes {
			t.Fatal("tool envelope exceeded budget")
		}
		var page videoDetailsResult
		if e = json.Unmarshal([]byte(raw), &page); e != nil {
			t.Fatal(e)
		}
		for _, v := range page.Details.Items {
			if v.Truncated {
				t.Fatal("full transcript tail discarded")
			}
			got.WriteString(v.Text)
		}
		if !page.Details.HasMore {
			break
		}
		if page.Details.NextOffset <= offset {
			t.Fatal("pagination stuck")
		}
		offset = page.Details.NextOffset
	}
	if got.String() != text {
		t.Fatalf("tool lost transcript: got %d bytes want %d", got.Len(), len(text))
	}
}
