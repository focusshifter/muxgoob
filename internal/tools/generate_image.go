package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	openai "github.com/sashabaranov/go-openai"
	"github.com/tucnak/telebot"

	"github.com/focusshifter/muxgoob/database"
	"github.com/focusshifter/muxgoob/internal/aiprovider"
	"github.com/focusshifter/muxgoob/internal/imagegeneration"
	"github.com/focusshifter/muxgoob/internal/openaicodex"
	"github.com/focusshifter/muxgoob/internal/openrouterimage"
	"github.com/focusshifter/muxgoob/internal/orcarouterimage"
	"github.com/focusshifter/muxgoob/registry"
)

const (
	defaultGeneratedImageSize    = "1024x1024"
	defaultGeneratedImageQuality = "low"
)

type ImageGenerator interface {
	GenerateImage(ctx context.Context, request openaicodex.ImageGenerationRequest) (openaicodex.ImageGenerationResponse, error)
}

type GenerateImageTool struct {
	chatID              int64
	sent                bool
	generator           ImageGenerator
	send                func(chatID int64, imagePath string, caption string) error
	notify              func(chatID int64, action telebot.ChatAction) error
	outputDir           string
	onStart             func()
	generationCompleted bool
	generatedPath       string
	sourceMessageID     int
	generationID        int64
}

type generateImageArgs struct {
	Prompt       string `json:"prompt"`
	Caption      string `json:"caption,omitempty"`
	Model        string `json:"model,omitempty"`
	Quality      string `json:"quality,omitempty"`
	OutputFormat string `json:"output_format,omitempty"`
}

type generateImageResult struct {
	Sent          bool   `json:"sent"`
	Model         string `json:"model"`
	Size          string `json:"size"`
	Quality       string `json:"quality,omitempty"`
	OutputFormat  string `json:"output_format"`
	Path          string `json:"path"`
	RevisedPrompt string `json:"revised_prompt,omitempty"`
}

func NewGenerateImageTool(chatID int64) *GenerateImageTool {
	return &GenerateImageTool{chatID: chatID, generator: imageGeneratorForChat(chatID)}
}

func imageGeneratorForChat(chatID int64) ImageGenerator {
	provider, _, err := aiprovider.Resolve(strings.ToLower(strings.TrimSpace(registry.GetImageAiProvider(&chatID))), imageModelForChat(chatID))
	if err != nil {
		return invalidImageGenerator{err}
	}
	if provider == aiprovider.AllModels {
		return invalidImageGenerator{fmt.Errorf("allmodels image generation is not supported")}
	}
	if provider == "openrouter" {
		return openrouterimage.NewClient(registry.Config.OpenrouterApiKey)
	}
	if provider == "orcarouter" {
		return orcarouterimage.NewClient(registry.Config.OrcarouterApiKey)
	}
	return openaicodex.NewClient()
}

type invalidImageGenerator struct{ err error }

func (g invalidImageGenerator) GenerateImage(context.Context, openaicodex.ImageGenerationRequest) (openaicodex.ImageGenerationResponse, error) {
	return openaicodex.ImageGenerationResponse{}, g.err
}
func imageGenerationCompleted(err error) bool {
	var state interface{ ImageGenerationCompleted() bool }
	return errors.As(err, &state) && state.ImageGenerationCompleted()
}

func imageModelForChat(chatID int64) string {
	model := strings.TrimSpace(registry.GetImageAiModel(&chatID))
	if model == "" {
		return "gpt-image-2"
	}
	return model
}

// SetSourceMessageID binds the host request; zero represents a scheduled request.
func (t *GenerateImageTool) SetSourceMessageID(id int) {
	if t != nil {
		t.sourceMessageID = id
	}
}

func (t *GenerateImageTool) SetOnStart(fn func()) {
	if t != nil {
		t.onStart = fn
	}
}

