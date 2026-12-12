package admin

import (
	"database/sql"
	"fmt"
	"strconv"
	"strings"

	"github.com/focusshifter/muxgoob/internal/aiprovider"
	"github.com/tucnak/telebot"

	"github.com/focusshifter/muxgoob/database"
	"github.com/focusshifter/muxgoob/internal/openaicodex"
	"github.com/focusshifter/muxgoob/plugins/promptmgr"
	selfpromptplugin "github.com/focusshifter/muxgoob/plugins/selfprompt"
	"github.com/focusshifter/muxgoob/plugins/spotify"
	"github.com/focusshifter/muxgoob/registry"
)

type AdminPlugin struct{}

func init() {
	registry.RegisterPlugin(&AdminPlugin{})
}

func (p *AdminPlugin) Start(config interface{}) {}

func (p *AdminPlugin) Process(message *telebot.Message) {
	if message == nil || message.Chat == nil || message.Sender == nil {
		return
	}
	if parts := strings.Fields(message.Text); len(parts) > 0 && parts[0] == "!whitelist" {
		p.handleWhitelist(message)
		return
	}
	// Only process private messages from the owner
	if !registry.IsPrivateOwnerMessage(message) {
		return
	}

	// Process AI provider and model commands
	if strings.HasPrefix(message.Text, "!ai ") {
		p.handleAiCommands(message)
		return
	}

	// Process Spotify commands
	if strings.HasPrefix(message.Text, "!spotify ") {
		p.handleSpotifyCommands(message)
		return
	}

	// Check for !list command
	if message.Text == "!list" {
		bot := registry.Bot

		// Query all chats from the database
		rows, err := database.DB.Query(`
			SELECT id, type, title, username, first_name, last_name
			FROM chats
			ORDER BY COALESCE(title, username, first_name || ' ' || last_name) ASC
		`)
		if err != nil {
			bot.Send(message.Chat, "Error querying chats: "+err.Error())
			return
		}
		defer rows.Close()

		var chats []string
		for rows.Next() {
			var (
				id                                             int64
				chatType, title, username, firstName, lastName string
			)
			if err := rows.Scan(&id, &chatType, &title, &username, &firstName, &lastName); err != nil {
				bot.Send(message.Chat, "Error scanning chat row: "+err.Error())
				return
			}

			chatName := title
			if chatName == "" {
				if chatType == "private" {
					chatName = username
					if chatName == "" {
						chatName = strings.TrimSpace(fmt.Sprintf("%s %s", firstName, lastName))
					}
				}
			}

			chats = append(chats, fmt.Sprintf("Chat: %s (ID: %d, Type: %s)", chatName, id, chatType))
		}

		if len(chats) == 0 {
			bot.Send(message.Chat, "No chats found in database")
			return
		}

		// Send the list of chats
		response := "List of chats:\n\n" + strings.Join(chats, "\n")
		bot.Send(message.Chat, response)
		return
	}
}

