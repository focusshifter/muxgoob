package spotify

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"io/ioutil"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/tucnak/telebot"

	"github.com/focusshifter/muxgoob/registry"
)

const (
	SpotifyPluginName       = "spotify"
	SpotifyEnabledKey       = "enabled"
	SpotifyReviewEnabledKey = "review_enabled"
	SpotifyReviewModelKey   = "review_model"
)

var (
	SpotifyAuthURL    = "https://accounts.spotify.com/api/token"
	SpotifyAPIBaseURL = "https://api.spotify.com/v1"
)

type SpotifyPlugin struct {
	albumRegex  *regexp.Regexp
	trackRegex  *regexp.Regexp
	accessToken string
	tokenExpiry time.Time
	mu          sync.RWMutex
}

type SpotifyAlbum struct {
	Name        string `json:"name"`
	ReleaseDate string `json:"release_date"`
	Tracks      struct {
		Items []struct {
			Name string `json:"name"`
		} `json:"items"`
		Next string `json:"next"`
	} `json:"tracks"`
	Images []struct {
		URL    string `json:"url"`
		Height int    `json:"height"`
		Width  int    `json:"width"`
	} `json:"images"`
	Artists []struct {
		Name string `json:"name"`
	} `json:"artists"`
}

type SpotifyTrack struct {
	Name  string `json:"name"`
	Album struct {
		Name        string `json:"name"`
		ReleaseDate string `json:"release_date"`
		Images      []struct {
			URL    string `json:"url"`
			Height int    `json:"height"`
			Width  int    `json:"width"`
		} `json:"images"`
	} `json:"album"`
	Artists []struct {
		Name string `json:"name"`
	} `json:"artists"`
}

func init() {
	registry.RegisterPlugin(&SpotifyPlugin{})
}

func (p *SpotifyPlugin) Start(_ interface{}) {
	p.albumRegex = regexp.MustCompile(`https://open\.spotify\.com/album/([a-zA-Z0-9]+)`)
	p.trackRegex = regexp.MustCompile(`https://open\.spotify\.com/track/([a-zA-Z0-9]+)`)
	log.Println("[spotify] Plugin started")
}

func (p *SpotifyPlugin) Process(message *telebot.Message) {
	if message == nil || message.Chat == nil || !registry.ChatAllowed(context.Background(), message.Chat.ID) {
		return
	}
	// The admin plugin owns review regeneration. Do not also treat its URL as
	// a newly shared release and send a duplicate album/track preview.
	parts := strings.Fields(message.Text)
	if len(parts) >= 2 && parts[0] == "!spotify" && parts[1] == "regenerate" {
		return
	}

	// Check if Spotify configuration exists
	if registry.Config.SpotifyConfig.ClientID == "" || registry.Config.SpotifyConfig.ClientSecret == "" {
		return
	}

	// Check if plugin is enabled globally
	if !p.isEnabled(nil) {
		return
	}

	// Check if plugin is enabled for this chat
	chatID := message.Chat.ID
	if !p.isEnabled(&chatID) {
		return
	}

	albumIDs, trackIDs := p.extractSpotifyIDs(message)
	for _, albumID := range albumIDs {
		p.processAlbum(message, albumID)
	}

	for _, trackID := range trackIDs {
		p.processTrack(message, trackID)
	}
}

// extractSpotifyIDs finds links both in visible message text and in Telegram
// text_link entities, whose URL is hidden behind a formatted label.
func (p *SpotifyPlugin) extractSpotifyIDs(message *telebot.Message) (albumIDs, trackIDs []string) {
	candidates := []string{message.Text}
	for _, entity := range message.Entities {
		if entity.Type == telebot.EntityTextLink && entity.URL != "" {
			candidates = append(candidates, entity.URL)
		}
	}

	seenAlbums := make(map[string]struct{})
	seenTracks := make(map[string]struct{})
	for _, candidate := range candidates {
		for _, match := range p.albumRegex.FindAllStringSubmatch(candidate, -1) {
			if len(match) > 1 {
				if _, seen := seenAlbums[match[1]]; !seen {
					seenAlbums[match[1]] = struct{}{}
					albumIDs = append(albumIDs, match[1])
				}
			}
		}
		for _, match := range p.trackRegex.FindAllStringSubmatch(candidate, -1) {
			if len(match) > 1 {
				if _, seen := seenTracks[match[1]]; !seen {
					seenTracks[match[1]] = struct{}{}
					trackIDs = append(trackIDs, match[1])
				}
			}
		}
	}

	return albumIDs, trackIDs
}

func (p *SpotifyPlugin) isEnabled(chatID *int64) bool {
	enabled := registry.GetPluginSetting(chatID, SpotifyPluginName, SpotifyEnabledKey, "true")
	return enabled == "true"
}

