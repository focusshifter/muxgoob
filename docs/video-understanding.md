# Automatic video understanding

Telegram videos, video notes, native MP4 animations and MP4 documents are
queued for automatic background analysis as part of durable receipt, even with
no caption, mention, question or reply. The existing video-analysis enable flag
and per-chat overrides govern this work. Ordinary non-video documents are not
added to the reply pipeline. The original animation/document JSON is retained;
unknown duration stays unknown until probing instead of being shown as zero.

Analysis does not send a chat reply by itself: existing mention/reply/command
routing still decides whether Gooby responds. `getVideoDetails` retrieves the
prepared artifact, and can still analyze a missing artifact on explicit demand.

## Durable background processing

Message/media persistence and job enqueue share one SQLite transaction. One
background worker processes the durable queue without blocking the chat FIFO.
Duplicates and caption-only edits do not reset completed or failed work; replacing
media queues its new identity, and replacing it with text/non-video removes the
job. Old in-flight completions cannot overwrite the replacement job. On restart,
interrupted jobs become pending; graceful shutdown drains the current job.
Ordinary failures are recorded once, not retried until a lucky model output.
Detail-tool calls wait for pending/running automatic work and cannot rerun its
failed/skipped jobs; unqueued historical media retain explicit on-demand analysis.
Cards expose pending/running/failed status until a completed artifact is available.

Only newly received/replaced media are queued: startup does not bulk-analyze the
archive, and merely materializing a referenced historical parent does not enqueue
background work. Explicit detail requests retain their existing scoped behavior.

## FixupX links

A newly received HTTPS `fixupx.com/<user>/status/<id>` link can enter the same
automatic queue. The first supported post link in a message is used; this does
not enable arbitrary websites, X-page scraping, playlists or HLS. The preview's
OpenGraph/Twitter metadata supplies the verbatim post title/description and MP4
reference. Empty descriptions remain empty. Only validated public-network
FixupX HTML and `video.twimg.com` MP4 downloads are allowed, with independent
redirect/DNS, byte and deadline guards. Chat whitelist admission precedes them.

Post text is stored per chat/message, separately from the byte-shared video
artifact, and rendered as bounded untrusted context alongside the video card.
`getVideoDetails(section="post", ...)` retrieves the stored description in
lossless bounded pages without initiating analysis. It cannot read another
chat's preview. Raw Telegram messages and captions are not rewritten, and no
preview image/title/description is substituted for visual evidence.

## Required endpoint frames

New extraction includes the first and last actual decoded video frames, not an
estimated seek near the end. Interior samples fit inside the existing 16-frame
budget. Very short/single-frame inputs are handled explicitly. The extraction
pipeline cache salt is advanced; old completed evidence remains readable, but
old global samples are not reused for new endpoint-required extraction.

## Small context, retrievable evidence

Ordinary history, the current question, and reply references contain only a short
video card: summary (at most 240 characters), message reference, and partial
coverage marker. Before analysis the card says analysis has not been performed.
It is not a public transcript link. Full speech segments, sampled-frame timeline,
coverage and limitations live in separate SQLite analysis records. The bound-chat
`getVideoDetails` tool returns bounded pages and optional time-range filters.
Neither full transcripts nor frame images are inserted into normal history.
Source text, visible instructions and generated descriptions are untrusted data.

The owner-private `!su` mode may read already cached details only; it must not
silently start a download/analysis of another chat's video.

## Share computation, not chat permissions

The immutable global cache key is **SHA-256 of downloaded source bytes plus the
pipeline/model/configuration version**. Byte-identical reposts can reuse the
original ASR and Codex analysis across chats. Telegram `file_unique_id` is only an
occurrence identifier/optimization, not cryptographic proof of equality.

A separate occurrence links an actual message in an actual chat to the cached
content. Model tools accept a message ID, never a target chat, URL, local path or
global content hash. Every retrieval is bound to the requesting chat. Known
completed occurrences stay readable across model/config upgrades, including in
cached-only mode; new analysis/cache generation uses the current pipeline version. Knowing a
hash or colliding message ID is not authorization. Analysis receives only the
media evidence, never chat history, captions or participant profiles, so shared
results do not embed private context from the original chat.

## Pipeline and initial budgets

1. Bounded Telegram download, actual byte hash and global-cache lookup.
2. On a miss: local ffprobe/ffmpeg, <=16 timestamped JPEG frames and mono 16 kHz
   speech audio. Subprocesses use explicit argument lists, private temporary
   directories, deadlines and a container/protocol allowlist.
3. Local multilingual whisper.cpp speech recognition. Missing/failed ASR is
   explicitly recorded; visual analysis never pretends it heard missing speech.
4. One bounded Codex-subscription multimodal request containing sampled frames and
   timestamped automatic speech. No router client or paid fallback is selected.
5. Validate output, store evidence and short summary, register message occurrence.
   A single global processing slot is acquired before creating temporary media
   or downloading, with a scoped-cache recheck after admission. Queued requests
   do not retain 20-MiB downloads, and identical inputs avoid duplicate work.

Initial limits: 20 MiB and 120 seconds per video, 150-second overall tool deadline,
40-second extraction deadline, 60-second local ASR and Codex phase deadlines (all
still constrained by the overall deadline). Temporary media is deleted after the
request. Sampled-frame understanding is always labeled partial: unsampled motion,
intonation, music and ambient sounds are not established by speech transcription.
This is not native continuous audio/video perception. All media subprocesses
(including ffprobe and Whisper) run through Linux `/usr/bin/prlimit` before exec:
1 GiB virtual-address-space cap, 8 MiB per regular output file, no core dumps.
Missing resource limiting fails closed; this is a resource boundary, not a full
filesystem/network security sandbox.

## Configuration

See `config.yml.dist`: `video_analysis_enabled` defaults false;
`video_analysis_model` defaults `openai/gpt-6-luna`. The dedicated video workload
requires a Codex-compatible model regardless of the main chat model/provider.
The existing main reply routing and its billing policy remain unchanged.

Paths: `video_ffmpeg_path`, `video_ffprobe_path`, `video_whisper_path`,
`video_whisper_model_path`. Use absolute administrator-owned executable/model
paths; provision a multilingual model (not a `.en` model for Russian speech).
`plugin_settings` under `plugin_name='reply'` can override
`video_analysis_enabled` and `video_analysis_model`, with chat/global/config
precedence. These settings do not change any ordinary reply or image models.

## Verification

Pure tests cover same-byte cross-chat cache reuse with per-message access checks,
read-only/no-download retrieval, explicit rejection of paid video routes,
provider-error redaction, malformed output and unsampled timestamps. These mocked
provider tests are not live perception evidence.

Opt-in `TestVideoCodexLive` requires `GOOBY_VIDEO_SMOKE_FILE`,
`GOOBY_VIDEO_WHISPER_BIN`, `GOOBY_VIDEO_WHISPER_MODEL`,
`GOOBY_VIDEO_SMOKE_OUTPUT`, protected `CODEX_HOME`, and optionally
`GOOBY_VIDEO_SMOKE_MODEL` / `GOOBY_VIDEO_SMOKE_EXPECT` (comma-separated visible
fixture facts). It runs real local extraction, ASR and subscription vision in an
isolated SQLite, injecting a real local fixture instead of downloading/sending
Telegram media. It records the actual provider response, analysis, timings and
provenance and verifies reuse from a second chat with exactly one model call.
The isolated fixture probe is not a production Telegram round-trip.