// handleAiCommands processes commands related to AI provider and model settings
func (p *AdminPlugin) handleAiCommands(message *telebot.Message) {
	bot := registry.Bot
	parts := strings.Split(message.Text, " ")

	if len(parts) < 2 {
		bot.Send(message.Chat, "Usage:\n!ai chat <chat_id> (effective settings plus global/chat origins)\n!ai provider [openrouter|orcarouter|allmodels|openai|openai-codex] [chat_id]\n!ai provider image [openai-codex|openrouter|orcarouter] [chat_id]\n!ai provider image-prompt [openai-codex|openrouter|orcarouter|allmodels] [chat_id]\n!ai model reply <model_name> [chat_id] (aliases: chat, main)\n!ai model image|vision|image-prompt|selfprompt|spotify <model_name> [chat_id]\n!ai model <target> global <chat_id> (or reset)\n!ai model <model_name> [chat_id] (legacy reply alias)\n!ai image size <WIDTHxHEIGHT|auto> [chat_id]\n!ai image-prompt mode [off|direct|fallback] [chat_id]\n!ai images enable|disable|status <chat_id>\n!ai get [chat_id]\nCodex reasoning: append :none|:minimal|:low|:medium|:high|:xhigh|:max to a GPT model, optionally with :online, e.g. !ai model openai/gpt-6.3-astra:medium:online. Without an effort suffix the provider default applies; supported efforts depend on the model.\nWith openai-codex: OpenAI GPT uses Codex; non-OpenAI IDs use OrcaRouter. Optional allmodels:<model> / orcarouter:<model> / openrouter:<model> overrides only that model; native orcarouter/auto remains intact. AllModels uses its own allmodels_api_key, requires ZDR upstreams, and supports text/tools/vision, not image generation.")
		return
	}

	switch parts[1] {
	case "chat":
		if len(parts) != 3 {
			bot.Send(message.Chat, "Usage: !ai chat <chat_id>")
			return
		}
		chatID, err := strconv.ParseInt(parts[2], 10, 64)
		if err != nil {
			bot.Send(message.Chat, "Invalid chat_id")
			return
		}
		response, err := formatAiChatSettings(chatID)
		if err != nil {
			bot.Send(message.Chat, fmt.Sprintf("Error reading AI settings for chat %d: %v", chatID, err))
			return
		}
		bot.Send(message.Chat, response)

	case "provider":
		if len(parts) >= 3 && parts[2] == "image-prompt" {
			if len(parts) < 4 {
				bot.Send(message.Chat, "Usage: !ai provider image-prompt [openai-codex|openrouter|orcarouter|allmodels] [chat_id]")
				return
			}
			provider := parts[3]
			if !(aiprovider.IsImageProvider(provider) || provider == aiprovider.AllModels) {
				bot.Send(message.Chat, "Invalid image prompt provider. Use 'openai-codex', 'openrouter', 'orcarouter', or 'allmodels'")
				return
			}
			var chatID *int64
			if len(parts) >= 5 {
				if parsedID, err := strconv.ParseInt(parts[4], 10, 64); err == nil {
					chatID = &parsedID
				}
			}
			if err := registry.SetImagePromptProvider(chatID, provider); err != nil {
				bot.Send(message.Chat, fmt.Sprintf("Error setting image prompt provider: %v", err))
				return
			}
			if chatID != nil {
				bot.Send(message.Chat, fmt.Sprintf("Image prompt provider for chat %d set to: %s", *chatID, provider))
			} else {
				bot.Send(message.Chat, fmt.Sprintf("Global image prompt provider set to: %s", provider))
			}
			return
		}
		if len(parts) >= 3 && parts[2] == "image" {
			if len(parts) < 4 {
				bot.Send(message.Chat, "Usage: !ai provider image [openai-codex|openrouter|orcarouter] [chat_id]")
				return
			}
			provider := parts[3]
			if !aiprovider.IsImageProvider(provider) {
				bot.Send(message.Chat, "Invalid image provider. Use 'openai-codex', 'openrouter', or 'orcarouter'")
				return
			}
			var chatID *int64
			if len(parts) >= 5 {
				parsedID, err := strconv.ParseInt(parts[4], 10, 64)
				if err == nil {
					chatID = &parsedID
				}
			}
			if err := registry.SetImageAiProvider(chatID, provider); err != nil {
				bot.Send(message.Chat, fmt.Sprintf("Error setting image provider: %v", err))
				return
			}
			if chatID != nil {
				bot.Send(message.Chat, fmt.Sprintf("Image provider for chat %d set to: %s", *chatID, provider))
			} else {
				bot.Send(message.Chat, fmt.Sprintf("Global image provider set to: %s", provider))
			}
			return
		}
		var chatID *int64
		if len(parts) >= 4 {
			parsedID, err := strconv.ParseInt(parts[3], 10, 64)
			if err == nil {
				chatID = &parsedID
			}
		}
		if len(parts) < 3 {
			bot.Send(message.Chat, "Please specify a provider (openrouter, orcarouter, allmodels, openai, or openai-codex)")
			return
		}

		provider := parts[2]
		if !aiprovider.IsChatProvider(provider) {
			bot.Send(message.Chat, "Invalid provider. Use 'openrouter', 'orcarouter', 'allmodels', 'openai', or 'openai-codex'")
			return
		}

		err := registry.SetAiProvider(chatID, provider)
		if err != nil {
			bot.Send(message.Chat, fmt.Sprintf("Error setting AI provider: %v", err))
			return
		}

		if chatID != nil {
			bot.Send(message.Chat, fmt.Sprintf("AI provider for chat %d set to: %s", *chatID, provider))
		} else {
			bot.Send(message.Chat, fmt.Sprintf("Global AI provider set to: %s", provider))
		}

	case "model":
		if p.handleNamedModelCommand(message, parts) {
			return
		}
		if len(parts) < 3 {
			bot.Send(message.Chat, "Please specify a model name")
			return
		}
		if parts[2] == "global" || parts[2] == "reset" {
			if len(parts) < 4 {
				bot.Send(message.Chat, "Usage: !ai model global <chat_id>")
				return
			}
			chatID, err := strconv.ParseInt(parts[3], 10, 64)
			if err != nil {
				bot.Send(message.Chat, "Please specify a valid chat ID")
				return
			}
			if err := registry.ClearAiModelOverride(chatID); err != nil {
				bot.Send(message.Chat, fmt.Sprintf("Error clearing AI model override: %v", err))
				return
			}
			bot.Send(message.Chat, fmt.Sprintf("AI model override for chat %d cleared; it now uses the global model: %s", chatID, registry.GetAiModel(nil)))
			return
		}
		if parts[2] == "image-prompt" {
			if len(parts) < 4 {
				bot.Send(message.Chat, "Please specify an image prompt model name")
				return
			}
			var chatID *int64
			if len(parts) >= 5 {
				if parsedID, err := strconv.ParseInt(parts[4], 10, 64); err == nil {
					chatID = &parsedID
				}
			}
			model := parts[3]
			if err := registry.SetImagePromptModel(chatID, model); err != nil {
				bot.Send(message.Chat, fmt.Sprintf("Error setting image prompt model: %v", err))
				return
			}
			if chatID != nil {
				bot.Send(message.Chat, fmt.Sprintf("Image prompt model for chat %d set to: %s", *chatID, model))
			} else {
				bot.Send(message.Chat, fmt.Sprintf("Global image prompt model set to: %s", model))
			}
			return
		}
		if parts[2] == "selfprompt" {
			if len(parts) < 4 {
				bot.Send(message.Chat, "Please specify a selfprompt model name")
				return
			}
			var chatID *int64
			if len(parts) >= 5 {
				parsedID, err := strconv.ParseInt(parts[4], 10, 64)
				if err == nil {
					chatID = &parsedID
				}
			}
			model := parts[3]
			err := selfpromptplugin.SetModel(chatID, model)
			if err != nil {
				bot.Send(message.Chat, fmt.Sprintf("Error setting selfprompt model: %v", err))
				return
			}
			if chatID != nil {
				bot.Send(message.Chat, fmt.Sprintf("Selfprompt model for chat %d set to: %s", *chatID, model))
			} else {
				bot.Send(message.Chat, fmt.Sprintf("Global selfprompt model set to: %s", model))
			}
			return
		}
		if parts[2] == "vision" {
			if len(parts) < 4 {
				bot.Send(message.Chat, "Please specify a vision model name")
				return
			}
			var chatID *int64
			if len(parts) >= 5 {
				if parsedID, err := strconv.ParseInt(parts[4], 10, 64); err == nil {
					chatID = &parsedID
				}
			}
			model := parts[3]
			if err := registry.SetImageVisionModel(chatID, model); err != nil {
				bot.Send(message.Chat, fmt.Sprintf("Error setting vision model: %v", err))
				return
			}
			if chatID != nil {
				bot.Send(message.Chat, fmt.Sprintf("Vision model for chat %d set to: %s", *chatID, model))
			} else {
				bot.Send(message.Chat, fmt.Sprintf("Global vision model set to: %s", model))
			}
			return
		}
		if parts[2] == "image" {
			if len(parts) < 4 {
				bot.Send(message.Chat, "Please specify an image model name")
				return
			}
			var chatID *int64
			if len(parts) >= 5 {
				parsedID, err := strconv.ParseInt(parts[4], 10, 64)
				if err == nil {
					chatID = &parsedID
				}
			}
			model := parts[3]
			err := registry.SetImageAiModel(chatID, model)
			if err != nil {
				bot.Send(message.Chat, fmt.Sprintf("Error setting image model: %v", err))
				return
			}
			if chatID != nil {
				bot.Send(message.Chat, fmt.Sprintf("Image model for chat %d set to: %s", *chatID, model))
			} else {
				bot.Send(message.Chat, fmt.Sprintf("Global image model set to: %s", model))
			}
			return
		}

		var chatID *int64
		if len(parts) >= 4 {
			parsedID, err := strconv.ParseInt(parts[3], 10, 64)
			if err == nil {
				chatID = &parsedID
			}
		}

		model := parts[2]
		err := registry.SetAiModel(chatID, model)
		if err != nil {
			bot.Send(message.Chat, fmt.Sprintf("Error setting AI model: %v", err))
			return
		}

		if chatID != nil {
			bot.Send(message.Chat, fmt.Sprintf("AI model for chat %d set to: %s", *chatID, model))
		} else {
			bot.Send(message.Chat, fmt.Sprintf("Global AI model set to: %s", model))
		}

	case "image":
		if len(parts) < 4 || parts[2] != "size" {
			bot.Send(message.Chat, "Usage: !ai image size <WIDTHxHEIGHT|auto> [chat_id]")
			return
		}
		size, err := normalizeImageSizeSetting(parts[3])
		if err != nil {
			bot.Send(message.Chat, "Invalid image size. Use positive WIDTHxHEIGHT, for example 2048x2048, or 'auto'")
			return
		}
		var chatID *int64
		if len(parts) >= 5 {
			if parsedID, parseErr := strconv.ParseInt(parts[4], 10, 64); parseErr == nil {
				chatID = &parsedID
			}
		}
		if err := registry.SetImageAiSize(chatID, size); err != nil {
			bot.Send(message.Chat, fmt.Sprintf("Error setting image size: %v", err))
			return
		}
		shownSize := size
		if shownSize == "" {
			shownSize = "auto"
		}
		if chatID != nil {
			bot.Send(message.Chat, fmt.Sprintf("Image size for chat %d set to: %s", *chatID, shownSize))
		} else {
			bot.Send(message.Chat, fmt.Sprintf("Global image size set to: %s", shownSize))
		}

	case "image-prompt":
		if len(parts) < 3 || parts[2] != "mode" || len(parts) < 4 {
			bot.Send(message.Chat, "Usage: !ai image-prompt mode [off|direct|fallback] [chat_id]")
			return
		}
		mode := parts[3]
		if mode != "off" && mode != "direct" && mode != "fallback" {
			bot.Send(message.Chat, "Invalid image prompt mode. Use 'off', 'direct', or 'fallback'")
			return
		}
		var chatID *int64
		if len(parts) >= 5 {
			if parsedID, err := strconv.ParseInt(parts[4], 10, 64); err == nil {
				chatID = &parsedID
			}
		}
		if err := registry.SetImagePromptMode(chatID, mode); err != nil {
			bot.Send(message.Chat, fmt.Sprintf("Error setting image prompt mode: %v", err))
			return
		}
		if chatID != nil {
			bot.Send(message.Chat, fmt.Sprintf("Image prompt mode for chat %d set to: %s", *chatID, mode))
		} else {
			bot.Send(message.Chat, fmt.Sprintf("Global image prompt mode set to: %s", mode))
		}

	case "images":
		if len(parts) < 4 {
			bot.Send(message.Chat, "Usage:\n!ai images enable <chat_id>\n!ai images disable <chat_id>\n!ai images status <chat_id>")
			return
		}
		targetChatID, err := strconv.ParseInt(parts[3], 10, 64)
		if err != nil {
			bot.Send(message.Chat, "Invalid chat_id")
			return
		}
		switch parts[2] {
		case "enable", "allow", "on":
			if err := registry.SetImageGenerationEnabled(targetChatID, true); err != nil {
				bot.Send(message.Chat, fmt.Sprintf("Error enabling image generation: %v", err))
				return
			}
			bot.Send(message.Chat, fmt.Sprintf("Image generation enabled for chat %d", targetChatID))
		case "disable", "deny", "off":
			if err := registry.SetImageGenerationEnabled(targetChatID, false); err != nil {
				bot.Send(message.Chat, fmt.Sprintf("Error disabling image generation: %v", err))
				return
			}
			bot.Send(message.Chat, fmt.Sprintf("Image generation disabled for chat %d", targetChatID))
		case "status":
			status := "disabled"
			if registry.GetImageGenerationEnabled(targetChatID) {
				status = "enabled"
			}
			bot.Send(message.Chat, fmt.Sprintf("Image generation for chat %d: %s", targetChatID, status))
		default:
			bot.Send(message.Chat, "Unknown images command. Use enable, disable, or status")
		}

	case "get":
		var chatID *int64
		if len(parts) >= 3 {
			parsedID, err := strconv.ParseInt(parts[2], 10, 64)
			if err == nil {
				chatID = &parsedID
			}
		}
		provider := registry.GetAiProvider(chatID)
		model := registry.GetAiModel(chatID)
		imageProvider := registry.GetImageAiProvider(chatID)
		imageModel := registry.GetImageAiModel(chatID)
		visionModel := registry.GetImageVisionModel(chatID)
		imageSize := registry.GetImageAiSize(chatID)
		if imageSize == "" {
			imageSize = "auto"
		}
		imagePromptProvider := registry.GetImagePromptProvider(chatID)
		imagePromptModel := registry.GetImagePromptModel(chatID)
		imagePromptMode := registry.GetImagePromptMode(chatID)
		imageGenerationStatus := "disabled"
		if chatID != nil && registry.GetImageGenerationEnabled(*chatID) {
			imageGenerationStatus = "enabled"
		}
		selfpromptModel := selfpromptplugin.GetModel(chatID)
		if selfpromptModel == "" {
			selfpromptModel = "(default AI model)"
		}

		var response string
		if chatID != nil {
			response = fmt.Sprintf("AI settings for chat %d:\nProvider: %s\nModel: %s\nImage provider: %s\nImage model: %s\nVision model: %s\nImage size: %s\nImage prompt composer: %s / %s (%s)\nImage generation: %s\nSelfprompt model: %s", *chatID, provider, model, imageProvider, imageModel, visionModel, imageSize, imagePromptProvider, imagePromptModel, imagePromptMode, imageGenerationStatus, selfpromptModel)
		} else {
			response = fmt.Sprintf("Global AI settings:\nProvider: %s\nModel: %s\nImage provider: %s\nImage model: %s\nVision model: %s\nImage size: %s\nImage prompt composer: %s / %s (%s)\nImage generation: disabled by default, enable per chat with !ai images enable <chat_id>\nSelfprompt model: %s", provider, model, imageProvider, imageModel, visionModel, imageSize, imagePromptProvider, imagePromptModel, imagePromptMode, selfpromptModel)
		}
		effectiveProvider, effectiveModel, routeErr := aiprovider.Resolve(provider, model)
		if routeErr != nil {
			response += "\nReply route error: " + routeErr.Error()
		} else {
			response += fmt.Sprintf("\nReply route: %s / %s", effectiveProvider, effectiveModel)
		}
		if effectiveProvider == aiprovider.AllModels {
			if strings.TrimSpace(registry.Config.AllmodelsApiKey) == "" {
				response += "\nAllModels auth: missing allmodels_api_key"
			} else {
				response += "\nAllModels auth: key configured (not live-verified); provider ZDR required"
			}
		}
		if effectiveProvider == aiprovider.OrcaRouter {
			if strings.TrimSpace(registry.Config.OrcarouterApiKey) == "" {
				response += "\nOrcaRouter auth: missing orcarouter_api_key"
			} else {
				response += "\nOrcaRouter auth: key configured (not live-verified)"
			}
		}
		if provider == "openai-codex" {
			response += "\nCodex auth: " + openaicodex.NewClient().AuthStatus()
		}

		bot.Send(message.Chat, response)

	default:
		bot.Send(message.Chat, "Unknown AI command. Available commands: provider, model, get")
	}
}