func (p *SpotifyPlugin) isReviewEnabled(chatID *int64) bool {
	enabled := registry.GetPluginSetting(chatID, SpotifyPluginName, SpotifyReviewEnabledKey, "true")
	return enabled == "true"
}

func (p *SpotifyPlugin) processAlbum(message *telebot.Message, albumID string) {
	if message == nil || message.Chat == nil || !registry.ChatAllowed(context.Background(), message.Chat.ID) {
		return
	}
	// Ensure we have a valid access token
	if err := p.EnsureAccessToken(); err != nil {
		log.Printf("[spotify] Failed to get access token: %v", err)
		return
	}

	// Fetch album data from Spotify API
	album, err := p.FetchAlbum(albumID)
	if err != nil {
		log.Printf("[spotify] Failed to fetch album %s: %v", albumID, err)
		return
	}

	// Get the highest quality image
	var imageURL string
	maxSize := 0
	for _, img := range album.Images {
		size := img.Height * img.Width
		if size > maxSize {
			maxSize = size
			imageURL = img.URL
		}
	}

	if imageURL == "" {
		log.Printf("[spotify] No album art found for album %s", albumID)
		return
	}

	// Download the image
	imageData, err := p.downloadImage(imageURL)
	if err != nil {
		log.Printf("[spotify] Failed to download album art: %v", err)
		return
	}

	// Extract year from release date
	year := ""
	if len(album.ReleaseDate) >= 4 {
		year = album.ReleaseDate[:4]
	}

	// Build artist names
	var artists []string
	for _, artist := range album.Artists {
		artists = append(artists, artist.Name)
	}
	artistName := strings.Join(artists, ", ")

	// Generate fancy preview image
	previewData, err := generateSpotifyPreview(imageData, album.Name, artistName, year)
	if err != nil {
		log.Printf("[spotify] Failed to generate preview image: %v", err)
		// Fall back to original image if preview generation fails
		previewData = imageData
	}

	// Build caption with links
	albumURL := fmt.Sprintf("https://open.spotify.com/album/%s", albumID)
	searchQuery := url.QueryEscape(fmt.Sprintf("%s %s %s", artistName, album.Name, year))
	ddgURL := fmt.Sprintf("https://duckduckgo.com/?q=%s", searchQuery)
	caption := fmt.Sprintf("[Spotify](%s) | [DDG](%s)", albumURL, ddgURL)
	// Optionally generate and publish a funny review
	if p.isReviewEnabled(&message.Chat.ID) {
		if reviewURL := generateAndPublishReview(message.Chat.ID, "album", albumID, artistName, album.Name, year, album); reviewURL != "" {
			caption = fmt.Sprintf("%s | [Рецензия от Губи](%s)", caption, reviewURL)
		}
	}

	// Save image to a temporary file
	tempFile, err := ioutil.TempFile("", "spotify-album-*.jpg")
	if err != nil {
		log.Printf("[spotify] Failed to create temp file: %v", err)
		return
	}
	defer os.Remove(tempFile.Name())
	defer tempFile.Close()

	if _, err := tempFile.Write(previewData); err != nil {
		log.Printf("[spotify] Failed to write image to temp file: %v", err)
		return
	}

	// Send the album art with caption and Markdown parsing as a reply
	photo := &telebot.Photo{
		File:    telebot.FromDisk(tempFile.Name()),
		Caption: caption,
	}

	bot := registry.Bot
	if _, err := bot.Send(message.Chat, photo, &telebot.SendOptions{
		ParseMode: telebot.ModeMarkdown,
		ReplyTo:   message,
	}); err != nil {
		log.Printf("[spotify] Failed to send album art: %v", err)
	}
}

