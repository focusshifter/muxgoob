package twitchstreams

import (
	"context"
	"github.com/focusshifter/muxgoob/registry"
	"testing"
	"time"
)

func TestWhitelistBlocksPollingForDisallowedTargets(t *testing.T) {
	defer registry.SetChatAccessForTest(func(context.Context, int64) bool { return false })()
	old := registry.Config
	defer func() { registry.Config = old }()
	registry.Config.TwitchStreams = []registry.TwitchStreamConfig{{ChatID: -20, TwitchUsernames: []string{"someone"}}}
	// Nil Twitch client would panic if any remote polling occurred.
	checkStreams(time.Now())
}
