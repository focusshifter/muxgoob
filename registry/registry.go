package registry

import (
	"context"
	"log"
	"os"
	"reflect"
	"strings"
	"time"

	"gopkg.in/yaml.v2"

	"github.com/tucnak/telebot"
)

// Plugins contains a list of loaded plugins
var Plugins = map[string]MuxPlugin{}
var Bot *BotWrapper
var Config Configuration

var defaultDispatcher = NewDispatcher(func() map[string]MuxPlugin { return Plugins }, 16, 128)

// MuxPlugin is a basic plugin interface
type MuxPlugin interface {
	Start(interface{})
	Process(message *telebot.Message)
}

// ShutdownPlugin is optionally implemented by plugins that own background workers.
type ShutdownPlugin interface {
	Shutdown(context.Context)
}

type Trigger struct {
	Usernames []string
	Chance    int
	Reply     string
}

type NametriggerPluginConfig struct {
	Triggers []Trigger `yaml:"triggers"`
}

// Configuration stores a struct loaded from config.yml
type BirthdayConfig struct {
	ChatID int64             `yaml:"chat_id"`
	Users  map[string]string `yaml:"users"`
}

type TwitchStreamConfig struct {
	ChatID          int64    `yaml:"chat_id"`
	TwitchUsernames []string `yaml:"twitch_usernames"`
}

type ChatGptConfigPerChat struct {
	ChatID       int64  `yaml:"chat_id"`
	SystemPrompt string `yaml:"system_prompt"`
}

// SelfPromptConfig holds configuration for the self-updating prompt plugin
type SelfPromptConfig struct {
	Enabled         bool    `yaml:"enabled"`
	MessageInterval int64   `yaml:"message_interval"`
	DisabledChats   []int64 `yaml:"disabled_chats"`
}

// SpotifyConfig holds configuration for the Spotify plugin
type SpotifyConfig struct {
	ClientID     string `yaml:"client_id"`
	ClientSecret string `yaml:"client_secret"`
}

type Configuration struct {
	TelegramKey                  string                  `yaml:"telegram_key"`
	ReplyTechLink                string                  `yaml:"reply_tech_link"`
	NametriggerConfig            NametriggerPluginConfig `yaml:"nametrigger"`
	Birthdays                    []BirthdayConfig        `yaml:"birthdays"`
	TimeZone                     string                  `yaml:"time_zone"`
	TimeLoc                      *time.Location
	DupeIgnoredDomains           []string               `yaml:"dupe_ignored_domains"`
	TwitchAPIKey                 string                 `yaml:"twitch_api_key"`
	TwitchAPISecret              string                 `yaml:"twitch_api_secret"`
	TwitchStreams                []TwitchStreamConfig   `yaml:"twitch_streams"`
	OpenaiApiKey                 string                 `yaml:"openai_api_key"`
	ChatGptUseHistory            bool                   `yaml:"chat_gpt_use_history"`
	ChatGptSystemPrompt          string                 `yaml:"chat_gpt_system_prompt"`
	ChatGptConfigPerChat         []ChatGptConfigPerChat `yaml:"chat_gpt_config_per_chat"`
	ChatGptUserPrompt            string                 `yaml:"chat_gpt_user_prompt"`
	ChatGptHistoryDepth          int                    `yaml:"chat_gpt_history_depth"`
	OpenrouterApiKey             string                 `yaml:"openrouter_api_key"`
	OrcarouterApiKey             string                 `yaml:"orcarouter_api_key"`
	AllmodelsApiKey              string                 `yaml:"allmodels_api_key"`
	OwnerUserID                  int64                  `yaml:"owner_user_id"`
	OwnerUsername                string                 `yaml:"owner_username"`
	AiProvider                   string                 `yaml:"ai_provider"`
	AiModel                      string                 `yaml:"ai_model"`
	ImageAiModel                 string                 `yaml:"image_ai_model"`
	ImageVisionModel             string                 `yaml:"image_vision_model"`
	ImageAiProvider              string                 `yaml:"image_ai_provider"`
	ImageAiSize                  string                 `yaml:"image_ai_size"`
	ImagePromptProvider          string                 `yaml:"image_prompt_provider"`
	ImagePromptModel             string                 `yaml:"image_prompt_model"`
	ImagePromptMode              string                 `yaml:"image_prompt_mode"`
	ImageMetadataEnabled         *bool                  `yaml:"image_metadata_enabled"`
	ImageMetadataMaxPerMinute    int                    `yaml:"image_metadata_max_per_minute"`
	VideoAnalysisEnabled         bool                   `yaml:"video_analysis_enabled"`
	VideoAnalysisModel           string                 `yaml:"video_analysis_model"`
	VideoFFmpegPath              string                 `yaml:"video_ffmpeg_path"`
	VideoFFprobePath             string                 `yaml:"video_ffprobe_path"`
	VideoWhisperPath             string                 `yaml:"video_whisper_path"`
	VideoWhisperModelPath        string                 `yaml:"video_whisper_model_path"`
	SelfPromptConfig             SelfPromptConfig       `yaml:"selfprompt"`
	SpotifyConfig                SpotifyConfig          `yaml:"spotify"`
	SpotifyReviewPrompt          string                 `yaml:"spotify_review_prompt"`
	SpotifyReviewStyle           string                 `yaml:"spotify_review_style"`
	SpotifyReactionPrompt        string                 `yaml:"spotify_reaction_prompt"`
	SpotifyAssessmentPrompt      string                 `yaml:"spotify_assessment_prompt"`
	SpotifyReviewJudgePrompt     string                 `yaml:"spotify_review_judge_prompt"`
	SpotifyResearchModel         string                 `yaml:"spotify_research_model"`
	SpotifyReviewMicroblogAuth   string                 `yaml:"spotify_review_microblog_auth"`
	SpotifyReviewCandidateModels []string               `yaml:"spotify_review_candidate_models"`
	SpotifyReviewJudgeModel      string                 `yaml:"spotify_review_judge_model"`
	SpotifyReviewTimeoutSeconds  int                    `yaml:"spotify_review_timeout_seconds"`
	SpotifyReviewAuditDir        string                 `yaml:"spotify_review_audit_dir"`
}

