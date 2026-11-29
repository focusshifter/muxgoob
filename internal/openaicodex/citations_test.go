package openaicodex

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	openai "github.com/sashabaranov/go-openai"
)

// Native search can provide action.sources without any output-text annotations.
const nativeCitationStream = `data: {"type":"response.created","response":{"id":"resp_sources","model":"gpt-6.1-sol"}}

data: {"type":"response.output_item.done","item":{"type":"web_search_call","status":"completed","action":{"type":"search","queries":["Polyphia \"Be Not Afraid\" review album 2026","Polyphia \"Be Not Afraid\" album review"],"query":"Polyphia \"Be Not Afraid\" review album 2026","sources":[{"type":"url","url":"https://www.loudersound.com/news/get-metal-hammer-issue-420-polyphia-cover-be-not-afraid-cd-exclusive-sleeve-2026"},{"type":"url","url":"https://www.kerrang.com/album-review-polyphia-be-not-afraid"}]}}}

data: {"type":"response.output_item.done","item":{"type":"message","content":[{"type":"output_text","text":"{\"sources\":[\"https://fake.example/prose\"]}","annotations":[]}]}}

data: {"type":"response.completed","response":{"output":[],"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}}

`

func TestCitedCompletionSourcesAndInclude(t *testing.T) {
	home := t.TempDir()
	writeAuthFile(t, home, "test-token")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
			return
		}
		var include []string
		_ = json.Unmarshal(payload["include"], &include)
		if !reflect.DeepEqual(include, []string{"web_search_call.action.sources"}) {
			t.Errorf("include = %s", payload["include"])
		}
		if r.Header.Get("Authorization") != "Bearer test-token" {
			t.Error("missing auth")
		}
		_, _ = io.WriteString(w, nativeCitationStream)
	}))
	defer server.Close()
	client := NewClient(WithCodexHome(home), WithBaseURL(server.URL))
	resp, citations, err := client.CreateCitedChatCompletion(context.Background(), openai.ChatCompletionRequest{Model: "gpt-6.1-sol:online"})
	if err != nil {
		t.Fatal(err)
	}
	want := []WebCitation{{URL: "https://www.loudersound.com/news/get-metal-hammer-issue-420-polyphia-cover-be-not-afraid-cd-exclusive-sleeve-2026"}, {URL: "https://www.kerrang.com/album-review-polyphia-be-not-afraid"}}
	if !reflect.DeepEqual(citations, want) {
		t.Fatalf("citations = %#v", citations)
	}
	if resp.Usage.TotalTokens != 5 || len(resp.Choices) != 1 || !strings.Contains(resp.Choices[0].Message.Content, "fake.example") {
		t.Fatalf("completion changed: %#v", resp)
	}
}

