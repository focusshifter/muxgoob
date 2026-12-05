package cron

import (
	"context"
	"github.com/focusshifter/muxgoob/registry"
	"testing"
)

func TestWhitelistBlocksScheduledTargetBeforeDispatch(t *testing.T) {
	var checks int
	defer registry.SetChatAccessForTest(func(_ context.Context, id int64) bool {
		checks++
		if id != -20 {
			t.Fatalf("wrong target %d", id)
		}
		return false
	})()
	dispatchScheduledCommand(cronJob{ChatID: -20, Command: "Губи, ответь"})
	if checks != 1 {
		t.Fatalf("checks=%d", checks)
	}
}
