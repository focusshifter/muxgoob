package reply

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"encoding/json"
	"github.com/focusshifter/muxgoob/internal/videomedia"
	"github.com/tucnak/telebot"
)

func videoTestAnalysis() *videomedia.Analysis {
	return &videomedia.Analysis{Completed: true, Summary: "A factual compact summary", Duration: 100, Model: "test", PipelineVersion: "test-v1", TranscriptSegments: []videomedia.TranscriptSegment{{Start: 1, End: 2, Text: "first"}, {Start: 5, End: 6, Text: "second"}, {Start: 9, End: 10, Text: "third"}}, VisualObservations: []videomedia.VisualObservation{{Start: 3, End: 4, Text: "visual"}}, Coverage: videomedia.Coverage{Partial: true, AudioStatus: "partial"}}
}
func TestVideoDetailsToolScopedPagination(t *testing.T) {
	current := &telebot.Message{ID: 88, Chat: &telebot.Chat{ID: 123}}
	tool := NewVideoDetailsTool(123, current, true)
	calls := 0
	tool.resolve = func(_ context.Context, chat int64, id int, m *telebot.Message, allow bool) (*videomedia.Analysis, error) {
		calls++
		if chat != 123 || id != 42 || m != current || !allow {
			t.Fatal("constructor scope was not preserved")
		}
		return videoTestAnalysis(), nil
	}
	result, err := tool.Execute(context.Background(), `{"message_id":42,"section":"all","offset":1,"limit":2,"start":0,"end":8}`)
	if err != nil {
		t.Fatal(err)
	}
	var got videoDetailsResult
	if err = json.Unmarshal([]byte(result), &got); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || len(got.Details.Items) != 2 || got.Details.Items[0].Kind != "visual" || got.Details.Items[1].Text != "second" || got.Details.NextOffset != 3 || got.Details.HasMore || !got.Coverage.Partial {
		t.Fatalf("bad page: %s", result)
	}
	if strings.Contains(result, "content_hash") || strings.Contains(result, "file_id") || strings.Contains(result, "chat_id") {
		t.Fatal(result)
	}
}
func TestVideoDetailsRejectsInvalidArgumentsWithoutAnalysis(t *testing.T) {
	tool := NewVideoDetailsTool(1, nil, true)
	tool.resolve = func(context.Context, int64, int, *telebot.Message, bool) (*videomedia.Analysis, error) {
		t.Fatal("called for invalid arguments")
		return nil, nil
	}
	for _, args := range []string{`{}`, `{"message_id":-1}`, `{"message_id":0}`, `{"message_id":1,"chat_id":2}`, `{"message_id":1,"model":"paid"}`, `{"message_id":1,"limit":51}`, `{"message_id":1,"limit":0}`, `{"message_id":1,"offset":-1}`, `{"message_id":1,"start":-1}`, `{"message_id":1,"start":NaN}`, `{"message_id":1,"end":1e999}`, `{"message_id":1,"start":2,"end":1}`, `{"message_id":1,"section":"hash"}`, `{"message_id":1} {}`} {
		if _, err := tool.Execute(context.Background(), args); err == nil {
			t.Errorf("accepted %s", args)
		}
	}
	schema := tool.Definition().Function.Parameters.(map[string]any)
	if schema["additionalProperties"] != false {
		t.Fatal("loose schema")
	}
}
func TestVideoDetailsCachedOnlyAndHonestUnavailable(t *testing.T) {
	var tool *VideoDetailsTool
	for _, candidate := range memoryAdminTools(nil, 321) {
		if v, ok := candidate.(*VideoDetailsTool); ok {
			tool = v
		}
	}
	if tool == nil || tool.allowAnalyze || tool.current != nil {
		t.Fatal("admin video tool not cache-only")
	}
	tool.resolve = func(_ context.Context, chat int64, _ int, current *telebot.Message, allow bool) (*videomedia.Analysis, error) {
		if chat != 321 || allow || current != nil {
			t.Fatal("unsafe admin callback")
		}
		return nil, errors.New("/secret/path raw-file-id")
	}
	result, err := tool.Execute(context.Background(), `{"message_id":1}`)
	if err == nil || result != "" || strings.Contains(err.Error(), "secret") {
		t.Fatalf("invented or leaked analysis: %q %v", result, err)
	}
	if _, ok := any(tool).(interface{ WasSent() bool }); ok {
		t.Fatal("read tool must not be a sending tool")
	}
}
func TestVideoDetailsSerializedBoundsAndProgress(t *testing.T) {
	a := videoTestAnalysis()
	a.Summary = strings.Repeat("\x01", 1000)
	a.Coverage.AudioStatus = strings.Repeat("\x01", 1000)
	for i := 0; i < 100; i++ {
		a.Coverage.FrameTimestamps = append(a.Coverage.FrameTimestamps, float64(i))
		if i < 10 {
			a.Coverage.Limitations = append(a.Coverage.Limitations, strings.Repeat("\x01", 1000))
		}
	}
	for i := 0; i < 90; i++ {
		a.TranscriptSegments = append(a.TranscriptSegments, videomedia.TranscriptSegment{Start: 10, End: 11, Text: strings.Repeat("\x01", 3000)})
	}
	tool := NewVideoDetailsTool(1, nil, true)
	tool.resolve = func(context.Context, int64, int, *telebot.Message, bool) (*videomedia.Analysis, error) { return a, nil }
	offset := 0
	seen := 0
	wantBytes := 0
	for _, s := range a.TranscriptSegments {
		wantBytes += len(s.Text)
	}
	for _, s := range a.VisualObservations {
		wantBytes += len(s.Text)
	}
	seenBytes := 0
	for page := 0; page < 1000; page++ {
		result, err := tool.Execute(context.Background(), fmt.Sprintf(`{"message_id":1,"offset":%d,"limit":50}`, offset))
		if err != nil {
			t.Fatal(err)
		}
		if len(result) > videomedia.MaxDetailsBytes {
			t.Fatalf("oversized page %d", len(result))
		}
		var got videoDetailsResult
		if err = json.Unmarshal([]byte(result), &got); err != nil {
			t.Fatal(err)
		}
		seen += len(got.Details.Items)
		for _, item := range got.Details.Items {
			if item.Truncated {
				t.Fatal("detail text irretrievably truncated")
			}
			seenBytes += len(item.Text)
		}
		if !got.Details.HasMore {
			break
		}
		if got.Details.NextOffset <= offset {
			t.Fatal("pagination stalled")
		}
		offset = got.Details.NextOffset
	}
	if seenBytes != wantBytes {
		t.Fatalf("lost detail bytes: got %d want %d in %d chunks", seenBytes, wantBytes, seen)
	}
}
