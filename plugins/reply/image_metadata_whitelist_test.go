package reply

import (
	"context"
	"errors"
	"github.com/focusshifter/muxgoob/registry"
	"github.com/tucnak/telebot"
	"testing"
)

func TestWhitelistBlocksPhotoMetadataBeforeDownloadAndModel(t *testing.T) {
	defer registry.SetChatAccessForTest(func(context.Context, int64) bool { return false })()
	old := describeImageForMetadata
	defer func() { describeImageForMetadata = old }()
	describeImageForMetadata = func(*telebot.Message, *ResolvedImageTarget) (ImageMetadataDescription, error) {
		t.Fatal("blocked metadata model called")
		return ImageMetadataDescription{}, nil
	}
	m := &telebot.Message{ID: 1, Chat: &telebot.Chat{ID: -20}, Photo: &telebot.Photo{File: telebot.File{FileID: "fake"}}}
	maybeQueueImageMetadata(m)
	if err := describeAndStoreImageMetadata(m); !errors.Is(err, registry.ErrChatNotAllowed) {
		t.Fatal(err)
	}
	if _, err := realDescribeImageForMetadata(m, &ResolvedImageTarget{FileID: "fake"}); !errors.Is(err, registry.ErrChatNotAllowed) {
		t.Fatal(err)
	}
}