func (t *GenerateImageTool) Definition() openai.Tool {
	return openai.Tool{
		Type: openai.ToolTypeFunction,
		Function: &openai.FunctionDefinition{
			Name:        "generateImage",
			Description: "Generate an image with the administrator-configured image provider and model, then send it directly to the current Telegram chat. Use this when the user asks to draw, generate, create, or render a picture/image/photo/sticker/мем/картинку. Build the prompt from the active image request, except when the user explicitly asks for chat history, events, or participants: then use only the relevant factual chat context supplied with the request. Never blend prior image requests, captions, or unrelated chat context. After using this tool successfully, do not send follow-up text. Generation, file preparation, and Telegram delivery are separate stages. On delivery failure the existing generated file is retained. Do not regenerate solely because Telegram rejects an image or delivery fails; report the delivery problem, not a generator failure.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"prompt": map[string]any{
						"type":        "string",
						"description": "Detailed image prompt. Preserve every requested subject, composition, style, lighting, color grade, era, and negative constraint from the active user request; do not silently compress or substitute them. This is only for image generation and will not be printed to the chat.",
					},
					"caption": map[string]any{
						"type":        "string",
						"description": "Optional short Telegram caption related to the generated image, in the user's tone/language. Do not put the full prompt here. Leave empty if no natural caption is useful.",
					},
					"quality": map[string]any{
						"type":        "string",
						"description": "Optional quality: low, medium, high, or auto. Default low for fast Telegram chat images; use medium/high only when the user explicitly asks for high quality, extra detail, or high resolution.",
					},
					"output_format": map[string]any{
						"type":        "string",
						"description": "Output format: png, jpeg, or webp. Default png.",
					},
				},
				"required": []string{"prompt"},
			},
		},
	}
}

func (t *GenerateImageTool) Execute(ctx context.Context, args string) (string, error) {
	if !registry.ChatAllowed(ctx, t.chatID) {
		return "", registry.ErrChatNotAllowed
	}
	if t.generationCompleted {
		return "", fmt.Errorf("image was already generated for this request (retained path: %q); do not regenerate after a delivery or file preparation failure", t.generatedPath)
	}
	parsedArgs := generateImageArgs{}
	if err := json.Unmarshal([]byte(args), &parsedArgs); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	prompt := parsedArgs.Prompt
	if strings.TrimSpace(prompt) == "" {
		return "", fmt.Errorf("prompt is required")
	}
	provider, model, routeErr := aiprovider.Resolve(registry.GetImageAiProvider(&t.chatID), imageModelForChat(t.chatID))
	if routeErr != nil {
		return "", routeErr
	}
	log.Printf("[tools] generateImage effective_provider=%s model=%s", provider, model)
	size := imageSizeForModel(model, registry.GetImageAiSize(&t.chatID))
	if size == "" {
		size = defaultGeneratedImageSize
	}
	quality := cleanImageOption(parsedArgs.Quality)
	if quality == "" {
		quality = defaultGeneratedImageQuality
	}
	outputFormat := strings.ToLower(cleanImageOption(parsedArgs.OutputFormat))
	if outputFormat == "" {
		outputFormat = "png"
	}
	if outputFormat != "png" && outputFormat != "jpeg" && outputFormat != "jpg" && outputFormat != "webp" {
		return "", fmt.Errorf("unsupported output_format %q", outputFormat)
	}

	if onStart := t.onStart; onStart != nil {
		onStart()
	}

	generator := t.generator
	if generator == nil {
		generator = imageGeneratorForChat(t.chatID)
	}
	stopUploading := t.startActionKeepalive(ctx, telebot.UploadingPhoto, 2*time.Second)
	request := openaicodex.ImageGenerationRequest{
		Prompt:       prompt,
		Model:        model,
		Size:         size,
		Quality:      quality,
		OutputFormat: outputFormat,
	}
	result, err := generateImageWithRetry(ctx, generator, request)
	stopUploading()
	if err != nil {
		if imageGenerationCompleted(err) {
			t.generationCompleted = true
			return "", fmt.Errorf("image retrieval failed after successful generation: %w", err)
		}
		return "", fmt.Errorf("image generation failed: %w", err)
	}
	t.generationCompleted = true
	if database.DB != nil {
		t.generationID, err = imagegeneration.Save(ctx, database.DB, imagegeneration.Record{
			ChatID: t.chatID, SourceMessageID: t.sourceMessageID, Prompt: request.Prompt,
			RevisedPrompt: result.RevisedPrompt, Provider: string(provider), Model: request.Model,
			Size: request.Size, Quality: request.Quality, OutputFormat: request.OutputFormat,
		})
		if err != nil {
			log.Printf("[tools] generateImage provenance save failed chat_id=%d: %v", t.chatID, err)
		}
	}
	path, err := t.writeImage(result.Image, result.Extension)
	if err != nil {
		return "", fmt.Errorf("image file preparation failed after successful generation (not a generator failure): %w", err)
	}
	t.generatedPath = path
	caption := truncateCaption(parsedArgs.Caption)
	// Chat actions are best-effort; they must not prevent image delivery.
	_ = t.notifyAction(telebot.UploadingPhoto)
	if err := t.deliverImageContext(ctx, path, caption); err != nil {
		return "", fmt.Errorf("%w; generation succeeded and existing generated file retained at %q. Do not regenerate solely for Telegram rejection or delivery failure", err, path)
	}
	t.sent = true
	return marshalJSON(generateImageResult{Sent: true, Model: result.Model, Size: size, Quality: quality, OutputFormat: outputFormat, Path: path}), nil
}