// LoadConfig reads configuration into registry.Config
func LoadConfig(configPath string) {
	source, err := os.ReadFile(configPath)

	if err != nil {
		log.Fatal(err)
	}

	err = yaml.Unmarshal(source, &Config)
	if err != nil {
		log.Fatal(err)
	}

	loc, err := time.LoadLocation(Config.TimeZone)
	if err != nil {
		log.Printf("Invalid time_zone %q; using local timezone %q: %v", Config.TimeZone, time.Local, err)
		loc = time.Local
	}
	Config.TimeLoc = loc

	log.Printf("Loaded config from %s", configPath)
}

// RegisterPlugin
func RegisterPlugin(p MuxPlugin) {
	key := strings.TrimPrefix(reflect.TypeOf(p).String(), "*")

	log.Printf("Registered plugin: %v", key)

	Plugins[key] = p
}

// DispatchMessage queues an incoming or scheduled message. Messages in one chat
// retain their arrival order; different chats and plugins may run concurrently.
func DispatchMessage(message *telebot.Message) {
	if err := DispatchMessageContext(context.Background(), message); err != nil {
		log.Printf("[registry] Message dispatch rejected: %v", err)
	}
}

// DispatchMessageContext queues work with a cancellable capacity wait. Plugin
// handlers that enqueue more work must bound this wait to avoid a full-queue
// deadlock while they themselves hold the current chat/worker.
func DispatchMessageContext(ctx context.Context, message *telebot.Message) error {
	return defaultDispatcher.DispatchContext(ctx, message)
}

// Shutdown stops plugins that own background workers and waits for in-flight
// message handlers before databases are closed.
func Shutdown(ctx context.Context) {
	plugins := make([]MuxPlugin, 0, len(Plugins))
	for _, plugin := range Plugins {
		plugins = append(plugins, plugin)
	}

	for _, plugin := range plugins {
		if stoppable, ok := plugin.(ShutdownPlugin); ok {
			stoppable.Shutdown(ctx)
		}
	}

	if err := defaultDispatcher.Shutdown(ctx); err != nil {
		log.Printf("[registry] Shutdown deadline reached with message handlers still running: %v", err)
	} else {
		log.Printf("[registry] Drained in-flight message handlers")
	}
}