func TestCitationMetadataOnly(t *testing.T) {
	stream := `data: {"type":"response.created","response":{"id":"r"}}

data: {"type":"response.output_text.annotation.added","annotation":{"type":"url_citation","url":"https://example.com/added","title":"Added"}}

data: {"type":"response.output_item.done","item":{"type":"message","content":[{"type":"output_text","text":"https://fake.example/text","annotations":[{"type":"url_citation","url":"https://example.com/item","title":"Item"},{"type":"other","url":"https://fake.example/annotation"}]}]}}

data: {"type":"response.output_item.done","item":{"type":"function_call","arguments":"{\"url\":\"https://fake.example/tool\"}","action":{"sources":[{"url":"https://fake.example/action"}]}}}

data: {"type":"response.completed","response":{"output":[{"type":"message","content":[{"type":"output_text","annotations":[{"type":"url_citation","url":"https://example.com/completed","title":"Completed"}]}]},{"type":"web_search_call","action":{"sources":[{"type":"url","url":"https://example.com/source"}]}},{"type":"message","content":[{"type":"output_text","annotations":[{"type":"url_citation","url":"https://example.com/added"}]}]}]}}

`
	sink := &citationSink{}
	if _, err := parseSSEWithCitationSink(strings.NewReader(stream), sink); err != nil {
		t.Fatal(err)
	}
	got := sink.snapshot()
	want := []WebCitation{{URL: "https://example.com/added", Title: "Added"}, {URL: "https://example.com/item", Title: "Item"}, {URL: "https://example.com/completed", Title: "Completed"}, {URL: "https://example.com/source"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v", got)
	}
	got[0].URL = "mutated"
	if sink.snapshot()[0].URL == "mutated" {
		t.Fatal("snapshot aliases sink")
	}
}

func TestCitationBoundsAndURLs(t *testing.T) {
	sink := &citationSink{}
	invalid := []string{"", " https://example.com", "https://example.com ", "ftp://example.com", "https://user:secret@example.com", "https://localhost/x", "http://127.0.0.1", "http://10.0.0.1", "http://169.254.169.254", "http://[::1]", "https://example.com/%zz", "https:///missing", "https://example.com:bad/x", "https://example.com/" + strings.Repeat("x", 2048)}
	for _, u := range invalid {
		sink.add(u, "bad")
	}
	if len(sink.snapshot()) != 0 {
		t.Fatalf("accepted invalid: %#v", sink.snapshot())
	}
	exact := "https://Example.com/a%2Fb?b=2&a=1#x"
	sink.add(exact, strings.Repeat("é", 300))
	sink.add(exact, "duplicate")
	for i := 0; i < 150; i++ {
		sink.add(fmt.Sprintf("https://example.com/%d", i), "ok")
	}
	got := sink.snapshot()
	if len(got) != 128 || got[0].URL != exact || len(got[0].Title) > 512 {
		t.Fatalf("bounds/exact URL failed: count=%d first=%#v", len(got), got[0])
	}
}

func TestCitationContextIsolation(t *testing.T) {
	home := t.TempDir()
	writeAuthFile(t, home, "test-token")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
			return
		}
		var input []any
		_ = json.Unmarshal(payload["input"], &input)
		// Ordinary requests have no messages in this test; cited ones have a user message.
		_, included := payload["include"]
		if included != (len(input) > 0) {
			t.Errorf("include leaked or missing: %s", payload["include"])
		}
		_, _ = io.WriteString(w, nativeCitationStream)
	}))
	defer server.Close()
	client := NewClient(WithCodexHome(home), WithBaseURL(server.URL))
	ctx := context.Background()
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			req := openai.ChatCompletionRequest{Model: "gpt-6.1-sol:online"}
			if i%2 == 0 {
				req.Messages = []openai.ChatCompletionMessage{{Role: "user", Content: "research"}}
				_, cs, err := client.CreateCitedChatCompletion(ctx, req)
				if err != nil || len(cs) != 2 {
					t.Errorf("cited: %d %v", len(cs), err)
				}
				if len(cs) > 0 {
					cs[0].URL = "mutated"
				}
			} else {
				if _, err := client.CreateChatCompletion(ctx, req); err != nil {
					t.Error(err)
				}
			}
		}(i)
	}
	wg.Wait()
}

func TestCitedEmptyAndFailedStreams(t *testing.T) {
	for _, tc := range []struct {
		name, stream string
		wantError    bool
	}{
		{name: "empty completed", stream: "data: {\"type\":\"response.created\",\"response\":{\"id\":\"empty\"}}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n"},
		{name: "empty incomplete", stream: "data: {\"type\":\"response.created\",\"response\":{\"id\":\"empty\"}}\n\n", wantError: true},
		{name: "failed after sources", stream: nativeCitationStream + "data: {\"type\":\"response.completed\",\"error\":{\"message\":\"secret-raw-response\"}}\n\n", wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			writeAuthFile(t, home, "test-token")
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++; _, _ = io.WriteString(w, tc.stream) }))
			defer server.Close()
			fallback := &fallbackClientStub{}
			client := NewClient(WithCodexHome(home), WithBaseURL(server.URL), WithFallbackClient(fallback))
			_, cs, err := client.CreateCitedChatCompletion(context.Background(), openai.ChatCompletionRequest{Model: "gpt-6.1-sol:online"})
			if (err != nil) != tc.wantError || len(cs) != 0 || calls != 1 || len(fallback.requests) != 0 {
				t.Fatalf("err=%v citations=%d calls=%d fallback=%d", err, len(cs), calls, len(fallback.requests))
			}
			if err != nil && strings.Contains(err.Error(), "secret") {
				t.Fatal("raw stream error leaked")
			}
		})
	}
}

func TestCitedNoFallbackAndSafeErrors(t *testing.T) {
	home := t.TempDir()
	writeAuthFile(t, home, "test-token")
	fallback := &fallbackClientStub{}
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(500)
		_, _ = io.WriteString(w, "secret-raw-response")
	}))
	defer server.Close()
	client := NewClient(WithCodexHome(home), WithBaseURL(server.URL), WithFallbackClient(fallback))
	_, cs, err := client.CreateCitedChatCompletion(context.Background(), openai.ChatCompletionRequest{Model: "gpt-6.1-sol:online"})
	if err == nil || strings.Contains(err.Error(), "secret") || len(cs) != 0 || len(fallback.requests) != 0 || calls != 1 {
		t.Fatalf("unsafe error/fallback: %v citations=%d calls=%d fallback=%d", err, len(cs), calls, len(fallback.requests))
	}
}
