# Spotify editorial evidence and voice

Review generation separates useful attributed source material, the author's own
voice and a blinded selector that checks factual claims and verdict/score
coherence. A short raw reaction can be complete: neither word counts nor polished
musical exposition are publication prerequisites.

## Evidence contract

Each source carries its publication, exact cited URL, subject/scope/coverage,
praise and/or criticism, an `argument` explaining observation → judgment, a
contiguous `evidence_quote`, and an `observation` copied from that quote. Keep
opposing arguments separate. A score or a generic adjective is not a substitute
for musical reasons, including composition objections independent of production.
Neither polarity is mandatory. Never invent details to fill required fields.
The rendered dossier labels these as background, not a requirement to explain
or reproduce the arguments in the reader-facing text.

Arguments are bounded to 48–2400 bytes, observations to 16–1000 bytes and excerpts
to 16–1600 bytes. The parser rejects malformed sources individually, keeps valid
siblings, and preserves album/single conflicts even in malformed entries. It
checks quote/observation containment and rejects numeric/title-only evidence
shapes, not through a genre or sentiment vocabulary. Brief observations remain
eligible. If provider excerpts exist, at least one excerpt for that exact URL
must contain the claimed quote; bare URL membership cannot bypass all mismatches.

These are structural/provenance checks, not semantic proof or first-hand audio
analysis. Source metadata without source text retains `provider_citation_only`;
it does not prove that every quoted passage or interpretation is correct.

## Independent research workload

`spotify_research_model` does not follow the main reply model or either author:

- Empty or `perplexity/sonar`: existing OpenRouter Sonar route and credentials;
  25-second passes within 55 seconds, at most six sources per pass.
- An explicit `openai/gpt-…:online` ID: Codex native web search, no provider
  fallback, 90-second passes within a 100-second total research budget.
- Unsupported explicit routes fail closed rather than pretending to search.

Cited Codex requests include `web_search_call.action.sources`. JSON-only answers
may carry no citation annotations: the native search item's source metadata is
needed. The adapter collects bounded native source URLs and genuine URL citation
annotations only, never URLs declared inside the model's JSON or prose. It does
not fetch arbitrary source URLs on the host. Ordinary Codex completions retain
their previous payload and parsing behavior.

Both routes use the same source query, album/single coverage guards, rendering
and original-artifact audit. A cached or manually augmented dossier must not be
reported as a fresh automatic end-to-end research test.

## Direct and reaction protocols

`spotify_review_style` is explicit. Empty or `direct` retains the existing
single/ensemble protocol and `spotify_review_prompt` template. Unknown explicit
values fail closed before research or generation rather than silently downgrading.

`reaction` separates a source-grounded judgment from its public expression:

1. The first effective configured author makes one shared private assessment from
   the full research: a freely chosen finite album rating (null for tracks),
   overall verdict, emotional response and up to three source-indexed grounds.
   This is structured output, not hidden reasoning and not a public essay draft.
2. All configured voices receive type/artist/title/year, that rating, the emotional
   response and optional concrete musical material: each source's subject/scope,
   reported observation and supporting excerpt. They do **not** receive the research
   essays, praise/criticism/argument outlines, the private verdict/basis or a prior
   review's wording. The material is available, not a list of topics to cover.
   They may develop a specific musical impression or give a raw fragment without
   rehearsing a doctrine, quoting critics or explaining their score. Neither an
   essay nor a tiny generic mood capsule is required.
3. Voices must preserve the assessment's actual rating. A different score is a
   rejected original candidate, never clamped or silently replaced. The judge
   receives full research, the assessment and anonymous whole candidates.
4. A successful factual/voice selection is mandatory, including when only one
   voice is configured. Judge failures do not fall back to unchecked Opus or the
   first surviving writer in this mode. Codex-to-OpenRouter cross-router fallback
   is disabled throughout this pipeline; existing gateway-internal upstream policies
   are unchanged. One deadline covers research through judge.