func (t *GenerateImageTool) WasSent() bool {
	return t != nil && t.sent
}

func generateImageWithRetry(ctx context.Context, generator ImageGenerator, request openaicodex.ImageGenerationRequest) (openaicodex.ImageGenerationResponse, error) {
	result, err := generator.GenerateImage(ctx, request)
	if err == nil || imageGenerationCompleted(err) || !isTransientImageGenerationError(err) || ctx.Err() != nil {
		return result, err
	}

	log.Printf("[tools] generateImage transient failure, retrying once: %v", err)
	return generator.GenerateImage(ctx, request)
}

func isTransientImageGenerationError(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "internal_error") ||
		strings.Contains(message, "stream error") ||
		strings.Contains(message, "unexpected eof") ||
		strings.Contains(message, "connection reset") ||
		strings.Contains(message, "timeout")
}

func (t *GenerateImageTool) startActionKeepalive(ctx context.Context, action telebot.ChatAction, interval time.Duration) func() {
	if interval <= 0 {
		interval = 2 * time.Second
	}
	done := make(chan struct{})
	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() { close(done) })
	}
	_ = t.notifyAction(action)
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-done:
				return
			case <-ticker.C:
				_ = t.notifyAction(action)
			}
		}
	}()
	return stop
}

func (t *GenerateImageTool) notifyAction(action telebot.ChatAction) error {
	if t == nil {
		return nil
	}
	notify := t.notify
	if notify == nil {
		notify = notifyChatAction
	}
	return notify(t.chatID, action)
}

func (t *GenerateImageTool) writeImage(data []byte, extension string) (string, error) {
	if len(data) == 0 {
		return "", fmt.Errorf("generated image is empty")
	}
	extension = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(extension)), ".")
	if extension == "" {
		extension = "png"
	}
	outputDir := strings.TrimSpace(t.outputDir)
	if outputDir == "" {
		outputDir = filepath.Join(os.TempDir(), "muxgoob-generated-images")
	}
	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		return "", fmt.Errorf("create image output dir: %w", err)
	}
	path := filepath.Join(outputDir, fmt.Sprintf("gooby-%d.%s", time.Now().UnixNano(), extension))
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return "", fmt.Errorf("write generated image: %w", err)
	}
	return path, nil
}

func sendImageToChat(chatID int64, imagePath string, caption string) error {
	if registry.Bot == nil {
		return fmt.Errorf("bot is not initialized")
	}
	photo := &telebot.Photo{File: telebot.FromDisk(imagePath), Caption: caption}
	return sendGeneratedMedia(chatID, photo, "photo", imagePath)
}

func notifyChatAction(chatID int64, action telebot.ChatAction) error {
	if registry.Bot == nil {
		return nil
	}
	return registry.Bot.Notify(&imageRecipient{chatID: chatID}, action)
}

type imageRecipient struct {
	chatID int64
}

func (r *imageRecipient) Recipient() string {
	return fmt.Sprintf("%d", r.chatID)
}

func cleanImageOption(value string) string {
	cleaned := strings.Map(func(r rune) rune {
		switch r {
		case '\r', '\n', '\u2028', '\u2029':
			return ' '
		default:
			return r
		}
	}, value)
	return strings.TrimSpace(cleaned)
}

func imageSizeForModel(model, requestedSize string) string {
	requestedSize = cleanImageOption(requestedSize)
	if requestedSize == "" {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(model)), "bytedance-seed/seedream-4.5") {
			return "2048x2048"
		}
		return defaultGeneratedImageSize
	}
	return requestedSize
}

func truncateCaption(caption string) string {
	runes := []rune(strings.TrimSpace(caption))
	if len(runes) <= 900 {
		return string(runes)
	}
	return string(runes[:897]) + "…"
}
