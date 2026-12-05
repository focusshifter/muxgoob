package fixupx

import (
	"context"
	"encoding/hex"
	"testing"
)

func TestDownloadAcceptsActualTweetISOMISO4Header(t *testing.T) {
	// Exact leading ISO-BMFF boxes from the user's public 586100-byte MP4,
	// independently accepted by ffprobe (video + audio, 11-second duration).
	head, e := hex.DecodeString("000000186674797069736f6d0000000169736f6d69736f3400002a836d6f6f76")
	if e != nil {
		t.Fatal(e)
	}
	body := make([]byte, 1024)
	copy(body, head)
	if _, _, e = fakeClient(string(body), "video/mp4").Download(context.Background(), video, t.TempDir(), MaxVideoBytes); e != nil {
		t.Fatal("valid ISOM/ISO4 media rejected", e)
	}
}
