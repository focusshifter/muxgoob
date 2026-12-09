package reply

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"

	"github.com/focusshifter/muxgoob/internal/imagegeneration"
	"github.com/focusshifter/muxgoob/registry"
)

func TestGenerationDetailsPagesAreLosslessAndEnvelopeBounded(t *testing.T) {
	r := &imagegeneration.Record{ChatID: 11, SourceMessageID: 4, Prompt: strings.Repeat("89 400 ₽ ☃ <&> \x00\n", 1600), RevisedPrompt: strings.Repeat("уточнённый замысел\n", 900), Model: strings.Repeat("x", 600)}
	tool := NewImageGenerationDetailsTool(11, false)
	tool.resolve = func(_ context.Context, _ *sql.DB, c int64, m int) (*imagegeneration.Record, error) {
		if c != 11 || m != 7 {
			t.Fatal("scope changed", c, m)
		}
		return r, nil
	}
	for _, section := range []string{"prompt", "revised_prompt"} {
		var got strings.Builder
		offset := 0
		for page := 0; page < 100; page++ {
			args, _ := json.Marshal(imageGenerationDetailsArgs{MessageID: 7, Section: section, Offset: offset, Limit: 4000})
			s, e := tool.Execute(context.Background(), string(args))
			if e != nil {
				t.Fatal(e)
			}
			if len(s) > generationDetailsBudget {
				t.Fatal("envelope too large", len(s))
			}
			var out imageGenerationDetailsResult
			if e = json.Unmarshal([]byte(s), &out); e != nil {
				t.Fatal(e)
			}
			if out.Offset != offset || out.MessageID != 7 || out.Status != "stored" {
				t.Fatal("bad page", out)
			}
			got.WriteString(out.Text)
			if !out.HasMore {
				break
			}
			if out.NextOffset <= offset {
				t.Fatal("cursor did not advance")
			}
			offset = out.NextOffset
			if page == 99 {
				t.Fatal("pagination did not terminate")
			}
		}
		want := r.Prompt
		if section == "revised_prompt" {
			want = r.RevisedPrompt
		}
		if got.String() != want {
			t.Fatal("generation prompt lost text", section)
		}
	}
}
func TestGenerationDetailsRejectsForeignOverridesAndInvalidBounds(t *testing.T) {
	tool := NewImageGenerationDetailsTool(11, false)
	calls := 0
	tool.resolve = func(context.Context, *sql.DB, int64, int) (*imagegeneration.Record, error) {
		calls++
		return &imagegeneration.Record{ChatID: 11, Prompt: "x"}, nil
	}
	for _, s := range []string{`{"message_id":7,"chat_id":12}`, `{"message_id":7,"path":"/secret"}`, `{"message_id":0}`, `{"message_id":7,"offset":-1}`, `{"message_id":7,"limit":0}`, `{"message_id":7,"limit":4001}`, `{"message_id":7,"section":"all"}`, `{"message_id":7} {}`} {
		if _, e := tool.Execute(context.Background(), s); e == nil {
			t.Fatal("accepted invalid args", s)
		}
	}
	if calls != 0 {
		t.Fatal("invalid args reached lookup", calls)
	}
	tool.resolve = func(context.Context, *sql.DB, int64, int) (*imagegeneration.Record, error) {
		return &imagegeneration.Record{ChatID: 12, Prompt: "foreign"}, nil
	}
	if _, e := tool.Execute(context.Background(), `{"message_id":7}`); e == nil {
		t.Fatal("foreign record exposed")
	}
}
func TestGenerationDetailsAbsentIsExplicitAndAdmissionChecked(t *testing.T) {
	tool := NewImageGenerationDetailsTool(11, true)
	calls := 0
	tool.resolve = func(context.Context, *sql.DB, int64, int) (*imagegeneration.Record, error) { calls++; return nil, nil }
	restore := registry.SetChatAccessForTest(func(context.Context, int64) bool { return false })
	defer restore()
	if _, e := tool.Execute(context.Background(), `{"message_id":7}`); e == nil || calls != 0 {
		t.Fatal("denied target queried")
	}
	tool.checkAdmission = false
	s, e := tool.Execute(context.Background(), `{"message_id":7}`)
	if e != nil {
		t.Fatal(e)
	}
	var out imageGenerationDetailsResult
	if e = json.Unmarshal([]byte(s), &out); e != nil || out.Status != "not_available" || out.Text != "" {
		t.Fatal("invented history", s, e)
	}
	if calls != 1 {
		t.Fatal(calls)
	}
}
