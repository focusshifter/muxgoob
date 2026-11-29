package spotify

import (
	"database/sql"
	"log"
	"strings"

	"github.com/focusshifter/muxgoob/database"
	"github.com/focusshifter/muxgoob/registry"
)

const (
	SpotifyReactionPromptKey    = "reaction_prompt"
	SpotifyAssessmentPromptKey  = "assessment_prompt"
	SpotifyReviewJudgePromptKey = "review_judge_prompt"
	SpotifyReviewPromptKey      = "review_prompt"
)

type spotifyReviewPrompts struct {
	reaction, assessment, judge, direct string
}

func nonblankSpotifyPrompt(value, fallback string) string {
	if strings.TrimSpace(value) != "" {
		return value
	}
	return fallback
}

// Resolve trusted admin text once, in one DB read snapshot, before research or
// generation. Blank overrides inherit from the next scope, not a blank prompt.
func spotifyReviewPromptsForChat(chatID *int64) spotifyReviewPrompts {
	global, chat := map[string]string{}, map[string]string{}
	if database.DB != nil {
		rows, err := database.DB.Query(`SELECT chat_id,key,value FROM plugin_settings WHERE plugin_name = ? AND (chat_id IS NULL OR chat_id = ?) AND key IN (?,?,?,?) ORDER BY id`, SpotifyPluginName, chatID, SpotifyReactionPromptKey, SpotifyAssessmentPromptKey, SpotifyReviewJudgePromptKey, SpotifyReviewPromptKey)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var scope sql.NullInt64
				var key, value string
				if err = rows.Scan(&scope, &key, &value); err != nil {
					break
				}
				if scope.Valid {
					chat[key] = value
				} else {
					global[key] = value
				}
			}
			if err == nil {
				err = rows.Err()
			}
		}
		if err != nil {
			log.Printf("[spotify] Error reading review prompts: %v", err)
			global, chat = map[string]string{}, map[string]string{}
		}
	}
	resolve := func(key, configured, embedded string) string {
		return nonblankSpotifyPrompt(chat[key], nonblankSpotifyPrompt(global[key], nonblankSpotifyPrompt(configured, embedded)))
	}
	return spotifyReviewPrompts{
		reaction:   resolve(SpotifyReactionPromptKey, registry.Config.SpotifyReactionPrompt, defaultSpotifyReactionPrompt),
		assessment: resolve(SpotifyAssessmentPromptKey, registry.Config.SpotifyAssessmentPrompt, defaultSpotifyAssessmentPrompt),
		judge:      resolve(SpotifyReviewJudgePromptKey, registry.Config.SpotifyReviewJudgePrompt, spotifyReviewJudgeInstructions),
		direct:     resolve(SpotifyReviewPromptKey, registry.Config.SpotifyReviewPrompt, defaultSpotifyReviewPrompt),
	}
}
