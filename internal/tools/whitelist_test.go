package tools

import (
	"context"
	"errors"
	"github.com/focusshifter/muxgoob/registry"
	"testing"
)

func TestWhitelistBlocksImageGenerationBeforeStartAndModel(t *testing.T) {
	defer registry.SetChatAccessForTest(func(context.Context, int64) bool { return false })()
	stub := &imageGeneratorStub{}
	tool := &GenerateImageTool{chatID: -20, generator: stub, onStart: func() { t.Fatal("blocked image started") }}
	if _, err := tool.Execute(context.Background(), `{"prompt":"cat"}`); !errors.Is(err, registry.ErrChatNotAllowed) {
		t.Fatal(err)
	}
	if len(stub.requests) != 0 {
		t.Fatal("blocked image generation requested")
	}
	if _, err := aiTopicMatcher(context.Background(), -20, nil, "topic"); !errors.Is(err, registry.ErrChatNotAllowed) {
		t.Fatal(err)
	}
}
