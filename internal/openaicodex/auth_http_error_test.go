package openaicodex

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNonAuthHTTPDiagnosticsRetainCauseButNotCredentials(t *testing.T) {
	for _, kind := range []string{"text", "cited", "image"} {
		t.Run(kind, func(t *testing.T) {
			home := t.TempDir()
			if e := os.WriteFile(filepath.Join(home, "auth.json"), []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"sensitive-access-fixture","refresh_token":"sensitive-refresh-fixture"}}`), 0600); e != nil {
				t.Fatal(e)
			}
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				if r.URL.Path != "/responses" {
					t.Error("non-auth error triggered refresh")
				}
				w.WriteHeader(400)
				io.WriteString(w, `{"access_token":"untrusted-extra-field","error":{"code":"invalid_size","type":"invalid_request_error","message":"Unsupported size sensitive-access-fixture sensitive-refresh-fixture"}}`)
			}))
			defer server.Close()
			e := authFixtureRequest(context.Background(), fixtureClient(home, server), kind)
			if e == nil || (kind != "cited" && (!strings.Contains(e.Error(), "Unsupported size") || !strings.Contains(e.Error(), "invalid_size"))) {
				t.Fatal("lost useful provider error", e)
			}
			for _, secret := range []string{"sensitive-access-fixture", "sensitive-refresh-fixture", "untrusted-extra-field"} {
				if strings.Contains(e.Error(), secret) {
					t.Fatal("credential leaked")
				}
			}
			if requests != 1 {
				t.Fatal("non-auth error replayed", requests)
			}
		})
	}
}
