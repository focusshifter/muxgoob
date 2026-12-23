package openaicodex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	openai "github.com/sashabaranov/go-openai"
)

const authTextSSE = "data: {\"type\":\"response.created\",\"response\":{\"id\":\"fixture\"}}\n\ndata: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"ok\"}]}}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n"
const authImageSSE = "data: {\"type\":\"response.completed\",\"response\":{\"output\":[{\"type\":\"image_generation_call\",\"result\":\"aW1hZ2U=\"}]}}\n\n"

func authFixtureRequest(ctx context.Context, client *Client, kind string) error {
	request := openai.ChatCompletionRequest{Model: "gpt-5.4:online", ReasoningEffort: "high", Messages: []openai.ChatCompletionMessage{{Role: "user", Content: "fixture prompt"}}}
	switch kind {
	case "image":
		response, err := client.GenerateImage(ctx, ImageGenerationRequest{Prompt: "fixture prompt", Quality: "high"})
		if err == nil && string(response.Image) != "image" {
			return fmt.Errorf("unexpected image fixture result")
		}
		return err
	case "cited":
		_, _, err := client.CreateCitedChatCompletion(ctx, request)
		return err
	default:
		_, err := client.CreateChatCompletion(ctx, request)
		return err
	}
}

func fixtureClient(home string, server *httptest.Server) *Client {
	return NewClient(WithCodexHome(home), WithBaseURL(server.URL), WithAuthBaseURL(server.URL), WithHTTPClient(server.Client()))
}

func TestSharedAuthRequestsReplayIdenticalPayloadAndHeaders(t *testing.T) {
	for _, kind := range []string{"text", "cited", "image"} {
		t.Run(kind, func(t *testing.T) {
			home := t.TempDir()
			writeAuthFile(t, home, "old")
			var requests, refreshes int
			var original []byte
			var headers http.Header
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/oauth/token" {
					refreshes++
					if err := r.ParseForm(); err != nil {
						t.Error(err)
					}
					if r.Form.Get("refresh_token") != "refresh-token" || r.Form.Get("grant_type") != "refresh_token" || r.Form.Get("client_id") != codexClientID {
						t.Error("incorrect refresh form")
					}
					if r.Header.Get("Accept") != "application/json" || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
						t.Error("incorrect refresh headers")
					}
					io.WriteString(w, `{"access_token":"new","refresh_token":"rotated"}`)
					return
				}
				requests++
				if r.URL.Path != "/responses" || r.Method != http.MethodPost {
					t.Error("incorrect endpoint/method")
				}
				body, _ := io.ReadAll(r.Body)
				h := r.Header.Clone()
				h.Del("Authorization")
				if requests == 1 {
					original = body
					headers = h
					if r.Header.Get("Authorization") != "Bearer old" {
						t.Error("incorrect initial token")
					}
					w.WriteHeader(401)
					io.WriteString(w, `{"access_token":"must not escape"}`)
					return
				}
				if !bytes.Equal(original, body) || !reflect.DeepEqual(headers, h) {
					t.Error("retry changed request body/headers")
				}
				if r.Header.Get("Authorization") != "Bearer new" {
					t.Error("incorrect refreshed token")
				}
				if h.Get("Content-Type") != "application/json" || h.Get("Accept") != "text/event-stream" {
					t.Error("incorrect response headers")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				if kind == "image" {
					io.WriteString(w, authImageSSE)
				} else {
					io.WriteString(w, authTextSSE)
				}
			}))
			defer server.Close()
			if err := authFixtureRequest(context.Background(), fixtureClient(home, server), kind); err != nil {
				t.Fatal(err)
			}
			if requests != 2 || refreshes != 1 {
				t.Fatalf("responses=%d refreshes=%d", requests, refreshes)
			}
			var payload map[string]any
			if err := json.Unmarshal(original, &payload); err != nil {
				t.Fatal(err)
			}
			if payload["store"] != false || payload["stream"] != true {
				t.Fatal("lost store/stream settings")
			}
			if kind != "image" {
				if payload["reasoning"].(map[string]any)["effort"] != "high" || payload["tools"].([]any)[0].(map[string]any)["type"] != "web_search" {
					t.Fatal("lost native search/reasoning")
				}
				if kind == "cited" && payload["include"].([]any)[0] != "web_search_call.action.sources" {
					t.Fatal("lost citation include")
				}
			}
		})
	}
}