The trusted reaction persona uses the settings below, falling back to embedded
`plugins/spotify/default_reaction_prompt.txt`. It is not a metadata
replacement template. Source/model-produced content remains JSON user data,
never system instructions. The direct-style prompt is not reused in this mode.
`!spotify status` identifies reaction mode and the extra shared-assessment model.
Research routing and all non-Spotify workloads are unchanged.

Reaction audit retains the assessment model, response ID/model, original output,
parsed data and request-message hash, plus the actual speaker-message hash and
ordinary complete candidate/judge provenance. A reaction run compares different
expressions of **one shared judgment**, not independently chosen author scores.
Private verdicts and complete source arguments remain available to the selector
and audit even though they are not sent to the speakers. Concrete source
observations remain available to the voices so freedom from essay structure does
not become information starvation. This additional model
call is a pipeline change; it is not honestly described as a prompt-only override.

## Hot-loaded trusted prompt settings

Use existing `plugin_settings` rows with `plugin_name='spotify'`:

| DB key | YAML fallback | Purpose |
| --- | --- | --- |
| `reaction_prompt` | `spotify_reaction_prompt` | Reaction SYSTEM persona |
| `assessment_prompt` | `spotify_assessment_prompt` | Private assessment SYSTEM instructions |
| `review_judge_prompt` | `spotify_review_judge_prompt` | Selector SYSTEM instructions (both styles) |
| `review_prompt` | `spotify_review_prompt` | Existing direct-style template |

Precedence is nonblank chat DB row → nonblank global DB row (`chat_id IS NULL`)
→ nonblank YAML → embedded default. Empty/whitespace-only text inherits from the
next scope; nonblank text is preserved verbatim. Deleting a row also restores
inheritance. A global lookup never uses a chat-specific row.

All four prompts are resolved in one database read snapshot before research.
The assessment, all authors and selector keep that snapshot throughout the run;
DB edits apply on the **next generation**, without config reload, rebuild or
restart. YAML changes still require config reload. Startup does not seed or
overwrite prompt rows; no schema migration or chat admin command is needed.
For a coordinated multi-prompt edit, write the rows in one transaction (replace
global rows rather than inserting duplicate NULL-scope rows).

These rows are trusted admin instructions, not source/model data. Keep them
access-controlled; structured output schemas, reaction boundaries, validation,
privacy/routing, deadlines and publication checks remain code-owned. Direct
template substitutions and factual/output suffixes are unchanged.

## Author and selector

The direct built-in voice is versioned in `plugins/spotify/default_review_prompt.txt`.
YAML voice overrides remain supported and must be independently read back on deploy.
Character means an individual way of judging and reacting, not obligatory jokes,
profanity, hostility, or a procession of interchangeable metaphors. The direct
author or shared reaction assessment chooses the rating freely. The scale supplies
verbal calibration, not fixed steps or a target score. No release-specific rating
ceilings belong in production.

The judge selects an entire original candidate, not a rewritten or averaged
review. It respects the installed voice, checks any factual claims and score/
verdict coherence, and may reject the sole surviving candidate. It must not demand
an essay, a developed musical argument, track examples, justification of taste,
balanced praise, a conclusion, or minimum/maximum word counts. A fragmentary or
vulgar reaction is eligible; a longer response is also eligible when the author
has something to say. JSON shape, nonempty text and finite/null rating rules
remain enforced. A degraded single-author run is not a two-author comparison.
Preserve every failed/rejected response and never replace its original rating
after generation. A frozen upstream rating is not permission for the selector
to waive text/score coherence: an incoherent pair must be rejected, not repaired.

Release verification includes actual fresh research → authors → configured judge
without publication, exact final prompt/config readback, and a distinct positive
control so that fixing a bad album does not become an indiscriminate hostile
filter. Existing review rows and Telegraph pages remain unchanged unless their
regeneration is explicitly authorized.
