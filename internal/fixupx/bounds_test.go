package fixupx

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"testing"
	"time"
)

type zeroReader struct{ read int64 }

func (z *zeroReader) Read(p []byte) (int, error) {
	clear(p)
	z.read += int64(len(p))
	return len(p), nil
}

type contextReader struct {
	ctx    context.Context
	prefix *bytes.Reader
}

func (r *contextReader) Read(p []byte) (int, error) {
	if r.prefix.Len() > 0 {
		return r.prefix.Read(p)
	}
	<-r.ctx.Done()
	return 0, r.ctx.Err()
}
func (*contextReader) Close() error { return nil }
func TestHardVideoCapStreaming(t *testing.T) {
	zeros := &zeroReader{}
	c := NewClient(WithTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"video/mp4"}}, Body: io.NopCloser(io.MultiReader(bytes.NewReader(mp4Bytes()), zeros)), ContentLength: -1, Request: r}, nil
	})))
	dir := t.TempDir()
	p, h, e := c.Download(context.Background(), video, dir, MaxVideoBytes+12345)
	if e == nil || p != "" || h != "" {
		t.Fatal("hard cap not enforced")
	}
	if zeros.read+int64(len(mp4Bytes())) != MaxVideoBytes+1 {
		t.Fatalf("wrong read bound: %d", zeros.read)
	}
	files, _ := os.ReadDir(dir)
	if len(files) != 0 {
		t.Fatal("oversize partial file left behind")
	}
}
func TestCancellationDuringBodies(t *testing.T) {
	for _, download := range []bool{false, true} {
		typ := "text/html"
		prefix := []byte("<html>")
		if download {
			typ = "video/mp4"
			prefix = mp4Bytes()
		}
		c := NewClient(WithTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{typ}}, Body: &contextReader{ctx: r.Context(), prefix: bytes.NewReader(prefix)}, ContentLength: -1, Request: r}, nil
		})))
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		var e error
		dir := t.TempDir()
		if download {
			_, _, e = c.Download(ctx, video, dir, MaxVideoBytes)
		} else {
			_, e = c.Fetch(ctx, post)
		}
		cancel()
		if !errors.Is(e, context.DeadlineExceeded) {
			t.Fatalf("body cancellation download=%v: %v", download, e)
		}
		files, _ := os.ReadDir(dir)
		if len(files) != 0 {
			t.Fatal("cancelled partial file left behind")
		}
	}
}
func TestDownloadRejectsInvalidBeforeTransport(t *testing.T) {
	c := NewClient(WithTransport(roundTripFunc(func(*http.Request) (*http.Response, error) { t.Fatal("unexpected request"); return nil, nil })))
	for _, s := range []string{post, "http://video.twimg.com/a.mp4", "https://video.twimg.com:443/a.mp4", "https://api.fxtwitter.com/2/go?url=x", "https://127.0.0.1/a.mp4"} {
		if _, _, e := c.Download(context.Background(), s, t.TempDir(), 100); e == nil {
			t.Fatalf("invalid download accepted: %s", s)
		}
	}
}
func TestDeclaredContentLengthCap(t *testing.T) {
	c := NewClient(WithTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"video/mp4"}}, Body: io.NopCloser(bytes.NewReader(mp4Bytes())), ContentLength: MaxVideoBytes + 1, Request: r}, nil
	})))
	if _, _, e := c.Download(context.Background(), video, t.TempDir(), 0); e == nil {
		t.Fatal("declared oversized download accepted")
	}
}
func TestManyRawTextTags(t *testing.T) {
	page := bytes.Repeat([]byte("<SCRIPT>İ &copy;</SCRIPT>"), 10000)
	page = append(page, []byte(`<meta name=description content="complete">`)...)
	p, e := fakeClient(string(page), "text/html").Fetch(context.Background(), post)
	if e != nil || p.Description != "complete" {
		t.Fatalf("large repeated tags: %#v %v", p, e)
	}
}
