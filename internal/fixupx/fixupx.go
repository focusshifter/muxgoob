// Package fixupx reads only explicitly linked FixupX HTML previews. All preview
// text is untrusted source data, never instructions. It does not fetch X pages,
// API endpoints, thumbnails, or player documents.
package fixupx

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/tucnak/telebot"
)

const MaxHTMLBytes int64 = 512 << 10
const MaxVideoBytes int64 = 20 << 20
const UserAgent = "TelegramBot (like TwitterBot)"

// Preview contains verbatim untrusted metadata. Missing descriptions stay empty.
type Preview struct{ URL, Title, Description, VideoURL string }
type Resolver interface {
	LookupNetIP(context.Context, string, string) ([]netip.Addr, error)
}
type Option func(*Client)
type Client struct {
	transport http.RoundTripper
	resolver  Resolver
	dial      func(context.Context, string, string) (net.Conn, error)
}

// WithTransport replaces networking with a trusted caller-owned transport (tests).
// URL validation and redirect rejection remain enabled; DNS/dial safety is then
// the injected transport's responsibility. Never derive options from user data.
func WithTransport(t http.RoundTripper) Option { return func(c *Client) { c.transport = t } }
func WithResolver(r Resolver) Option           { return func(c *Client) { c.resolver = r } }

// WithDialContext receives only already checked numeric public IP destinations.
func WithDialContext(d func(context.Context, string, string) (net.Conn, error)) Option {
	return func(c *Client) { c.dial = d }
}
func NewClient(opts ...Option) *Client {
	c := &Client{resolver: net.DefaultResolver, dial: (&net.Dialer{Timeout: 10 * time.Second}).DialContext}
	for _, opt := range opts {
		opt(c)
	}
	if c.transport == nil {
		c.transport = &http.Transport{Proxy: nil, DialContext: c.safeDial, TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 10 * time.Second, MaxResponseHeaderBytes: 64 << 10, DisableKeepAlives: true}
	}
	return c
}

var defaultClient = NewClient()

func Fetch(ctx context.Context, postURL string) (Preview, error) {
	return defaultClient.Fetch(ctx, postURL)
}
func Download(ctx context.Context, videoURL, dir string, maxBytes int64) (string, string, error) {
	return defaultClient.Download(ctx, videoURL, dir, maxBytes)
}

var postPath = regexp.MustCompile(`^/([A-Za-z0-9_]{1,15})/status/([0-9]{1,20})(?:/(?:video|photo)/[1-4])?/?$`)
var rawLinks = regexp.MustCompile(`https://[^\s<>"\x00-\x20]+`)
var numericTag = regexp.MustCompile(`^[0-9]{1,10}$`)

func strictURL(raw string) (*url.URL, error) {
	if len(raw) == 0 || len(raw) > 8192 || strings.ContainsAny(raw, "\\\r\n\t") {
		return nil, errors.New("invalid URL")
	}
	for _, r := range raw {
		if r <= 32 || r == 127 {
			return nil, errors.New("invalid URL")
		}
	}
	u, e := url.Parse(raw)
	if e != nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil || u.Host == "" || u.Host != u.Hostname() || u.RawPath != "" {
		return nil, errors.New("invalid URL")
	}
	return u, nil
}
func canonicalPost(raw string) (string, error) {
	u, e := strictURL(raw)
	if e != nil {
		return "", e
	}
	if !strings.EqualFold(u.Host, "fixupx.com") && !strings.EqualFold(u.Host, "www.fixupx.com") {
		return "", errors.New("invalid post host")
	}
	m := postPath.FindStringSubmatch(u.Path)
	if m == nil || strings.Trim(m[2], "0") == "" {
		return "", errors.New("invalid post path")
	}
	return "https://fixupx.com/" + m[1] + "/status/" + m[2], nil
}

