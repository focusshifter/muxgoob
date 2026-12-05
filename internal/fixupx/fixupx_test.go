package fixupx

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/tucnak/telebot"
)

const post = "https://fixupx.com/sugarbaget/status/2128807509976666114"
const video = "https://video.twimg.com/amplify_video/2128807488904368128/vid/avc1/576x948/rcvvb0Gcxa11Y4ln.mp4?tag=29"

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func fakeClient(body, typ string) *Client {
	return NewClient(WithTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{typ}}, Body: io.NopCloser(strings.NewReader(body)), ContentLength: -1, Request: r}, nil
	})))
}

func TestExtractLinks(t *testing.T) {
	link := "https://www.fixupx.com/Test/status/000123/video/1?s=20"
	text := "😀 before " + link
	m := &telebot.Message{Text: text, Entities: []telebot.MessageEntity{{Type: telebot.EntityURL, Offset: len(utf16.Encode([]rune("😀 before "))), Length: len(utf16.Encode([]rune(link)))}}, Caption: "caption", CaptionEntities: []telebot.MessageEntity{{Type: telebot.EntityTextLink, URL: post}, {Type: telebot.EntityTextLink, URL: post}, {Type: telebot.EntityURL, Offset: 999, Length: 1}, {Type: telebot.EntityURL, Offset: 1, Length: 999}}}
	got := ExtractLinks(m)
	if len(got) != 2 || got[0] != "https://fixupx.com/Test/status/000123" || got[1] != post {
		t.Fatalf("links: %#v", got)
	}
	if ExtractLinks(nil) != nil {
		t.Fatal("nil input")
	}
	// Isolate UTF-16 entity extraction from plain-text scanning by using a
	// punctuation suffix that must not become part of the entity URL.
	m = &telebot.Message{Text: "😀" + post + "suffix", Entities: []telebot.MessageEntity{{Type: telebot.EntityURL, Offset: 2, Length: len(post)}}}
	if got = ExtractLinks(m); len(got) != 1 || got[0] != post {
		t.Fatalf("UTF16 entity: %#v", got)
	}
	m.Entities[0].Offset = 1
	if got = ExtractLinks(m); len(got) != 0 {
		t.Fatalf("split surrogate accepted: %#v", got)
	}
}
func TestInvalidPosts(t *testing.T) {
	invalid := []string{"http://fixupx.com/a/status/123", "https://x.com/a/status/123", "https://fxtwitter.com/a/status/123", "https://fixupx.com.evil/a/status/123", "https://evilfixupx.com/a/status/123", "https://fixupx.com@evil/a/status/123", "https://u@fixupx.com/a/status/123", "https://fixupx.com:443/a/status/123", "https://fixupx.com:/a/status/123", "https://127.0.0.1/a/status/123", "https://2130706433/a/status/123", "https://0x7f000001/a/status/123", "https://fixupx.com./a/status/123", "https://fixupx.com/a/status/0", "https://fixupx.com/a/status/-123", "https://fixupx.com/a/status/1e3", "https://fixupx.com/a/status/123456789012345678901", "https://fixupx.com/a/status/%31", "https://fixupx.com/a/status/123/other", "https://fixupx.com/a/status/123/video/9", "https://fixupx.com/a/status/123/../456", "https://fixupx.com/a/status/123\\evil"}
	c := NewClient(WithTransport(roundTripFunc(func(*http.Request) (*http.Response, error) { t.Fatal("network on invalid URL"); return nil, nil })))
	for _, s := range invalid {
		t.Run(s, func(t *testing.T) {
			if _, e := canonicalPost(s); e == nil {
				t.Fatal("accepted")
			}
			if got := ExtractLinks(&telebot.Message{Text: s}); len(got) != 0 {
				t.Fatalf("extracted %#v", got)
			}
			if _, e := c.Fetch(context.Background(), s); e == nil {
				t.Fatal("fetch accepted")
			}
		})
	}
}
func TestFetchRealPreviewShape(t *testing.T) {
	wrapped := "https://api.fxtwitter.com/2/go?url=" + url.QueryEscape(video)
	page := `<!DOCTYPE html><html><head><title>Fallback</title><meta property="og:title" content="Sugar &amp; Baget"><meta property="og:description" content=""><meta name="twitter:description" content="do not replace explicit empty OG"><meta name="twitter:player:stream" content="` + wrapped + `"><meta property="og:video:secure_url" content="` + wrapped + `"></head></html>`
	c := fakeClient(page, "text/html; charset=utf-8")
	p, e := c.Fetch(context.Background(), post)
	if e != nil {
		t.Fatal(e)
	}
	if p.URL != post || p.Title != "Sugar & Baget" || p.Description != "" || p.VideoURL != video {
		t.Fatalf("preview: %#v", p)
	}
}
func TestHTMLLexing(t *testing.T) {
	page := `<!DOCTYPE html SYSTEM "http://127.0.0.1/secret"><!-- <meta property=og:title content=bad> --><script>"<meta property=og:title content=bad>"</script><style> <meta name=description content=bad></style><title>A &copy; &#x1f600;</title><META NAME='twitter:description' CONTENT='Hello &quot;world&quot; &amp; all'><meta property=og:video content='https://evil/a.mp4'><meta name=twitter:player:stream content='` + video + `'>`
	p, e := fakeClient(page, "text/html").Fetch(context.Background(), post)
	if e != nil {
		t.Fatal(e)
	}
	if p.Title != "A © 😀" || p.Description != `Hello "world" & all` || p.VideoURL != video {
		t.Fatalf("%#v", p)
	}
	p, e = fakeClient(`<meta property=og:title content="literal &amp;lt;">`, "text/html").Fetch(context.Background(), post)
	if e != nil || p.Title != "literal &lt;" {
		t.Fatalf("double decode: %#v %v", p, e)
	}
}
func TestMediaURLs(t *testing.T) {
	invalid := []string{"https://video.twimg.com.evil/a.mp4", "https://video.twimg.com:443/a.mp4", "https://user@video.twimg.com/a.mp4", "http://video.twimg.com/a.mp4", "https://127.0.0.1/a.mp4", "https://video.twimg.com/a.m3u8", "https://video.twimg.com/a%2Emp4", "https://video.twimg.com/a.mp4?url=http://127.0.0.1", "https://video.twimg.com/a.mp4?tag=1&tag=2", "https://video.twimg.com/a.mp4#fragment", "https://api.fxtwitter.com/2/go?url=" + url.QueryEscape("https://127.0.0.1/a.mp4"), "https://api.fxtwitter.com/2/go?url=" + url.QueryEscape(video) + "&other=1", "https://api.fxtwitter.com/2/go?url=" + url.QueryEscape("https://api.fxtwitter.com/2/go?url="+url.QueryEscape(video)), "https://api.fxtwitter.com/2/go?url=" + url.QueryEscape(url.QueryEscape(video))}
	for _, s := range invalid {
		if _, e := mediaURL(s); e == nil {
			t.Errorf("accepted %s", s)
		}
	}
}
func TestFetchBoundsAndErrorPrivacy(t *testing.T) {
	if _, e := fakeClient(strings.Repeat("x", int(MaxHTMLBytes)+1), "text/html").Fetch(context.Background(), post); e == nil {
		t.Fatal("oversize accepted")
	}
	if _, e := fakeClient("html", "image/jpeg").Fetch(context.Background(), post); e == nil {
		t.Fatal("type accepted")
	}
	c := NewClient(WithTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" || r.UserAgent() != UserAgent {
			t.Fatal("request shape")
		}
		return nil, errors.New("secret URL token")
	})))
	if _, e := c.Fetch(context.Background(), post); e == nil || strings.Contains(e.Error(), "secret") || strings.Contains(e.Error(), post) {
		t.Fatalf("privacy: %v", e)
	}
}
func TestRedirectDenied(t *testing.T) {
	for _, target := range []string{"http://127.0.0.1/", "https://evil.example/a", "https://video.twimg.com/a.mp4", post} {
		calls := 0
		c := NewClient(WithTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			return &http.Response{StatusCode: 302, Header: http.Header{"Location": []string{target}}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		})))
		if _, e := c.Fetch(context.Background(), post); e == nil || calls != 1 {
			t.Fatalf("redirect: calls %d error %v", calls, e)
		}
	}
}

