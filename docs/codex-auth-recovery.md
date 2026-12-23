# Codex authentication and safe request recovery

Text completions (including cited search and tool continuations) and image generation must use one authenticated Responses request boundary. Request builders and SSE parsers remain workload-specific; credential recovery must not.

## Recovery contract

- Load the configured `CODEX_HOME/auth.json` for each request. Do not cache one access token for the lifetime of the bot.
- Only an explicit HTTP 401 permits an authentication retry. Close the rejected response, coordinate refresh by canonical credential-file path across Client instances, then re-read the file. If another request already refreshed it, reuse the newer token instead of rotating again.
- Refresh at most once and repeat the rejected Responses POST at most once with the same body and request options. A second 401, a missing refresh token or a revoked session is a terminal authentication failure, not a loop.
- Waiting for another refresh respects request cancellation. Different credential files must not block each other.
- Persist rotated credentials atomically with restrictive permissions, preserving unrelated JSON fields. Once a successful refresh has returned rotated tokens, save them even if the caller was cancelled in the meantime; cancellation still prevents another Responses request. Do not overwrite a credential file changed externally during refresh. Coordination inside Gooby cannot make an unrelated Codex CLI process honor its locks.
- OAuth diagnostics must never expose access/refresh tokens or raw token-endpoint bodies.

## Generation is not an idempotent retry target

The shared auth layer does not retry timeouts, connection resets, server errors, malformed/partial SSE or failed retrieval. These can follow accepted or completed work. The image tool must not add a second broad retry around the client, nor let a model/composer invoke another generation after the same tool instance attempted one. Argument validation failures before calling the generator do not consume the attempt.

An authentication retry after a definitive rejection is different from regenerating after an uncertain outcome. Original-photo → cleaned-JPEG → original-document recovery remains a delivery policy; it must not invoke the generator again. Credential recovery does not change the selected provider/model, search/reasoning settings, subscription/privacy policy or any paid-fallback eligibility.

## Verification

Use local protocol fixtures for expired token → refresh → success, concurrent mixed workloads, newer-token reuse, cancellation, refresh failure, repeated 401 and original-body preservation. Test the actual image tool around the real adapter so an outer retry cannot reintroduce duplicate generation. Run the race detector and ordinary/cited regressions.

A live read-only full-tool continuation probe can certify current backend compatibility without sending Telegram messages or generating images. It does not simulate a real expired production token; keep expiration/rotation tests isolated. Never deliberately expire or replace production credentials merely to prove recovery.