func (p *SpotifyPlugin) processTrack(message *telebot.Message, trackID string) {
	if message == nil || message.Chat == nil || !registry.ChatAllowed(context.Background(), message.Chat.ID) {
		return
	}
	// Ensure we have a valid access token
	if err := p.EnsureAccessToken(); err != nil {
		log.Printf("[spotify] Failed to get access token: %v", err)
		return
	}

	// Fetch track data from Spotify API
	track, err := p.FetchTrack(trackID)
	if err != nil {
		log.Printf("[spotify] Failed to fetch track %s: %v", trackID, err)
		return
	}

	// Get the highest quality image from the album
	var imageURL string
	maxSize := 0
	for _, img := range track.Album.Images {
		size := img.Height * img.Width
		if size > maxSize {
			maxSize = size
			imageURL = img.URL
		}
	}

	if imageURL == "" {
		log.Printf("[spotify] No album art found for track %s", trackID)
		return
	}

	// Download the image
	imageData, err := p.downloadImage(imageURL)
	if err != nil {
		log.Printf("[spotify] Failed to download album art: %v", err)
		return
	}

	// Extract year from release date
	year := ""
	if len(track.Album.ReleaseDate) >= 4 {
		year = track.Album.ReleaseDate[:4]
	}

	// Build artist names
	var artists []string
	for _, artist := range track.Artists {
		artists = append(artists, artist.Name)
	}
	artistName := strings.Join(artists, ", ")

	// Generate fancy preview image
	previewData, err := generateSpotifyPreview(imageData, track.Name, artistName, year)
	if err != nil {
		log.Printf("[spotify] Failed to generate preview image: %v", err)
		// Fall back to original image if preview generation fails
		previewData = imageData
	}

	trackURL := fmt.Sprintf("https://open.spotify.com/track/%s", trackID)
	searchQuery := url.QueryEscape(fmt.Sprintf("%s %s %s", artistName, track.Name, year))
	ddgURL := fmt.Sprintf("https://duckduckgo.com/?q=%s", searchQuery)
	caption := fmt.Sprintf("[Spotify](%s) | [DDG](%s)", trackURL, ddgURL)

	// Save image to a temporary file
	tempFile, err := ioutil.TempFile("", "spotify-track-*.jpg")
	if err != nil {
		log.Printf("[spotify] Failed to create temp file: %v", err)
		return
	}
	defer os.Remove(tempFile.Name())
	defer tempFile.Close()

	if _, err := tempFile.Write(previewData); err != nil {
		log.Printf("[spotify] Failed to write image to temp file: %v", err)
		return
	}

	// Send the track art with caption and Markdown parsing as a reply
	photo := &telebot.Photo{
		File:    telebot.FromDisk(tempFile.Name()),
		Caption: caption,
	}

	bot := registry.Bot
	if _, err := bot.Send(message.Chat, photo, &telebot.SendOptions{
		ParseMode: telebot.ModeMarkdown,
		ReplyTo:   message,
	}); err != nil {
		log.Printf("[spotify] Failed to send track art: %v", err)
	}
}

func (p *SpotifyPlugin) EnsureAccessToken() error {
	p.mu.RLock()
	if time.Now().Before(p.tokenExpiry) && p.accessToken != "" {
		p.mu.RUnlock()
		return nil
	}
	p.mu.RUnlock()

	p.mu.Lock()
	defer p.mu.Unlock()

	if time.Now().Before(p.tokenExpiry) && p.accessToken != "" {
		return nil
	}

	data := url.Values{}
	data.Set("grant_type", "client_credentials")

	req, err := buildSpotifyAuthRequest(SpotifyAuthURL, strings.NewReader(data.Encode()))
	if err != nil {
		return err
	}

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("authentication failed: %s - %s", resp.Status, string(body))
	}

	var tokenResp struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&tokenResp); err != nil {
		return err
	}
	if tokenResp.AccessToken == "" {
		return fmt.Errorf("authentication failed: empty access token in response")
	}

	p.accessToken = tokenResp.AccessToken
	p.tokenExpiry = time.Now().Add(time.Duration(tokenResp.ExpiresIn-60) * time.Second)

	return nil
}

func buildSpotifyAuthRequest(authURL string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequest("POST", authURL, body)
	if err != nil {
		return nil, err
	}

	auth := base64.StdEncoding.EncodeToString([]byte(
		registry.Config.SpotifyConfig.ClientID + ":" + registry.Config.SpotifyConfig.ClientSecret))
	req.Header.Set("Authorization", "Basic "+auth)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	return req, nil
}

func (p *SpotifyPlugin) FetchAlbum(albumID string) (*SpotifyAlbum, error) {
	url := fmt.Sprintf("%s/albums/%s", SpotifyAPIBaseURL, albumID)

	album, statusCode, body, err := p.fetchAlbumWithToken(url)
	if err == nil {
		return album, nil
	}
	if statusCode == http.StatusUnauthorized {
		p.invalidateAccessToken()
		if tokenErr := p.EnsureAccessToken(); tokenErr != nil {
			return nil, fmt.Errorf("API request failed: %s - %s; token refresh failed: %w", http.StatusText(statusCode), strings.TrimSpace(string(body)), tokenErr)
		}
		album, _, _, err = p.fetchAlbumWithToken(url)
		if err == nil {
			return album, nil
		}
	}

	return nil, err
}