type fakeResolver struct {
	ips   []netip.Addr
	calls int
}

func (r *fakeResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	r.calls++
	return r.ips, nil
}
func TestPublicIP(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "10.0.0.1", "172.16.0.1", "192.168.1.1", "169.254.169.254", "100.100.100.200", "192.0.2.1", "198.51.100.1", "203.0.113.1", "198.18.0.1", "0.0.0.0", "224.0.0.1", "240.0.0.1", "::1", "fc00::1", "fe80::1", "::ffff:127.0.0.1", "2001:db8::1", "2002:7f00:1::1", "64:ff9b::7f00:1"} {
		if publicIP(netip.MustParseAddr(s)) {
			t.Errorf("public: %s", s)
		}
	}
	for _, s := range []string{"1.1.1.1", "8.8.8.8", "2606:4700:4700::1111", "::ffff:8.8.8.8"} {
		if !publicIP(netip.MustParseAddr(s)) {
			t.Errorf("not public: %s", s)
		}
	}
}
func TestDialPinsAndRejectsMixedDNS(t *testing.T) {
	resolver := &fakeResolver{ips: []netip.Addr{netip.MustParseAddr("1.1.1.1")}}
	calls := 0
	c := NewClient(WithResolver(resolver), WithDialContext(func(_ context.Context, network, address string) (net.Conn, error) {
		calls++
		if address != "1.1.1.1:443" {
			t.Fatalf("not pinned: %s", address)
		}
		return nil, errors.New("test dial")
	}))
	c.safeDial(context.Background(), "tcp", "fixupx.com:443")
	if calls != 1 || resolver.calls != 1 {
		t.Fatal("lookup/dial count")
	}
	resolver.ips = append(resolver.ips, netip.MustParseAddr("127.0.0.1"))
	calls = 0
	if _, e := c.safeDial(context.Background(), "tcp", "fixupx.com:443"); e == nil || calls != 0 {
		t.Fatal("mixed DNS allowed")
	}
	for _, dst := range []string{"127.0.0.1:443", "video.twimg.com:80", "evil.example:443", "2130706433:443"} {
		if _, e := c.safeDial(context.Background(), "tcp", dst); e == nil {
			t.Fatalf("dial allowed %s", dst)
		}
	}
}
func TestInjectedLocalTLSServer(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "fixupx.com" || r.Method != "GET" {
			t.Error("wrong host/method")
		}
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `<meta property=og:title content=local>`)
	}))
	defer srv.Close()
	// Trusted transport injection permits local fixtures without adding any local
	// network exception to the production URL validator or safe dialer.
	base := srv.Client().Transport.(*http.Transport).Clone()
	base.TLSClientConfig.ServerName = "127.0.0.1"
	address := strings.TrimPrefix(srv.URL, "https://")
	base.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}
	c := NewClient(WithTransport(base))
	p, e := c.Fetch(context.Background(), post)
	if e != nil || p.Title != "local" {
		t.Fatalf("%#v %v", p, e)
	}
}
func mp4Bytes() []byte {
	b := make([]byte, 1024)
	binary.BigEndian.PutUint32(b, 24)
	copy(b[4:], "ftyp")
	copy(b[8:], "mp42")
	copy(b[16:], "mp42isom")
	return b
}
func TestDownloadAndHash(t *testing.T) {
	b := mp4Bytes()
	dir := t.TempDir()
	path, hash, e := fakeClient(string(b), "video/mp4").Download(context.Background(), video, dir, MaxVideoBytes)
	if e != nil {
		t.Fatal(e)
	}
	actual, e := os.ReadFile(path)
	if e != nil || !bytes.Equal(actual, b) {
		t.Fatal("wrong bytes")
	}
	sum := sha256.Sum256(b)
	if hash != hex.EncodeToString(sum[:]) {
		t.Fatal("wrong hash")
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0600 {
		t.Fatal("permissions")
	}
}
func TestDownloadFailures(t *testing.T) {
	for _, tc := range []struct {
		name, body, typ string
		limit           int64
	}{{"oversize", string(mp4Bytes()), "video/mp4", 600}, {"tiny", string(mp4Bytes()), "video/mp4", 10}, {"fake", "<html>not mp4</html>", "video/mp4", 999}, {"mime", string(mp4Bytes()), "text/html", 999}} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			p, h, e := fakeClient(tc.body, tc.typ).Download(context.Background(), video, dir, tc.limit)
			if e == nil || p != "" || h != "" {
				t.Fatal("accepted")
			}
			entries, _ := os.ReadDir(dir)
			if len(entries) != 0 {
				t.Fatal("partial file retained")
			}
		})
	}
	c := NewClient(WithTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) { <-r.Context().Done(); return nil, r.Context().Err() })))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if _, _, e := c.Download(ctx, video, t.TempDir(), MaxVideoBytes); !errors.Is(e, context.DeadlineExceeded) {
		t.Fatalf("cancellation: %v", e)
	}
}

// Explicit opt-in, read-only, bounded real HTML fetch; never downloads media.
func TestLivePreview(t *testing.T) {
	if os.Getenv("FIXUPX_LIVE_TEST") != "1" {
		t.Skip("set FIXUPX_LIVE_TEST=1 for bounded live HTML fetch")
	}
	p, e := Fetch(context.Background(), post)
	if e != nil {
		t.Fatal(e)
	}
	t.Logf("title=%q description=%q video_url=%q", p.Title, p.Description, p.VideoURL)
	if p.URL != post || p.VideoURL == "" {
		t.Fatalf("incomplete live preview %#v", p)
	}
}