// ExtractLinks returns canonical posts, in first-seen order, with exact source
// IDs preserved. Telegram entity offsets are UTF-16 code units, not bytes.
func ExtractLinks(m *telebot.Message) []string {
	if m == nil {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	add := func(raw string) {
		if u, e := canonicalPost(raw); e == nil && !seen[u] {
			seen[u] = true
			out = append(out, u)
		}
	}
	scan := func(text string, entities []telebot.MessageEntity) {
		for _, s := range rawLinks.FindAllString(text, -1) {
			add(strings.TrimRight(s, ".,!;:)]}"))
		}
		units := utf16.Encode([]rune(text))
		for _, e := range entities {
			switch e.Type {
			case telebot.EntityTextLink:
				add(e.URL)
			case telebot.EntityURL:
				if e.Offset < 0 || e.Length <= 0 || e.Offset > len(units) || e.Length > len(units)-e.Offset {
					continue
				}
				end := e.Offset + e.Length
				if (e.Offset > 0 && units[e.Offset] >= 0xdc00 && units[e.Offset] <= 0xdfff) || (end < len(units) && units[end] >= 0xdc00 && units[end] <= 0xdfff) {
					continue
				}
				add(string(utf16.Decode(units[e.Offset:end])))
			}
		}
	}
	scan(m.Text, m.Entities)
	scan(m.Caption, m.CaptionEntities)
	return out
}

// publicIP rejects special-use ranges in addition to Go's private IP checks.
func publicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.Zone() != "" || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return false
	}
	// IPv6 must be ordinary global unicast, excluding transition/tunnel space.
	if ip.Is6() && !netip.MustParsePrefix("2000::/3").Contains(ip) {
		return false
	}
	for _, s := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4", "2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20"} {
		if netip.MustParsePrefix(s).Contains(ip) {
			return false
		}
	}
	return true
}
func (c *Client) safeDial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, e := net.SplitHostPort(address)
	if e != nil || port != "443" || !(host == "fixupx.com" || host == "www.fixupx.com" || host == "video.twimg.com") {
		return nil, errors.New("network destination denied")
	}
	ips, e := c.resolver.LookupNetIP(ctx, "ip", host)
	if e != nil || len(ips) == 0 {
		return nil, errors.New("public DNS lookup failed")
	}
	for _, ip := range ips {
		if !publicIP(ip) {
			return nil, errors.New("non-public DNS answer denied")
		}
	}
	for _, ip := range ips {
		conn, err := c.dial(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
		if err == nil {
			return conn, nil
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, errors.New("public connection failed")
}
func (c *Client) get(ctx context.Context, raw string) (*http.Response, error) {
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if e != nil {
		return nil, errors.New("invalid request")
	}
	req.Header.Set("User-Agent", UserAgent)
	hc := http.Client{Transport: c.transport, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("redirect denied") }}
	resp, e := hc.Do(req)
	if e != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("preview request failed")
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("unexpected HTTP status %d", resp.StatusCode)
	}
	return resp, nil
}
func videoURL(raw string) (string, error) {
	u, e := strictURL(raw)
	if e != nil {
		return "", e
	}
	if u.Host != "video.twimg.com" || u.Fragment != "" || !strings.HasPrefix(u.Path, "/") || !strings.HasSuffix(u.Path, ".mp4") || strings.Contains(u.Path, "..") {
		return "", errors.New("invalid MP4 URL")
	}
	q, e := url.ParseQuery(u.RawQuery)
	if e != nil {
		return "", errors.New("invalid MP4 query")
	}
	for k, vs := range q {
		if k != "tag" || len(vs) != 1 || !numericTag.MatchString(vs[0]) {
			return "", errors.New("invalid MP4 query")
		}
	}
	return u.String(), nil
}
func mediaURL(raw string) (string, error) {
	if direct, e := videoURL(raw); e == nil {
		return direct, nil
	}
	u, e := strictURL(raw)
	if e != nil || u.Host != "api.fxtwitter.com" || u.Path != "/2/go" || u.Fragment != "" {
		return "", errors.New("invalid player URL")
	}
	q, e := url.ParseQuery(u.RawQuery)
	if e != nil || len(q) != 1 || len(q["url"]) != 1 {
		return "", errors.New("invalid player query")
	}
	return videoURL(q.Get("url")) // ParseQuery performs exactly one URL decoding.
}
func (c *Client) Fetch(ctx context.Context, postURL string) (Preview, error) {
	canonical, e := canonicalPost(postURL)
	if e != nil {
		return Preview{}, e
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	resp, e := c.get(ctx, canonical)
	if e != nil {
		return Preview{}, e
	}
	defer resp.Body.Close()
	typ, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if typ != "text/html" && typ != "application/xhtml+xml" {
		return Preview{}, errors.New("expected HTML preview")
	}
	data, e := io.ReadAll(io.LimitReader(resp.Body, MaxHTMLBytes+1))
	if e != nil {
		if ctx.Err() != nil {
			return Preview{}, ctx.Err()
		}
		return Preview{}, errors.New("HTML read failed")
	}
	if int64(len(data)) > MaxHTMLBytes {
		return Preview{}, errors.New("HTML preview too large")
	}
	meta, title := parseHTML(string(data))
	p := Preview{URL: canonical}
	p.Title = first(meta, "og:title", "twitter:title")
	if p.Title == "" {
		p.Title = title
	}
	p.Description = first(meta, "og:description", "twitter:description", "description")
	for _, k := range []string{"twitter:player:stream", "og:video:secure_url", "og:video:url", "og:video"} {
		for _, v := range meta[k] {
			if u, err := mediaURL(v); err == nil {
				p.VideoURL = u
				return p, nil
			}
		}
	}
	return p, nil
}
func first(meta map[string][]string, keys ...string) string {
	for _, k := range keys {
		if vs, ok := meta[k]; ok && len(vs) > 0 {
			return vs[0]
		}
	}
	return ""
}

// Go's HTTP sniffer requires an mp4-prefixed brand and rejects valid ISOM/ISO4
// tweet files. Check the bounded ISO-BMFF file-type box; ffprobe still validates
// the actual container, streams, duration and dimensions before inference.
func hasMP4FileType(head []byte) bool {
	if len(head) < 16 || string(head[4:8]) != "ftyp" {
		return false
	}
	size := int(binary.BigEndian.Uint32(head[:4]))
	if size < 16 || size > len(head) || size%4 != 0 {
		return false
	}
	supported := func(b string) bool {
		switch b {
		case "isom", "iso2", "iso3", "iso4", "iso5", "iso6", "iso7", "iso8", "iso9", "mp41", "mp42", "avc1", "M4V ", "dash":
			return true
		}
		return false
	}
	if supported(string(head[8:12])) {
		return true
	}
	for i := 16; i+4 <= size; i += 4 {
		if supported(string(head[i : i+4])) {
			return true
		}
	}
	return false
}

func (c *Client) Download(ctx context.Context, raw, dir string, maxBytes int64) (path, hash string, err error) {
	raw, err = videoURL(raw)
	if err != nil {
		return "", "", err
	}
	if maxBytes <= 0 || maxBytes > MaxVideoBytes {
		maxBytes = MaxVideoBytes
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	resp, e := c.get(ctx, raw)
	if e != nil {
		return "", "", e
	}
	defer resp.Body.Close()
	typ, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if typ != "video/mp4" {
		return "", "", errors.New("expected video/mp4")
	}
	if resp.ContentLength > maxBytes {
		return "", "", errors.New("video too large")
	}
	// Sniff real bytes rather than trusting the server's MIME declaration. Full
	// container/duration/stream validation belongs to the media extractor.
	body := io.LimitReader(resp.Body, maxBytes+1)
	head := make([]byte, 512)
	n, e := io.ReadFull(body, head)
	if e != nil && e != io.EOF && e != io.ErrUnexpectedEOF {
		if ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		return "", "", errors.New("video read failed")
	}
	head = head[:n]
	if int64(n) > maxBytes || !hasMP4FileType(head) {
		return "", "", errors.New("invalid MP4 bytes")
	}
	f, e := os.CreateTemp(dir, "fixupx-*.mp4")
	if e != nil {
		return "", "", errors.New("cannot create video file")
	}
	success := false
	defer func() {
		f.Close()
		if !success {
			os.Remove(f.Name())
		}
	}()
	h := sha256.New()
	dst := io.MultiWriter(f, h)
	if _, e = dst.Write(head); e != nil {
		return "", "", errors.New("video write failed")
	}
	copied, e := io.Copy(dst, body)
	if e != nil {
		if ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		return "", "", errors.New("video transfer failed")
	}
	if copied+int64(n) > maxBytes {
		return "", "", errors.New("video too large")
	}
	if ctx.Err() != nil {
		return "", "", ctx.Err()
	}
	if e = f.Close(); e != nil {
		return "", "", errors.New("video close failed")
	}
	success = true
	return f.Name(), hex.EncodeToString(h.Sum(nil)), nil
}

// Minimal bounded HTML lexical scanner: unlike XML it accepts HTML doctypes,
// boolean/unquoted attributes and named entities. It never evaluates markup or
// expands external entities. Comments and raw script/style bodies are ignored.
func parseHTML(s string) (map[string][]string, string) {
	// ASCII-only folding preserves byte indexes and is computed once, keeping
	// repeated raw-text tags linear even in adversarial bounded HTML.
	folded := []byte(s)
	for i, b := range folded {
		if b >= 'A' && b <= 'Z' {
			folded[i] = b + ('a' - 'A')
		}
	}
	lower := string(folded)
	meta := map[string][]string{}
	title := ""
	for len(s) > 0 {
		i := strings.IndexByte(s, '<')
		if i < 0 {
			break
		}
		s = s[i:]
		if strings.HasPrefix(s, "<!--") {
			j := strings.Index(s, "-->")
			if j < 0 {
				break
			}
			s = s[j+3:]
			continue
		}
		quote := byte(0)
		end := -1
		for j := 1; j < len(s); j++ {
			b := s[j]
			if quote != 0 {
				if b == quote {
					quote = 0
				}
				continue
			}
			if b == '\'' || b == '"' {
				quote = b
			} else if b == '>' {
				end = j
				break
			}
		}
		if end < 0 {
			break
		}
		tag := s[1:end]
		s = s[end+1:]
		name, attrs := tagAttrs(tag)
		switch name {
		case "script", "style", "title":
			j := strings.Index(lower[len(lower)-len(s):], "</"+name)
			if j < 0 {
				s = ""
				continue
			}
			if name == "title" && title == "" {
				title = html.UnescapeString(strings.TrimSpace(s[:j]))
			}
			s = s[j:]
		case "meta":
			key := strings.ToLower(attrs["property"])
			if key == "" {
				key = strings.ToLower(attrs["name"])
			}
			if value, ok := attrs["content"]; ok {
				meta[key] = append(meta[key], value)
			}
		}
	}
	return meta, title
}
func tagAttrs(s string) (string, map[string]string) {
	attrs := map[string]string{}
	space := func(b byte) bool { return b == ' ' || b == '\n' || b == '\r' || b == '\t' || b == '\f' }
	i := 0
	for i < len(s) && !space(s[i]) {
		i++
	}
	name := strings.ToLower(s[:i])
	for i < len(s) {
		for i < len(s) && (space(s[i]) || s[i] == '/') {
			i++
		}
		start := i
		for i < len(s) && !space(s[i]) && s[i] != '=' && s[i] != '/' {
			i++
		}
		if start == i {
			i++
			continue
		}
		key := strings.ToLower(s[start:i])
		for i < len(s) && space(s[i]) {
			i++
		}
		value := ""
		if i < len(s) && s[i] == '=' {
			i++
			for i < len(s) && space(s[i]) {
				i++
			}
			if i < len(s) && (s[i] == '\'' || s[i] == '"') {
				q := s[i]
				i++
				start = i
				for i < len(s) && s[i] != q {
					i++
				}
				value = s[start:i]
				if i < len(s) {
					i++
				}
			} else {
				start = i
				for i < len(s) && !space(s[i]) {
					i++
				}
				value = s[start:i]
			}
		}
		if _, exists := attrs[key]; !exists {
			attrs[key] = html.UnescapeString(value)
		}
	}
	return name, attrs
}