func (p *SpotifyPlugin) FetchTrack(trackID string) (*SpotifyTrack, error) {
	url := fmt.Sprintf("%s/tracks/%s", SpotifyAPIBaseURL, trackID)

	track, statusCode, body, err := p.fetchTrackWithToken(url)
	if err == nil {
		return track, nil
	}
	if statusCode == http.StatusUnauthorized {
		p.invalidateAccessToken()
		if tokenErr := p.EnsureAccessToken(); tokenErr != nil {
			return nil, fmt.Errorf("API request failed: %s - %s; token refresh failed: %w", http.StatusText(statusCode), strings.TrimSpace(string(body)), tokenErr)
		}
		track, _, _, err = p.fetchTrackWithToken(url)
		if err == nil {
			return track, nil
		}
	}

	return nil, err
}

func (p *SpotifyPlugin) fetchAlbumWithToken(requestURL string) (*SpotifyAlbum, int, []byte, error) {
	req, err := http.NewRequest("GET", requestURL, nil)
	if err != nil {
		return nil, 0, nil, err
	}

	req.Header.Set("Authorization", "Bearer "+p.getAccessToken())

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, resp.StatusCode, nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode, body, fmt.Errorf("API request failed: %s - %s", resp.Status, string(body))
	}

	var album SpotifyAlbum
	if err := json.Unmarshal(body, &album); err != nil {
		return nil, resp.StatusCode, body, err
	}

	return &album, resp.StatusCode, body, nil
}

func (p *SpotifyPlugin) fetchTrackWithToken(requestURL string) (*SpotifyTrack, int, []byte, error) {
	req, err := http.NewRequest("GET", requestURL, nil)
	if err != nil {
		return nil, 0, nil, err
	}

	req.Header.Set("Authorization", "Bearer "+p.getAccessToken())

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, resp.StatusCode, nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode, body, fmt.Errorf("API request failed: %s - %s", resp.Status, string(body))
	}

	var track SpotifyTrack
	if err := json.Unmarshal(body, &track); err != nil {
		return nil, resp.StatusCode, body, err
	}

	return &track, resp.StatusCode, body, nil
}

func (p *SpotifyPlugin) getAccessToken() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.accessToken
}

func (p *SpotifyPlugin) invalidateAccessToken() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.accessToken = ""
	p.tokenExpiry = time.Time{}
}

func (p *SpotifyPlugin) downloadImage(url string) ([]byte, error) {
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("failed to download image: %s", resp.Status)
	}

	return io.ReadAll(resp.Body)
}

// EnableForChat enables the Spotify plugin for a specific chat
func EnableForChat(chatID int64) error {
	return registry.SetPluginSetting(&chatID, SpotifyPluginName, SpotifyEnabledKey, "true")
}

// DisableForChat disables the Spotify plugin for a specific chat
func DisableForChat(chatID int64) error {
	return registry.SetPluginSetting(&chatID, SpotifyPluginName, SpotifyEnabledKey, "false")
}

// EnableGlobally enables the Spotify plugin globally
func EnableGlobally() error {
	return registry.SetPluginSetting(nil, SpotifyPluginName, SpotifyEnabledKey, "true")
}

// DisableGlobally disables the Spotify plugin globally
func DisableGlobally() error {
	return registry.SetPluginSetting(nil, SpotifyPluginName, SpotifyEnabledKey, "false")
}

// EnableReviewsForChat enables review generation for a specific chat
func EnableReviewsForChat(chatID int64) error {
	return registry.SetPluginSetting(&chatID, SpotifyPluginName, SpotifyReviewEnabledKey, "true")
}

// DisableReviewsForChat disables review generation for a specific chat
func DisableReviewsForChat(chatID int64) error {
	return registry.SetPluginSetting(&chatID, SpotifyPluginName, SpotifyReviewEnabledKey, "false")
}

// EnableReviewsGlobally enables review generation globally
func EnableReviewsGlobally() error {
	return registry.SetPluginSetting(nil, SpotifyPluginName, SpotifyReviewEnabledKey, "true")
}

// DisableReviewsGlobally disables review generation globally
func DisableReviewsGlobally() error {
	return registry.SetPluginSetting(nil, SpotifyPluginName, SpotifyReviewEnabledKey, "false")
}

// SetReviewModel sets a dedicated model for Spotify review generation.
func SetReviewModel(chatID *int64, model string) error {
	// Preserve the legacy API's empty-string reset; commands validate via SetReviewModels.
	if model == "" {
		return writeReviewModelSettings(chatID, nil)
	}
	return SetReviewModels(chatID, []string{model})
}

// GetReviewModel returns the dedicated Spotify review model, or empty if not set.
func GetReviewModel(chatID *int64) string {
	return strings.TrimSpace(registry.GetPluginSetting(chatID, SpotifyPluginName, SpotifyReviewModelKey, ""))
}