func (p *AdminPlugin) handleNamedModelCommand(message *telebot.Message, parts []string) bool {
	if len(parts) < 3 {
		return false
	}
	target := parts[2]
	if target == "chat" || target == "main" {
		target = "reply"
	}
	type targetSpec struct {
		label, plugin, key string
		set                func(*int64, string) error
		effective          func(*int64) string
	}
	specs := map[string]targetSpec{
		"reply":        {"Reply", registry.ConfigPluginName, registry.AiModelKey, registry.SetAiModel, registry.GetAiModel},
		"image":        {"Image", registry.ConfigPluginName, registry.ImageAiModelKey, registry.SetImageAiModel, registry.GetImageAiModel},
		"vision":       {"Vision", registry.ConfigPluginName, registry.ImageVisionModelKey, registry.SetImageVisionModel, registry.GetImageVisionModel},
		"image-prompt": {"Image prompt", registry.ConfigPluginName, registry.ImagePromptModelKey, registry.SetImagePromptModel, registry.GetImagePromptModel},
		"selfprompt":   {"Selfprompt", selfpromptplugin.PluginName, selfpromptplugin.ModelKey, selfpromptplugin.SetModel, selfpromptplugin.GetModel},
		"spotify":      {"Spotify review", spotify.SpotifyPluginName, spotify.SpotifyReviewModelKey, spotify.SetReviewModel, spotify.GetReviewModel},
	}
	spec, ok := specs[target]
	if !ok {
		return false
	}
	bot := registry.Bot
	if len(parts) < 4 {
		bot.Send(message.Chat, "Usage: !ai model "+target+" <model_name> [chat_id], or !ai model "+target+" global <chat_id>")
		return true
	}
	if parts[3] == "global" || parts[3] == "reset" {
		if len(parts) != 5 {
			bot.Send(message.Chat, "Usage: !ai model "+target+" global <chat_id>")
			return true
		}
		chatID, err := strconv.ParseInt(parts[4], 10, 64)
		if err != nil {
			bot.Send(message.Chat, "Invalid chat_id")
			return true
		}
		var clearErr error
		if target == "spotify" {
			clearErr = spotify.ClearReviewModelOverride(chatID)
		} else {
			clearErr = registry.ClearPluginSettingOverride(chatID, spec.plugin, spec.key)
		}
		if clearErr != nil {
			bot.Send(message.Chat, fmt.Sprintf("Error clearing %s model override: %v", strings.ToLower(spec.label), clearErr))
			return true
		}
		if target == "selfprompt" {
			if err := registry.ClearPluginSettingOverride(chatID, selfpromptplugin.PluginName, "compression_model"); err != nil {
				bot.Send(message.Chat, fmt.Sprintf("Error clearing legacy selfprompt model override: %v", err))
				return true
			}
		}
		chatIDPtr := &chatID
		bot.Send(message.Chat, fmt.Sprintf("%s model override for chat %d cleared; it now uses: %s", spec.label, chatID, modelOrDefault(spec.effective(chatIDPtr))))
		return true
	}
	if len(parts) > 5 {
		bot.Send(message.Chat, "Usage: !ai model "+target+" <model_name> [chat_id]")
		return true
	}
	var chatID *int64
	if len(parts) == 5 {
		parsedID, err := strconv.ParseInt(parts[4], 10, 64)
		if err != nil {
			bot.Send(message.Chat, "Invalid chat_id")
			return true
		}
		chatID = &parsedID
	}
	if target != "image" {
		if err := openaicodex.ValidateConfiguredModelOptions(parts[3]); err != nil {
			bot.Send(message.Chat, fmt.Sprintf("Invalid model options: %v", err))
			return true
		}
	}
	if err := spec.set(chatID, parts[3]); err != nil {
		bot.Send(message.Chat, fmt.Sprintf("Error setting %s model: %v", strings.ToLower(spec.label), err))
		return true
	}
	if chatID == nil {
		bot.Send(message.Chat, fmt.Sprintf("Global %s model set to: %s", strings.ToLower(spec.label), parts[3]))
	} else {
		bot.Send(message.Chat, fmt.Sprintf("%s model for chat %d set to: %s", spec.label, *chatID, parts[3]))
	}
	return true
}

