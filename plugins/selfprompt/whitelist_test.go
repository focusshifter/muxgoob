package selfprompt

import (
	"context"
	"github.com/focusshifter/muxgoob/registry"
	"testing"
)

func TestWhitelistBlocksDirectSelfPromptBeforeDatabaseAndModel(t *testing.T) {
	defer registry.SetChatAccessForTest(func(context.Context, int64) bool { return false })()
	p := &SelfPromptPlugin{}
	p.updatePrompt(-20)
	p.bootstrapChat(-20, 20)
	p.updatePromptFromMessages(-20, nil)
	p.updatePersonFacts(-20, nil, "")
	if got := p.generateNewPrompt(-20, "history", "original"); got != "original" {
		t.Fatal(got)
	}
	if got := consolidateChatPrompt(-20, "original"); got != "original" {
		t.Fatal(got)
	}
	if got := consolidatePersonFacts(-20, "person", "original"); got != "original" {
		t.Fatal(got)
	}
}
