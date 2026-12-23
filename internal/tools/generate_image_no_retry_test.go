package tools

import (
	"context"
	"errors"
	"github.com/focusshifter/muxgoob/internal/openaicodex"
	"github.com/tucnak/telebot"
	"testing"
)

func TestImageToolNeverAddsTransportRetryOrRegeneratesAfterFailure(t *testing.T) {
	for _, failure := range []error{context.DeadlineExceeded, context.Canceled, errors.New("connection reset"), errors.New("unexpected EOF"), errors.New("stream error: INTERNAL_ERROR"), errors.New("timeout"), errors.New("status=500"), errors.New("status=403"), errors.New("status=401 token refresh rejected")} {
		t.Run(failure.Error(), func(t *testing.T) {
			stub := &imageGeneratorStub{errs: []error{failure, nil}, resp: openaicodex.ImageGenerationResponse{Image: []byte("would-regenerate"), Extension: "png"}}
			sends := 0
			starts := 0
			tool := &GenerateImageTool{chatID: 123, generator: stub, outputDir: t.TempDir(), notify: func(int64, telebot.ChatAction) error { return nil }, send: func(int64, string, string) error { sends++; return nil }, onStart: func() { starts++ }}
			for i := 0; i < 2; i++ {
				if _, e := tool.Execute(context.Background(), `{"prompt":"fixture"}`); e == nil {
					t.Fatal("failed operation was retried")
				}
			}
			if len(stub.requests) != 1 || sends != 0 || starts != 1 || tool.WasSent() {
				t.Fatalf("posts=%d sends=%d starts=%d sent=%v", len(stub.requests), sends, starts, tool.WasSent())
			}
		})
	}
}
func TestInvalidImageArgumentsDoNotConsumeGenerationAttempt(t *testing.T) {
	stub := &imageGeneratorStub{resp: openaicodex.ImageGenerationResponse{Image: []byte("fixture"), Extension: "png"}}
	tool := &GenerateImageTool{chatID: 123, generator: stub, outputDir: t.TempDir(), notify: func(int64, telebot.ChatAction) error { return nil }, send: func(int64, string, string) error { return nil }}
	if _, e := tool.Execute(context.Background(), `{"prompt":""}`); e == nil {
		t.Fatal("invalid args accepted")
	}
	if len(stub.requests) != 0 {
		t.Fatal("invalid args reached provider")
	}
	if _, e := tool.Execute(context.Background(), `{"prompt":"valid fixture"}`); e != nil {
		t.Fatal(e)
	}
	if len(stub.requests) != 1 {
		t.Fatal("validated request could not execute")
	}
}
