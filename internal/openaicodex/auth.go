package openaicodex

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Only cooperating clients in this process participate. Noncooperating CLI
// writers can race the final re-read/rename; this is not a cross-process lock.
var authRefreshLocks sync.Map // canonical auth path -> chan struct{}

func acquireAuthRefresh(ctx context.Context, path string) (func(), error) {
	lock, _ := authRefreshLocks.LoadOrStore(path, make(chan struct{}, 1))
	ch := lock.(chan struct{})
	select {
	case ch <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		<-ch
		return nil, err
	}
	return func() { <-ch }, nil
}

type responsesRequestBuildError struct{ err error }

func (e *responsesRequestBuildError) Error() string {
	return fmt.Sprintf("build codex request: %v", e.err)
}
func (e *responsesRequestBuildError) Unwrap() error { return e.err }

type responsesAuthState struct {
	retried  bool
	requests int
}

// Authentication ends at the HTTP boundary. Once any non-401 response is
// accepted, parsing/retrieval failures must never regenerate an image here.
func (c *Client) doAuthenticatedResponses(ctx context.Context, client *http.Client, body []byte, state *responsesAuthState) (*http.Response, error) {
	path, token, err := c.loadAuthFile()
	if err != nil {
		return nil, err
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.baseURL, "/")+"/responses", bytes.NewReader(body))
		if err != nil {
			return nil, &responsesRequestBuildError{err: err}
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream")
		state.requests++
		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("send codex request: %w", err)
		}
		if resp.StatusCode < 400 {
			// Preserve the text caller's existing empty-result retry policy,
			// but never refresh/replay auth after an accepted response stream.
			state.retried = true
			return resp, nil
		}
		if resp.StatusCode != http.StatusUnauthorized {
			return nil, responsesHTTPError(resp, path, token)
		}
		// Authentication bodies are never exposed, including exhausted retries.
		resp.Body.Close()
		if state.retried {
			return nil, fmt.Errorf("codex responses error: status=%d", resp.StatusCode)
		}
		state.retried = true
		token, err = c.refreshAccessToken(ctx, path, token)
		if err != nil {
			return nil, fmt.Errorf("codex authentication failed after status=401: %w", err)
		}
	}
}

