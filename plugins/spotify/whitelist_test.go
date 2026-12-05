package spotify

import (
	"context"
	"errors"
	"github.com/focusshifter/muxgoob/registry"
	"github.com/tucnak/telebot"
	"testing"
)

func TestWhitelistBlocksSpotifyBeforeResearchAndModel(t *testing.T) {
	defer registry.SetChatAccessForTest(func(context.Context, int64) bool { return false })()
	id := int64(-20)
	// Empty dependencies would panic if research/generation were reached.
	_, _, _, err := generateSpotifyReviewWithDeps(context.Background(), &id, "album", "a", "t", "y", nil, spotifyReviewEnsembleOptions{}, spotifyReviewDependencies{})
	if !errors.Is(err, registry.ErrChatNotAllowed) {
		t.Fatal(err)
	}
	if _, err := regenerateReviewForType(id, "album", "id"); !errors.Is(err, registry.ErrChatNotAllowed) {
		t.Fatal(err)
	}
	if got := generateAndPublishReview(id, "album", "id", "a", "t", "y", nil); got != "" {
		t.Fatal(got)
	}
	p := &SpotifyPlugin{}
	m := &telebot.Message{Chat: &telebot.Chat{ID: id}, Text: "https://open.spotify.com/album/123"}
	p.Process(m)
	p.processAlbum(m, "id")
	p.processTrack(m, "id")
}