func TestSharedAuthConcurrentMixedClientsOneRefresh(t *testing.T) {
	const count = 12
	home := t.TempDir()
	writeAuthFile(t, home, "old")
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(home, alias); err != nil {
		t.Fatal(err)
	}
	var stale, refreshes atomic.Int32
	allStale := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth/token" {
			refreshes.Add(1)
			io.WriteString(w, `{"access_token":"new","refresh_token":"rotated"}`)
			return
		}
		if r.Header.Get("Authorization") == "Bearer old" {
			if stale.Add(1) == count {
				close(allStale)
			}
			select {
			case <-allStale:
			case <-r.Context().Done():
				return
			}
			w.WriteHeader(401)
			return
		}
		if r.Header.Get("Authorization") != "Bearer new" {
			t.Error("unexpected token")
		}
		body, _ := io.ReadAll(r.Body)
		if bytes.Contains(body, []byte(`"image_generation"`)) {
			io.WriteString(w, authImageSSE)
		} else {
			io.WriteString(w, authTextSSE)
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	errs := make(chan error, count)
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			dir := home
			if i%2 == 0 {
				dir = alias
			}
			kind := []string{"text", "image", "cited"}[i%3]
			errs <- authFixtureRequest(ctx, fixtureClient(dir, server), kind)
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	if refreshes.Load() != 1 {
		t.Fatalf("refreshes=%d", refreshes.Load())
	}
	raw, err := os.ReadFile(filepath.Join(home, "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	var auth codexAuthFile
	if err := json.Unmarshal(raw, &auth); err != nil {
		t.Fatal(err)
	}
	if auth.Tokens.RefreshToken != "rotated" {
		t.Fatal("lost rotated refresh token")
	}
}

func TestSharedAuthReReadsNewerTokenBeforeRefresh(t *testing.T) {
	home := t.TempDir()
	writeAuthFile(t, home, "old")
	var requests, refreshes int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth/token" {
			refreshes++
			w.WriteHeader(500)
			return
		}
		requests++
		if requests == 1 {
			writeAuthFile(t, home, "externally-new")
			w.WriteHeader(401)
			return
		}
		if r.Header.Get("Authorization") != "Bearer externally-new" {
			t.Error("did not re-read externally refreshed credentials")
		}
		io.WriteString(w, authImageSSE)
	}))
	defer server.Close()
	if err := authFixtureRequest(context.Background(), fixtureClient(home, server), "image"); err != nil {
		t.Fatal(err)
	}
	if requests != 2 || refreshes != 0 {
		t.Fatalf("responses=%d refreshes=%d", requests, refreshes)
	}
}

func TestSharedAuthDifferentPathsRefreshIndependently(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	writeAuthFile(t, first, "old")
	writeAuthFile(t, second, "old")
	entered := make(chan struct{})
	release := make(chan struct{})
	var refreshes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth/token" {
			if refreshes.Add(1) == 1 {
				close(entered)
				<-release
			}
			io.WriteString(w, `{"access_token":"new","refresh_token":"rotated"}`)
			return
		}
		if r.Header.Get("Authorization") == "Bearer old" {
			w.WriteHeader(401)
			return
		}
		io.WriteString(w, authImageSSE)
	}))
	defer server.Close()
	// Ensure release precedes server.Close even if a fatal assertion aborts.
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	firstDone := make(chan error, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	go func() { firstDone <- authFixtureRequest(ctx, fixtureClient(first, server), "image") }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := authFixtureRequest(ctx, fixtureClient(second, server), "image"); err != nil {
		t.Fatal(err)
	}
	if refreshes.Load() != 2 {
		t.Fatal("unrelated auth paths shared lock")
	}
	close(release)
	if err := <-firstDone; err != nil {
		t.Fatal(err)
	}
}

