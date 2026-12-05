package twitchstreams

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math/rand"
	"regexp"
	"strings"
	"time"

	"github.com/nicklaw5/helix"
	"github.com/tucnak/telebot"

	"github.com/focusshifter/muxgoob/database"
	"github.com/focusshifter/muxgoob/registry"
)

type TwitchstreamsPlugin struct {
}

var rng *rand.Rand
var twitchClient *helix.Client
var twitchTokenRefreshTime time.Time

func init() {
	registry.RegisterPlugin(&TwitchstreamsPlugin{})
}

func (p *TwitchstreamsPlugin) Start(interface{}) {
	twitchClient, _ = helix.NewClient(&helix.Options{ClientID: registry.Config.TwitchAPIKey, ClientSecret: registry.Config.TwitchAPISecret})

	twitchTokenRefreshTime = time.Now()

	doEvery(10*time.Second, checkStreams)
}

func (p *TwitchstreamsPlugin) Process(message *telebot.Message) {
	bot := registry.Bot

	streamsExp := regexp.MustCompile(`(?i)^\!(стрим|стрем|riot)$`)

	switch {
	case streamsExp.MatchString(message.Text):
		bot.Send(message.Chat, "GIFF STREM OR RIOT (ノಠ益ಠ)ノ彡┻━┻", &telebot.SendOptions{})
	}
}

func checkAppAccessToken() {
	if twitchTokenRefreshTime.Unix() > time.Now().Unix() {
		return
	}

	log.Printf("[twitchstreams] Setting app access token")

	token, err := twitchClient.GetAppAccessToken()

	if err != nil {
		log.Printf("[twitchstreams] Error getting user token: %v", err)
	}

	twitchTokenRefreshTime = time.Now().Local().Add(time.Second * time.Duration(token.Data.ExpiresIn))

	twitchClient.SetAppAccessToken(token.Data.AccessToken)
}

func checkStreams(t time.Time) {
	// No polling or announcements on behalf of disallowed chats.

	log.Printf("[twitchstreams] Checking streams")

	bot := registry.Bot

	// Collect all unique usernames from all chat configs
	userLogins := make([]string, 0)
	userMap := make(map[string]bool)
	for _, config := range registry.Config.TwitchStreams {
		if !registry.ChatAllowed(context.Background(), config.ChatID) {
			continue
		}
		for _, username := range config.TwitchUsernames {
			if !userMap[username] {
				userMap[username] = true
				userLogins = append(userLogins, username)
			}
		}
	}

	if len(userLogins) == 0 {
		return
	}
	checkAppAccessToken()
	streamResponse, err := twitchClient.GetStreams(&helix.StreamsParams{
		UserLogins: userLogins,
	})

	if err != nil {
		log.Printf("[twitchstreams] Error getting twitch streams: %v", err)
		return
	}

	if streamResponse.StatusCode != 200 {
		log.Printf("[twitchstreams] Error: %v", streamResponse.ErrorMessage)
		return
	}

	streams := streamResponse.Data.Streams

	for _, stream := range streams {
		if stream.UserName == "" || stream.Type != "live" {
			continue
		}

		log.Printf("[twitchstreams] Checking streamer: %s", stream.UserName)
		log.Printf("[twitchstreams] Configured streams: %+v", registry.Config.TwitchStreams)

		// Check if we've already seen this stream
		var lastStartedAtStr string
		err := database.DB.QueryRow(
			"SELECT started_at FROM helix_streams WHERE user_name = ?",
			stream.UserName).Scan(&lastStartedAtStr)

		var lastStartedAt time.Time
		if err == nil {
			lastStartedAt, err = time.Parse(time.RFC3339, lastStartedAtStr)
			if err != nil {
				log.Printf("[twitchstreams] Error parsing time %v: %v", lastStartedAtStr, err)
			}
		}

		if err == nil {
			newTime := stream.StartedAt.UTC()
			existingTime := lastStartedAt.UTC()
			log.Printf("[twitchstreams] Debug timestamps - Username: %v", stream.UserName)
			log.Printf("[twitchstreams] New time: %v (%v)", newTime, newTime.Format(time.RFC3339))
			log.Printf("[twitchstreams] Existing time: %v (%v)", existingTime, existingTime.Format(time.RFC3339))
			log.Printf("[twitchstreams] Equal?: %v", newTime.Equal(existingTime))
			if newTime.Equal(existingTime) {
				log.Printf("[twitchstreams] Skipping announcement - same start time")
				continue
			}
		} else {
			log.Printf("[twitchstreams] No existing stream found for %v (err: %v)", stream.UserName, err)
		}

		// Save new stream using INSERT OR REPLACE to handle UNIQUE constraint
		streamData, _ := json.Marshal(stream)
		startedAt := stream.StartedAt.UTC().Format(time.RFC3339)
		_, err = database.DB.Exec(
			"INSERT OR REPLACE INTO helix_streams (user_name, started_at, data) VALUES (?, ?, ?)",
			stream.UserName, startedAt, string(streamData))
		if err != nil {
			log.Printf("[twitchstreams] Error saving stream: %v", err)
			continue
		}

		log.Printf("[twitchstreams] Announcing %s", stream.UserName)

		game := getGame(stream.GameID)

		messageText := fmt.Sprintf(
			"*%s is playing %s*\nhttps://www.twitch.tv/%s\n%s",
			stream.UserName,
			game.Name,
			stream.UserName,
			stream.Title)

		// Send to chats that are configured for this streamer
		for _, config := range registry.Config.TwitchStreams {
			if !registry.ChatAllowed(context.Background(), config.ChatID) {
				continue
			}
			for _, username := range config.TwitchUsernames {
				if strings.ToLower(username) == strings.ToLower(stream.UserName) {
					chat := &telebot.Chat{ID: config.ChatID}
					bot.Send(chat, messageText, &telebot.SendOptions{
						ParseMode: "markdown",
					})
					break
				}
			}
		}
	}
}

func getGame(gameID string) helix.Game {
	game := helix.Game{ID: "unknown", Name: "Unknown game"}

	// Try to get game from database
	var gameData string
	err := database.DB.QueryRow(
		"SELECT data FROM helix_games WHERE id = ?",
		gameID).Scan(&gameData)

	if err == nil {
		if err := json.Unmarshal([]byte(gameData), &game); err != nil {
			log.Printf("[twitchstreams] Error unmarshaling game: %v", err)
			return game
		}
		return game
	}

	// Game not found, fetch from Twitch
	gamesResponse, err := twitchClient.GetGames(&helix.GamesParams{
		IDs: []string{gameID},
	})

	if err == nil && len(gamesResponse.Data.Games) > 0 {
		game = gamesResponse.Data.Games[0]

		// Save game to database
		gameData, _ := json.Marshal(game)
		_, err = database.DB.Exec(
			"INSERT INTO helix_games (id, data) VALUES (?, ?)",
			game.ID, string(gameData))
		if err != nil {
			log.Printf("[twitchstreams] Error saving game: %v", err)
		}
	} else {
		log.Printf("[twitchstreams] Error getting twitch games: %v", err)
	}

	return game
}

func doEvery(d time.Duration, f func(time.Time)) {
	for x := range time.Tick(d) {
		f(x)
	}
}
