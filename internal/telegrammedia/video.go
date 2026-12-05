// Package telegrammedia resolves Telegram's video-like payloads without changing messages.
package telegrammedia

import "github.com/tucnak/telebot"

// Video returns a canonical video view. Video notes remain a separate media type;
// only MPEG-4 animations/documents are supported by the video pipeline.
func Video(m *telebot.Message) *telebot.Video {
	switch source := VideoSource(m).(type) {
	case *telebot.Video:
		return source
	case *telebot.Animation:
		return &telebot.Video{File: source.File, Width: source.Width, Height: source.Height, Duration: source.Duration, MIME: source.MIME, Thumbnail: source.Thumbnail, Caption: m.Caption}
	case *telebot.Document:
		return &telebot.Video{File: source.File, MIME: source.MIME, Thumbnail: source.Thumbnail, Caption: m.Caption}
	default:
		return nil
	}
}

// VideoSource returns the original typed payload for lossless typed JSON storage.
// Selection order matches Video: ordinary video, native MP4 animation, MP4 document.
func VideoSource(m *telebot.Message) any {
	if m == nil {
		return nil
	}
	if m.Video != nil {
		return m.Video
	}
	if m.Animation != nil {
		if m.Animation.MIME == "video/mp4" {
			return m.Animation
		}
		return nil
	}
	if m.Document != nil && m.Document.MIME == "video/mp4" {
		return m.Document
	}
	return nil
}