func TestSharedAuthCancelledWaiterDoesNotRefreshOrRetry(t *testing.T) {
	home := t.TempDir()
	writeAuthFile(t, home, "old")
	path, _ := filepath.EvalSymlinks(filepath.Join(home, "auth.json"))
	release, err := acquireAuthRefresh(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	var requests, refreshes atomic.Int32
	unauthorized := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth/token" {
			refreshes.Add(1)
			return
		}
		requests.Add(1)
		w.WriteHeader(401)
		close(unauthorized)
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- authFixtureRequest(ctx, fixtureClient(home, server), "image") }()
	<-unauthorized
	// The held path lock keeps the request pending until cancellation.
	select {
	case err := <-done:
		t.Fatalf("waiter unexpectedly exited: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected cancellation: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled waiter blocked")
	}
	if requests.Load() != 1 || refreshes.Load() != 0 {
		t.Fatal("cancelled waiter performed more work")
	}
}

func TestSharedAuthStopsOnSecond401(t *testing.T) {
	home := t.TempDir()
	writeAuthFile(t, home, "old")
	var requests, refreshes int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth/token" {
			refreshes++
			io.WriteString(w, `{"access_token":"new"}`)
			return
		}
		requests++
		w.WriteHeader(401)
		io.WriteString(w, "sensitive-access sensitive-refresh")
	}))
	defer server.Close()
	err := authFixtureRequest(context.Background(), fixtureClient(home, server), "image")
	if err == nil || !strings.Contains(err.Error(), "status=401") || strings.Contains(err.Error(), "sensitive") {
		t.Fatalf("unsafe/missing error: %v", err)
	}
	if requests != 2 || refreshes != 1 {
		t.Fatalf("responses=%d refreshes=%d", requests, refreshes)
	}
}

