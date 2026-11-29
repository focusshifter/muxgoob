package spotify

import _ "embed"

// The default voice is versioned alongside the research and editorial contract.
// Deployments may still supply their own spotify_review_prompt override.
//
//go:embed default_review_prompt.txt
var defaultSpotifyReviewPrompt string
