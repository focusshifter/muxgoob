package openaicodex

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	openai "github.com/sashabaranov/go-openai"
)

// WebCitation is source metadata supplied by native search, never extracted from
// model prose, JSON, or function arguments. URLs retain their exact wire spelling.
type WebCitation struct {
	URL   string
	Title string
}

type citationContextKey struct{}

// CreateCitedChatCompletion explicitly requests native source metadata. Capture
// belongs to this call alone; fallback cannot establish native provenance and is
// disabled. The normal completion, authentication and SSE paths are reused.
func (c *Client) CreateCitedChatCompletion(ctx context.Context, request openai.ChatCompletionRequest) (openai.ChatCompletionResponse, []WebCitation, error) {
	sink := &citationSink{}
	ctx = context.WithValue(WithoutFallback(ctx), citationContextKey{}, sink)
	response, err := c.CreateChatCompletion(ctx, request)
	if err != nil {
		// Upstream errors may echo prompts, credentials or raw backend response bodies.
		if ctx.Err() != nil {
			return openai.ChatCompletionResponse{}, nil, ctx.Err()
		}
		return openai.ChatCompletionResponse{}, nil, errors.New("native cited completion failed")
	}
	return response, sink.snapshot(), nil
}

func citationSinkFromContext(ctx context.Context) *citationSink {
	sink, _ := ctx.Value(citationContextKey{}).(*citationSink)
	return sink
}

// A sink is owned by one synchronous completion, not by Client or caller context.
type citationSink struct {
	citations []WebCitation
	seen      map[string]struct{}
}

func (s *citationSink) snapshot() []WebCitation {
	return append([]WebCitation(nil), s.citations...)
}

func (s *citationSink) add(rawURL, title string) {
	if s == nil || len(s.citations) >= 128 || !publicCitationURL(rawURL) {
		return
	}
	if _, ok := s.seen[rawURL]; ok {
		return
	}
	if s.seen == nil {
		s.seen = make(map[string]struct{})
	}
	s.seen[rawURL] = struct{}{}
	if len(title) > 512 {
		title = title[:512]
		for !utf8.ValidString(title) {
			title = title[:len(title)-1]
		}
	}
	s.citations = append(s.citations, WebCitation{URL: rawURL, Title: title})
}

type citationAnnotation struct {
	Type  string `json:"type"`
	URL   string `json:"url"`
	Title string `json:"title"`
}

type citationItem struct {
	Type   string `json:"type"`
	Action struct {
		Sources []citationAnnotation `json:"sources"`
	} `json:"action"`
	Content []struct {
		Type        string               `json:"type"`
		Annotations []citationAnnotation `json:"annotations"`
	} `json:"content"`
}

func (s *citationSink) capture(data []byte) {
	var event struct {
		Type       string             `json:"type"`
		Item       citationItem       `json:"item"`
		Annotation citationAnnotation `json:"annotation"`
		Response   struct {
			Output []citationItem `json:"output"`
		} `json:"response"`
	}
	// Metadata extraction is best effort and cannot change ordinary SSE parsing.
	if json.Unmarshal(data, &event) != nil {
		return
	}
	switch event.Type {
	case "response.output_item.done":
		s.item(event.Item)
	case "response.completed":
		for _, item := range event.Response.Output {
			s.item(item)
		}
	case "response.output_text.annotation.added":
		s.annotation(event.Annotation)
	}
}

func (s *citationSink) annotation(a citationAnnotation) {
	if a.Type == "url_citation" {
		s.add(a.URL, a.Title)
	}
}

func (s *citationSink) item(item citationItem) {
	if item.Type == "web_search_call" {
		for _, source := range item.Action.Sources {
			if source.Type == "url" {
				s.add(source.URL, source.Title)
			}
		}
	}
	if item.Type == "message" {
		for _, content := range item.Content {
			if content.Type == "output_text" {
				for _, annotation := range content.Annotations {
					s.annotation(annotation)
				}
			}
		}
	}
}

// Validation is syntactic only: no DNS or HTTP calls. Reject local/private IPs,
// credentials and non-public hostnames without normalizing or repairing a URL.
func publicCitationURL(raw string) bool {
	if len(raw) == 0 || len(raw) > 2048 || strings.TrimSpace(raw) != raw {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.Opaque != "" || u.Host == "" {
		return false
	}
	if strings.ContainsAny(raw, "\\\r\n	") {
		return false
	}
	for _, r := range raw {
		if r <= ' ' || r == 0x7f {
			return false
		}
	}
	if u.Port() != "" {
		port, err := strconv.Atoi(u.Port())
		if err != nil || port < 1 || port > 65535 {
			return false
		}
	}
	if strings.HasSuffix(u.Host, ":") {
		return false
	}
	host := u.Hostname()
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Zone() != "" {
			return false
		}
		ip = ip.Unmap()
		if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
			return false
		}
		for _, prefix := range nonPublicCitationPrefixes {
			if prefix.Contains(ip) {
				return false
			}
		}
		return true
	}
	host = strings.ToLower(host)
	if len(host) > 253 || !strings.Contains(host, ".") {
		return false
	}
	for _, suffix := range []string{".localhost", ".local", ".internal", ".home", ".lan", ".onion", ".invalid", ".test"} {
		if strings.HasSuffix(host, suffix) {
			return false
		}
	}
	labels := strings.Split(host, ".")
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	// Numeric/hex legacy IP spellings must not masquerade as public DNS names.
	last := labels[len(labels)-1]
	if strings.HasPrefix(last, "0x") {
		return false
	}
	for _, c := range last {
		if c >= 'a' && c <= 'z' {
			return true
		}
	}
	return false
}

var nonPublicCitationPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001:db8::/32"),
}