func TestSharedAuthRefreshFailurePreservesOriginal(t *testing.T) {
	for _, kind := range []string{"missing", "revoked", "malformed", "empty"} {
		t.Run(kind, func(t *testing.T) {
			home := t.TempDir()
			writeAuthFile(t, home, "old")
			path := filepath.Join(home, "auth.json")
			if kind == "missing" {
				if err := os.WriteFile(path, []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"old"}}`), 0600); err != nil {
					t.Fatal(err)
				}
			}
			original, _ := os.ReadFile(path)
			var requests, refreshes int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/responses" {
					requests++
					w.WriteHeader(401)
					return
				}
				refreshes++
				switch kind {
				case "revoked":
					w.WriteHeader(400)
					io.WriteString(w, `{"error":"invalid_grant","access_token":"sensitive-access","refresh_token":"sensitive-refresh"}`)
				case "malformed":
					io.WriteString(w, `sensitive-access sensitive-refresh`)
				default:
					io.WriteString(w, `{}`)
				}
			}))
			defer server.Close()
			err := authFixtureRequest(context.Background(), fixtureClient(home, server), "image")
			if err == nil || strings.Contains(err.Error(), "sensitive") {
				t.Fatalf("unsafe/missing error: %v", err)
			}
			if kind == "missing" && !strings.Contains(err.Error(), "refresh token") {
				t.Fatalf("missing explicit failure: %v", err)
			}
			want := 1
			if kind == "missing" {
				want = 0
			}
			if requests != 1 || refreshes != want {
				t.Fatalf("responses=%d refreshes=%d", requests, refreshes)
			}
			after, _ := os.ReadFile(path)
			if !bytes.Equal(original, after) {
				t.Fatal("failed refresh changed original")
			}
		})
	}
}

func TestSharedAuthAtomicPersistencePreservesUnknownFields(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "auth.json")
	raw := []byte(`{"auth_mode":"chatgpt","unknown":{"integer":9007199254740993},"tokens":{"access_token":"old","refresh_token":"old-refresh","id_token":"keep","account_id":"keep-too"}}`)
	if err := os.WriteFile(path, raw, 0644); err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(path)
	if err := persistRefreshedAuthFile(path, raw, "new", "rotated"); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(path)
	if os.SameFile(before, after) {
		t.Fatal("persistence updated file in place")
	}
	if after.Mode().Perm() != 0600 {
		t.Fatalf("mode=%o", after.Mode().Perm())
	}
	saved, _ := os.ReadFile(path)
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(saved, &payload); err != nil {
		t.Fatal(err)
	}
	var unknown struct{ Integer json.Number }
	if err := json.Unmarshal(payload["unknown"], &unknown); err != nil {
		t.Fatal(err)
	}
	if unknown.Integer.String() != "9007199254740993" {
		t.Fatal("unknown numeric field lost precision")
	}
	var tokens map[string]string
	if err := json.Unmarshal(payload["tokens"], &tokens); err != nil {
		t.Fatal(err)
	}
	if tokens["id_token"] != "keep" || tokens["account_id"] != "keep-too" || tokens["refresh_token"] != "rotated" {
		t.Fatal("lost unknown/rotated token fields")
	}
	// Stale compare-and-swap must not replace the newer file or leave temp files.
	if err := persistRefreshedAuthFile(path, raw, "stale", "stale"); err == nil {
		t.Fatal("stale persistence accepted")
	}
	again, _ := os.ReadFile(path)
	if !bytes.Equal(saved, again) {
		t.Fatal("stale writer changed auth")
	}
	entries, _ := os.ReadDir(home)
	if len(entries) != 1 {
		t.Fatal("left temporary auth files")
	}
}

func TestSharedAuthDoesNotClobberExternalChangesDuringRefresh(t *testing.T) {
	for _, change := range []string{"credentials", "metadata", "refresh-only"} {
		t.Run(change, func(t *testing.T) {
			home := t.TempDir()
			writeAuthFile(t, home, "old")
			path := filepath.Join(home, "auth.json")
			var requests int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/oauth/token" {
					raw, _ := os.ReadFile(path)
					var payload map[string]any
					json.Unmarshal(raw, &payload)
					payload["external"] = "preserve"
					tokens := payload["tokens"].(map[string]any)
					if change == "credentials" {
						tokens["access_token"] = "external"
						tokens["refresh_token"] = "external-refresh"
					}
					if change == "refresh-only" {
						tokens["refresh_token"] = "external-refresh"
					}
					updated, _ := json.Marshal(payload)
					if err := os.WriteFile(path, updated, 0600); err != nil {
						t.Error(err)
					}
					io.WriteString(w, `{"access_token":"new","refresh_token":"rotated"}`)
					return
				}
				requests++
				if requests == 1 {
					w.WriteHeader(401)
					return
				}
				want := "new"
				if change == "credentials" {
					want = "external"
				}
				if r.Header.Get("Authorization") != "Bearer "+want {
					t.Error("did not use current credentials")
				}
				io.WriteString(w, authImageSSE)
			}))
			defer server.Close()
			err := authFixtureRequest(context.Background(), fixtureClient(home, server), "image")
			if change == "refresh-only" {
				if err == nil || requests != 1 {
					t.Fatal("retried despite externally changed refresh token")
				}
			} else if err != nil {
				t.Fatal(err)
			}
			raw, _ := os.ReadFile(path)
			var payload map[string]any
			json.Unmarshal(raw, &payload)
			if payload["external"] != "preserve" {
				t.Fatal("lost external metadata")
			}
			tokens := payload["tokens"].(map[string]any)
			want := "rotated"
			if change != "metadata" {
				want = "external-refresh"
			}
			if tokens["refresh_token"] != want {
				t.Fatal("clobbered external refresh token")
			}
		})
	}
}

type authRoundTripFunc func(*http.Request) (*http.Response, error)

func (f authRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSharedAuthNoRetryForNon401OrAcceptedStreamFailures(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{"forbidden", 403, "sensitive"}, {"server", 500, "sensitive"}, {"unavailable", 503, "sensitive"},
		{"malformed", 200, "data: broken\n\n"}, {"partial", 200, "data: {\"type\":\"response.created\"}\n\n"},
		{"failed", 200, "data: {\"type\":\"response.failed\",\"error\":{\"message\":\"failed\"}}\n\n"},
		{"completed-bad-result", 200, "data: {\"type\":\"response.completed\",\"response\":{\"output\":[{\"type\":\"image_generation_call\",\"result\":\"not-base64!\"}]}}\n\n"},
	}
	for _, kind := range []string{"text", "cited", "image"} {
		for _, tc := range cases {
			t.Run(kind+"-"+tc.name, func(t *testing.T) {
				home := t.TempDir()
				writeAuthFile(t, home, "old")
				var requests, refreshes int
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/oauth/token" {
						refreshes++
						t.Error("unexpected refresh")
						w.WriteHeader(500)
						return
					}
					requests++
					w.WriteHeader(tc.status)
					io.WriteString(w, tc.body)
				}))
				defer server.Close()
				if err := authFixtureRequest(context.Background(), fixtureClient(home, server), kind); err == nil {
					t.Fatal("expected failure")
				}
				if requests != 1 || refreshes != 0 {
					t.Fatalf("responses=%d refreshes=%d", requests, refreshes)
				}
			})
		}
	}
	for _, kind := range []string{"text", "cited", "image"} {
		for _, failure := range []string{"transport", "timeout"} {
			t.Run(kind+"-"+failure, func(t *testing.T) {
				home := t.TempDir()
				writeAuthFile(t, home, "old")
				var requests atomic.Int32
				transport := authRoundTripFunc(func(r *http.Request) (*http.Response, error) {
					requests.Add(1)
					if r.URL.Path != "/responses" {
						t.Error("unexpected refresh")
					}
					if failure == "timeout" {
						<-r.Context().Done()
						return nil, r.Context().Err()
					}
					return nil, io.ErrUnexpectedEOF
				})
				client := NewClient(WithCodexHome(home), WithBaseURL("http://fixture.invalid"), WithHTTPClient(&http.Client{Transport: transport}))
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
				defer cancel()
				if err := authFixtureRequest(ctx, client, kind); err == nil {
					t.Fatal("expected failure")
				}
				if requests.Load() != 1 {
					t.Fatalf("requests=%d", requests.Load())
				}
			})
		}
	}
}

func TestSharedAuthCloses401BodyBeforeRefresh(t *testing.T) {
	home := t.TempDir()
	writeAuthFile(t, home, "old")
	closed := false
	requests := 0
	transport := authRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/oauth/token" {
			if !closed {
				t.Error("401 body not closed before refresh")
			}
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"access_token":"new"}`))}, nil
		}
		requests++
		if requests == 1 {
			return &http.Response{StatusCode: 401, Header: make(http.Header), Body: &authCloseTracker{Reader: strings.NewReader(""), closed: &closed}}, nil
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(authImageSSE))}, nil
	})
	client := NewClient(WithCodexHome(home), WithBaseURL("http://fixture.invalid"), WithHTTPClient(&http.Client{Transport: transport}))
	if err := authFixtureRequest(context.Background(), client, "image"); err != nil {
		t.Fatal(err)
	}
}

