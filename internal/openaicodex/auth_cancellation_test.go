package openaicodex

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type cancelAfterAuthRead struct {
	*strings.Reader
	cancel context.CancelFunc
}

func (r *cancelAfterAuthRead) Read(p []byte) (int, error) {
	n, e := r.Reader.Read(p)
	if e == io.EOF {
		r.cancel()
	}
	return n, e
}
func (r *cancelAfterAuthRead) Close() error { return nil }

type cancellationAuthTransport func(*http.Request) (*http.Response, error)

func (f cancellationAuthTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestCancelledCallerPreservesAlreadyReturnedRotatedCredentials(t *testing.T) {
	for _, kind := range []string{"text", "cited", "image"} {
		t.Run(kind, func(t *testing.T) {
			home := t.TempDir()
			path := filepath.Join(home, "auth.json")
			if e := os.WriteFile(path, []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"old","refresh_token":"old-refresh"}}`), 0600); e != nil {
				t.Fatal(e)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			posts, refreshes := 0, 0
			transport := cancellationAuthTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/oauth/token" {
					refreshes++
					return &http.Response{StatusCode: 200, Header: make(http.Header), Body: &cancelAfterAuthRead{strings.NewReader(`{"access_token":"new","refresh_token":"rotated"}`), cancel}}, nil
				}
				posts++
				return &http.Response{StatusCode: 401, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":{"code":"token_expired"}}`))}, nil
			})
			client := NewClient(WithCodexHome(home), WithBaseURL("https://fixture.invalid"), WithAuthBaseURL("https://fixture.invalid"), WithHTTPClient(&http.Client{Transport: transport}))
			e := authFixtureRequest(ctx, client, kind)
			if !errors.Is(e, context.Canceled) {
				t.Fatal("cancelled caller continued", e)
			}
			if posts != 1 || refreshes != 1 {
				t.Fatal("unexpected request replay", posts, refreshes)
			}
			raw, e := os.ReadFile(path)
			if e != nil {
				t.Fatal(e)
			}
			var state codexAuthFile
			if e = json.Unmarshal(raw, &state); e != nil {
				t.Fatal(e)
			}
			if state.Tokens.AccessToken != "new" || state.Tokens.RefreshToken != "rotated" {
				t.Fatal("rotated credentials lost on cancellation")
			}
		})
	}
}