// Keep useful non-auth validation diagnostics, not arbitrary upstream bodies.
func responsesHTTPError(resp *http.Response, path, usedToken string) error {
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024+1))
	if err != nil || len(raw) > 64*1024 {
		return fmt.Errorf("codex responses error: status=%d", resp.StatusCode)
	}
	var wire struct {
		Error struct {
			Message string `json:"message"`
			Code    string `json:"code"`
			Type    string `json:"type"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &wire) != nil {
		return fmt.Errorf("codex responses error: status=%d", resp.StatusCode)
	}
	secrets := []string{usedToken}
	if b, e := os.ReadFile(path); e == nil {
		var a codexAuthFile
		if json.Unmarshal(b, &a) == nil {
			secrets = append(secrets, a.Tokens.AccessToken, a.Tokens.RefreshToken)
		}
	}
	clean := func(s string) string {
		for _, secret := range secrets {
			if secret != "" {
				s = strings.ReplaceAll(s, secret, "[redacted]")
			}
		}
		if len(s) > 4096 {
			s = s[:4096] + "…"
		}
		return s
	}
	return fmt.Errorf("codex responses error: status=%d code=%q type=%q message=%q", resp.StatusCode, clean(wire.Error.Code), clean(wire.Error.Type), clean(wire.Error.Message))
}

func (c *Client) refreshAccessToken(ctx context.Context, authPath string, rejectedToken string) (string, error) {
	release, err := acquireAuthRefresh(ctx, authPath)
	if err != nil {
		return "", err
	}
	defer release()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	raw, err := os.ReadFile(authPath)
	if err != nil {
		return "", fmt.Errorf("read codex auth file %s: %w", authPath, err)
	}
	var auth codexAuthFile
	if err := json.Unmarshal(raw, &auth); err != nil {
		return "", fmt.Errorf("parse codex auth file %s: %w", authPath, err)
	}
	if auth.AuthMode != "chatgpt" {
		return "", fmt.Errorf("unsupported codex auth mode")
	}
	if token := strings.TrimSpace(auth.Tokens.AccessToken); token != "" && token != rejectedToken {
		return token, nil
	}
	refreshToken := strings.TrimSpace(auth.Tokens.RefreshToken)
	if refreshToken == "" {
		return "", fmt.Errorf("codex auth file %s does not contain a refresh token", authPath)
	}

	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", refreshToken)
	form.Set("client_id", codexClientID)

	refreshURL := strings.TrimRight(c.authBaseURL, "/") + "/oauth/token"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, refreshURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("build codex token refresh request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("send codex token refresh request failed")
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1024*1024+1))
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("read codex token refresh response failed")
	}
	if len(respBody) > 1024*1024 {
		return "", fmt.Errorf("codex token refresh response exceeded size limit")
	}
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("codex token refresh error: status=%d", resp.StatusCode)
	}

	var tokenResponse codexTokenResponse
	if err := json.Unmarshal(respBody, &tokenResponse); err != nil {
		return "", fmt.Errorf("parse codex token refresh response failed")
	}
	accessToken := strings.TrimSpace(tokenResponse.AccessToken)
	if accessToken == "" {
		return "", fmt.Errorf("codex token refresh response did not contain an access token")
	}
	newRefreshToken := strings.TrimSpace(tokenResponse.RefreshToken)
	if newRefreshToken == "" {
		newRefreshToken = refreshToken
	}
	// A successful refresh may rotate the one-use refresh token. Persist that
	// known result even if the caller was cancelled after receiving it; the
	// Responses retry still checks cancellation before any network work.
	// Re-read before committing. An external login/refresh wins, including
	// unknown fields; never overwrite credentials observed to have changed.
	latest, err := os.ReadFile(authPath)
	if err != nil {
		return "", fmt.Errorf("re-read codex auth file: %w", err)
	}
	var current codexAuthFile
	if json.Unmarshal(latest, &current) != nil {
		return "", fmt.Errorf("parse current codex auth file failed")
	}
	if current.AuthMode != auth.AuthMode || current.Tokens != auth.Tokens {
		if current.AuthMode == "chatgpt" && strings.TrimSpace(current.Tokens.AccessToken) != "" && current.Tokens.AccessToken != auth.Tokens.AccessToken {
			return strings.TrimSpace(current.Tokens.AccessToken), nil
		}
		return "", fmt.Errorf("codex credentials changed during refresh; retry with current credentials")
	}
	if err := persistRefreshedAuthFile(authPath, latest, accessToken, newRefreshToken); err != nil {
		return "", err
	}
	return accessToken, nil
}

func persistRefreshedAuthFile(authPath string, raw []byte, accessToken string, refreshToken string) error {
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(raw, &payload); err != nil {
		return fmt.Errorf("parse codex auth file failed")
	}
	var tokens map[string]json.RawMessage
	if err := json.Unmarshal(payload["tokens"], &tokens); err != nil || tokens == nil {
		return fmt.Errorf("parse codex auth tokens failed")
	}
	tokens["access_token"], _ = json.Marshal(accessToken)
	tokens["refresh_token"], _ = json.Marshal(refreshToken)
	payload["tokens"], _ = json.Marshal(tokens)
	payload["last_refresh"], _ = json.Marshal(time.Now().UTC().Format(time.RFC3339Nano))
	updated, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal codex auth file: %w", err)
	}
	temp, err := os.CreateTemp(filepath.Dir(authPath), ".auth-*")
	if err != nil {
		return fmt.Errorf("create codex auth temp file: %w", err)
	}
	name := temp.Name()
	defer os.Remove(name)
	defer temp.Close()
	if err = temp.Chmod(0o600); err == nil {
		_, err = temp.Write(append(updated, '\n'))
	}
	if err == nil {
		err = temp.Sync()
	}
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("write codex auth temp file: %w", err)
	}
	latest, err := os.ReadFile(authPath)
	if err != nil {
		return fmt.Errorf("re-read codex auth file: %w", err)
	}
	if !bytes.Equal(latest, raw) {
		return fmt.Errorf("codex auth file changed before persistence")
	}
	if err := os.Rename(name, authPath); err != nil {
		return fmt.Errorf("replace codex auth file: %w", err)
	}
	dir, err := os.Open(filepath.Dir(authPath))
	if err != nil {
		return fmt.Errorf("open codex auth directory: %w", err)
	}
	defer dir.Close()
	if err := dir.Sync(); err != nil {
		return fmt.Errorf("sync codex auth directory: %w", err)
	}
	return nil
}