type authCloseTracker struct {
	io.Reader
	closed *bool
}

func (r *authCloseTracker) Close() error { *r.closed = true; return nil }

func TestSharedAuthNoRefreshAfterAcceptedTextStream(t *testing.T) {
	home := t.TempDir()
	writeAuthFile(t, home, "old")
	var requests, refreshes int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth/token" {
			refreshes++
			io.WriteString(w, `{"access_token":"new"}`)
			return
		}
		requests++
		if requests == 1 {
			io.WriteString(w, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"empty\"}}\n\ndata: {\"type\":\"response.completed\"}\n\n")
			return
		}
		w.WriteHeader(401)
	}))
	defer server.Close()
	if err := authFixtureRequest(context.Background(), fixtureClient(home, server), "text"); err == nil {
		t.Fatal("expected second HTTP failure")
	}
	if requests != 2 || refreshes != 0 {
		t.Fatalf("responses=%d refreshes=%d", requests, refreshes)
	}
}
func TestSharedAuthReloadsFileForEveryRequest(t *testing.T) {
	home := t.TempDir()
	writeAuthFile(t, home, "first")
	want := "first"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/responses" || r.Header.Get("Authorization") != "Bearer "+want {
			t.Error("did not reload current auth file")
		}
		io.WriteString(w, authImageSSE)
	}))
	defer server.Close()
	client := fixtureClient(home, server)
	if err := authFixtureRequest(context.Background(), client, "image"); err != nil {
		t.Fatal(err)
	}
	want = "second"
	writeAuthFile(t, home, want)
	if err := authFixtureRequest(context.Background(), client, "image"); err != nil {
		t.Fatal(err)
	}
}

func TestSharedAuthBuildFailureDoesNotFallback(t *testing.T) {
	home := t.TempDir()
	writeAuthFile(t, home, "old")
	fallback := &fallbackClientStub{}
	client := NewClient(WithCodexHome(home), WithBaseURL("://invalid"), WithFallbackClient(fallback))
	if err := authFixtureRequest(context.Background(), client, "text"); err == nil {
		t.Fatal("missing build error")
	}
	if len(fallback.requests) != 0 {
		t.Fatal("request construction failure changed fallback policy")
	}
}