func modelOrDefault(model string) string {
	if strings.TrimSpace(model) == "" {
		return "(default AI model)"
	}
	return model
}

func formatAiChatSettings(chatID int64) (string, error) {
	type setting struct {
		label, plugin, key, configured, effective string
	}
	imageSize := registry.GetImageAiSize(&chatID)
	if imageSize == "" {
		imageSize = "auto"
	}
	selfpromptModel := selfpromptplugin.GetModel(&chatID)
	if selfpromptModel == "" {
		selfpromptModel = "(default AI model)"
	}
	settings := []setting{
		{"AI provider", registry.ConfigPluginName, registry.AiProviderKey, registry.Config.AiProvider, registry.GetAiProvider(&chatID)},
		{"AI model", registry.ConfigPluginName, registry.AiModelKey, registry.Config.AiModel, registry.GetAiModel(&chatID)},
		{"Image generation", registry.ConfigPluginName, registry.ImageGenerationEnabledKey, "false (per-chat opt-in)", strconv.FormatBool(registry.GetImageGenerationEnabled(chatID))},
		{"Image provider", registry.ConfigPluginName, registry.ImageAiProviderKey, configuredImageProvider(), registry.GetImageAiProvider(&chatID)},
		{"Image model", registry.ConfigPluginName, registry.ImageAiModelKey, registry.Config.ImageAiModel, registry.GetImageAiModel(&chatID)},
		{"Vision model", registry.ConfigPluginName, registry.ImageVisionModelKey, configuredVisionModel(), registry.GetImageVisionModel(&chatID)},
		{"Image size", registry.ConfigPluginName, registry.ImageAiSizeKey, configuredImageSize(), imageSize},
		{"Image prompt provider", registry.ConfigPluginName, registry.ImagePromptProviderKey, registry.Config.ImagePromptProvider, registry.GetImagePromptProvider(&chatID)},
		{"Image prompt model", registry.ConfigPluginName, registry.ImagePromptModelKey, registry.Config.ImagePromptModel, registry.GetImagePromptModel(&chatID)},
		{"Image prompt mode", registry.ConfigPluginName, registry.ImagePromptModeKey, registry.Config.ImagePromptMode, registry.GetImagePromptMode(&chatID)},
		{"Selfprompt model", selfpromptplugin.PluginName, selfpromptplugin.ModelKey, "(default AI model)", selfpromptModel},
	}

	lines := []string{fmt.Sprintf("AI diagnostics for chat %d", chatID), "Effective value; persisted chat/global override; config fallback:"}
	for _, item := range settings {
		overrides, err := registry.GetPluginSettingOverrides(chatID, item.plugin, item.key)
		if err != nil {
			return "", err
		}
		lines = append(lines, fmt.Sprintf("%s: %s\n  chat: %s | global: %s | config: %s", item.label, showSettingValueOrDefault(item.effective), showSettingValue(overrides.Chat), showSettingValue(overrides.Global), showSettingValueOrDefault(item.configured)))
	}
	promptState, err := replyPromptDiagnostic(chatID)
	if err != nil {
		return "", err
	}
	lines = append(lines, promptState)

	rows, err := database.DB.Query(`SELECT plugin_name, key, value, CASE WHEN chat_id IS NULL THEN 'global' ELSE 'chat' END FROM plugin_settings WHERE chat_id IS NULL OR chat_id = ? ORDER BY plugin_name, key, chat_id`, chatID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var raw []string
	for rows.Next() {
		var plugin, key, value, scope string
		if err := rows.Scan(&plugin, &key, &value, &scope); err != nil {
			return "", err
		}
		raw = append(raw, fmt.Sprintf("%s %s.%s=%s", scope, plugin, key, value))
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if len(raw) == 0 {
		lines = append(lines, "Persisted plugin rows: (none)")
	} else {
		lines = append(lines, "Persisted plugin rows (all):\n"+strings.Join(raw, "\n"))
	}
	return strings.Join(lines, "\n"), nil
}

func showSettingValue(value *string) string {
	if value == nil {
		return "(unset)"
	}
	return showSettingValueOrDefault(*value)
}

func showSettingValueOrDefault(value string) string {
	if strings.TrimSpace(value) == "" {
		return "(empty)"
	}
	return value
}

func configuredImageProvider() string {
	if strings.TrimSpace(registry.Config.ImageAiProvider) == "" {
		return "openai-codex"
	}
	return registry.Config.ImageAiProvider
}

func configuredVisionModel() string {
	if strings.TrimSpace(registry.Config.ImageVisionModel) == "" {
		return "google/gemini-3.1-flash-lite-preview"
	}
	return registry.Config.ImageVisionModel
}

func configuredImageSize() string {
	if strings.TrimSpace(registry.Config.ImageAiSize) == "" {
		return "auto"
	}
	return registry.Config.ImageAiSize
}

type promptSnapshot struct {
	value   string
	version int
	present bool
}

func replyPromptDiagnostic(chatID int64) (string, error) {
	var tableName string
	err := database.DB.QueryRow(`SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'prompts'`).Scan(&tableName)
	if err == sql.ErrNoRows {
		return "Reply system prompt: prompts table unavailable", nil
	}
	if err != nil {
		return "", err
	}
	global, err := latestPromptSnapshot(promptmgr.GLOBAL_CHAT_ID)
	if err != nil {
		return "", err
	}
	chat, err := latestPromptSnapshot(chatID)
	if err != nil {
		return "", err
	}
	configGlobal := registry.Config.ChatGptSystemPrompt
	configChat := ""
	for _, item := range registry.Config.ChatGptConfigPerChat {
		if item.ChatID == chatID {
			configChat = item.SystemPrompt
			break
		}
	}
	return fmt.Sprintf("Reply system prompt (effective %d chars):\n  DB chat: %s | DB global: %s\n  config chat: %s | config global: %s\nReply history: %t (depth %d)",
		promptEffectiveLength(global, chat, configGlobal, configChat), promptSnapshotLabel(chat), promptSnapshotLabel(global), promptLengthLabel(configChat), promptLengthLabel(configGlobal), registry.Config.ChatGptUseHistory, registry.Config.ChatGptHistoryDepth), nil
}

func latestPromptSnapshot(chatID int64) (promptSnapshot, error) {
	var result promptSnapshot
	err := database.DB.QueryRow(`SELECT prompt, version FROM prompts WHERE chat_id = ? ORDER BY version DESC LIMIT 1`, chatID).Scan(&result.value, &result.version)
	if err == sql.ErrNoRows {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	result.present = true
	return result, nil
}

func promptEffectiveLength(global, chat promptSnapshot, configGlobal, configChat string) int {
	globalPrompt, chatPrompt := strings.TrimSpace(global.value), strings.TrimSpace(chat.value)
	if !global.present && !chat.present {
		globalPrompt, chatPrompt = strings.TrimSpace(configGlobal), strings.TrimSpace(configChat)
	}
	if globalPrompt == "" {
		return len(chatPrompt)
	}
	if chatPrompt == "" {
		return len(globalPrompt)
	}
	return len(globalPrompt) + 2 + len(chatPrompt)
}

func promptSnapshotLabel(prompt promptSnapshot) string {
	if !prompt.present {
		return "(unset)"
	}
	return fmt.Sprintf("v%d, %d chars", prompt.version, len(strings.TrimSpace(prompt.value)))
}

func promptLengthLabel(prompt string) string {
	if strings.TrimSpace(prompt) == "" {
		return "(unset)"
	}
	return fmt.Sprintf("%d chars", len(strings.TrimSpace(prompt)))
}

func normalizeImageSizeSetting(value string) (string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "auto" {
		return "", nil
	}
	parts := strings.Split(value, "x")
	if len(parts) != 2 {
		return "", fmt.Errorf("expected WIDTHxHEIGHT")
	}
	width, widthErr := strconv.Atoi(parts[0])
	height, heightErr := strconv.Atoi(parts[1])
	if widthErr != nil || heightErr != nil || width < 1 || height < 1 || width > 8192 || height > 8192 {
		return "", fmt.Errorf("invalid dimensions")
	}
	return fmt.Sprintf("%dx%d", width, height), nil
}

// handleSpotifyCommands processes commands related to Spotify plugin settings
func (p *AdminPlugin) handleSpotifyCommands(message *telebot.Message) {
	bot := registry.Bot
	parts := strings.Fields(message.Text)

	if len(parts) < 2 {
		bot.Send(message.Chat, "Usage:\n!spotify enable [chat_id]\n!spotify disable [chat_id]\n!spotify status [chat_id]\n!spotify desc enable [chat_id]\n!spotify desc disable [chat_id]\n!spotify model <model1> [<model2>] [<model3>] [chat_id]\n!spotify judge <model> [chat_id]\n!spotify regenerate <spotify_id_or_url>")
		return
	}

	// Parse chat_id if provided
	var chatID *int64
	if len(parts) >= 3 {
		id, err := strconv.ParseInt(parts[2], 10, 64)
		if err == nil {
			chatID = &id
		}
	}

	switch parts[1] {
	case "enable":
		var err error
		if chatID != nil {
			err = spotify.EnableForChat(*chatID)
		} else {
			err = spotify.EnableGlobally()
		}

		if err != nil {
			bot.Send(message.Chat, fmt.Sprintf("Error enabling Spotify plugin: %v", err))
			return
		}

		if chatID != nil {
			bot.Send(message.Chat, fmt.Sprintf("Spotify plugin enabled for chat %d", *chatID))
		} else {
			bot.Send(message.Chat, "Spotify plugin enabled globally")
		}

	case "disable":
		var err error
		if chatID != nil {
			err = spotify.DisableForChat(*chatID)
		} else {
			err = spotify.DisableGlobally()
		}

		if err != nil {
			bot.Send(message.Chat, fmt.Sprintf("Error disabling Spotify plugin: %v", err))
			return
		}

		if chatID != nil {
			bot.Send(message.Chat, fmt.Sprintf("Spotify plugin disabled for chat %d", *chatID))
		} else {
			bot.Send(message.Chat, "Spotify plugin disabled globally")
		}

	case "status":
		enabled := registry.GetPluginSetting(chatID, "spotify", "enabled", "true")
		status := "disabled"
		if enabled == "true" {
			status = "enabled"
		}

		settings := spotify.GetReviewSettings(chatID)
		scope := "globally"
		if chatID != nil {
			scope = fmt.Sprintf("for chat %d", *chatID)
		}
		judgeUsage := "used only in ensemble mode"
		styleDetails := ""
		if registry.Config.SpotifyReviewStyle == "reaction" {
			judgeUsage = "required in reaction style, including single-author mode"
			assessmentModel := "unconfigured"
			if len(settings.Models) > 0 {
				assessmentModel = settings.Models[0]
			}
			styleDetails = "\nStyle: reaction\nShared assessment: " + assessmentModel + " (one additional call; voices preserve its rating)"
		}
		bot.Send(message.Chat, fmt.Sprintf("Spotify plugin is %s %s\nReview mode: %s\nAuthors: %s\nJudge: %s (%s)%s", status, scope, settings.Mode, strings.Join(settings.Models, ", "), settings.JudgeModel, judgeUsage, styleDetails))

		// Also check if Spotify credentials are configured
		if registry.Config.SpotifyConfig.ClientID == "" || registry.Config.SpotifyConfig.ClientSecret == "" {
			bot.Send(message.Chat, "⚠️ Spotify credentials are not configured in config.yml")
		}

	case "desc":
		if len(parts) < 3 {
			bot.Send(message.Chat, "Usage: !spotify desc enable [chat_id] | !spotify desc disable [chat_id]")
			return
		}
		action := parts[2]
		// Re-parse chat id for desc subcommand from position 3
		var descChatID *int64
		if len(parts) >= 4 {
			if id, err := strconv.ParseInt(parts[3], 10, 64); err == nil {
				descChatID = &id
			}
		}
		switch action {
		case "enable":
			var err error
			if descChatID != nil {
				err = spotify.EnableReviewsForChat(*descChatID)
			} else {
				err = spotify.EnableReviewsGlobally()
			}
			if err != nil {
				bot.Send(message.Chat, fmt.Sprintf("Error enabling Spotify reviews: %v", err))
				return
			}
			if descChatID != nil {
				bot.Send(message.Chat, fmt.Sprintf("Spotify reviews enabled for chat %d", *descChatID))
			} else {
				bot.Send(message.Chat, "Spotify reviews enabled globally")
			}
		case "disable":
			var err error
			if descChatID != nil {
				err = spotify.DisableReviewsForChat(*descChatID)
			} else {
				err = spotify.DisableReviewsGlobally()
			}
			if err != nil {
				bot.Send(message.Chat, fmt.Sprintf("Error disabling Spotify reviews: %v", err))
				return
			}
			if descChatID != nil {
				bot.Send(message.Chat, fmt.Sprintf("Spotify reviews disabled for chat %d", *descChatID))
			} else {
				bot.Send(message.Chat, "Spotify reviews disabled globally")
			}
		default:
			bot.Send(message.Chat, "Unknown desc command. Use: enable or disable")
		}
	case "model", "judge":
		models, modelChatID, err := parseSpotifyModelArguments(parts[2:])
		if err != nil || (parts[1] == "judge" && len(models) != 1) {
			bot.Send(message.Chat, "Usage: !spotify model <model1> [<model2>] [<model3>] [chat_id] | !spotify judge <model> [chat_id]")
			return
		}
		if parts[1] == "judge" {
			err = spotify.SetReviewJudge(modelChatID, models[0])
		} else {
			err = spotify.SetReviewModels(modelChatID, models)
		}
		if err != nil {
			bot.Send(message.Chat, fmt.Sprintf("Error setting Spotify review %s: %v", parts[1], err))
			return
		}
		model := strings.Join(models, ", ")
		label := "model"
		if parts[1] == "judge" {
			label = "judge"
		}
		if modelChatID != nil {
			bot.Send(message.Chat, fmt.Sprintf("Spotify review %s for chat %d set to: %s", label, *modelChatID, model))
		} else {
			bot.Send(message.Chat, fmt.Sprintf("Global Spotify review %s set to: %s", label, model))
		}
	case "regenerate":
		if len(parts) < 3 {
			bot.Send(message.Chat, "Usage: !spotify regenerate <spotify_id_or_url>")
			return
		}

		spotifyID, err := spotify.ExtractSpotifyID(parts[2])
		if err != nil {
			bot.Send(message.Chat, "Please provide a valid Spotify album/track ID or URL")
			return
		}

		// Call the regenerate function
		reviewURL, err := spotify.RegenerateReview(message.Chat.ID, spotifyID)
		if err != nil {
			bot.Send(message.Chat, fmt.Sprintf("Failed to regenerate review: %v", err))
			return
		}

		bot.Send(message.Chat, fmt.Sprintf("✅ Review regenerated successfully: %s", reviewURL))
	default:
		bot.Send(message.Chat, "Unknown Spotify command. Available commands: enable, disable, status, desc, model, regenerate")
	}
}
