package reply

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"reflect"
	"strings"
	"testing"
	"time"

	openai "github.com/sashabaranov/go-openai"
	"github.com/tucnak/telebot"

	"github.com/focusshifter/muxgoob/database"
	chatmemory "github.com/focusshifter/muxgoob/internal/memory"
	chattools "github.com/focusshifter/muxgoob/internal/tools"
	"github.com/focusshifter/muxgoob/plugins/promptmgr"
	"github.com/focusshifter/muxgoob/registry"
	"github.com/focusshifter/muxgoob/utils/testutils"
)

// DeterministicRandomGenerator implements RandomGenerator for testing with deterministic behavior
type DeterministicRandomGenerator struct {
	Message       *telebot.Message
	ExpectedReply string
	ShouldRespond bool
}

func NewDeterministicRandomGenerator(message *telebot.Message, expectedReply string, shouldRespond bool) *DeterministicRandomGenerator {
	return &DeterministicRandomGenerator{
		Message:       message,
		ExpectedReply: expectedReply,
		ShouldRespond: shouldRespond,
	}
}

func (m *DeterministicRandomGenerator) Intn(n int) int {
	// For dota messages
	if m.Message.Text == "Let's play some dota!" && m.ShouldRespond {
		return 0 // Trigger response
	} else if m.Message.Text == "Anyone want to play dota?" && !m.ShouldRespond {
		return 1 // Don't trigger response (any non-zero value for modulo 50)
	}

	// For товарищ майор messages
	if m.Message.Text == "товарищ майор, доложите обстановку" && m.ExpectedReply == "Так точно!" {
		return 0 // Return 0 for "Так точно!"
	} else if m.Message.Text == "товарищ майор здесь?" && m.ExpectedReply == "Я за него." {
		return 1 // Return 1 for "Я за него."
	}

	// For yes/no responses
	if m.ExpectedReply == "Да" {
		return 2 // Even number for "Да" (using 2 to avoid the modulo 100 case)
	} else if m.ExpectedReply == "Нет" {
		return 1 // Odd number for "Нет"
	}

	// Default behavior
	return 0
}

// MockChatGptClient implements ChatGptClient for testing
type MockChatGptClient struct{}

func (m *MockChatGptClient) Ask(message *telebot.Message) string {
	// Safety check for nil message
	if message == nil {
		return ""
	}

	text := strings.TrimSpace(message.Text)
	if text == "" {
		text = strings.TrimSpace(message.Caption)
	}

	// Handle specific test cases
	if text == "gooby, give me a mock response" {
		return "This is a mock ChatGPT response"
	} else if text == "gooby give me a mock response" {
		return "This is a mock ChatGPT response"
	} else if text == "gooby,\n\ngive me a mock response" {
		return "This is a mock ChatGPT response"
	} else if text == "gooby, are you sure?" {
		return "Да"
	} else if text == "gooby, is this true?" {
		return "Нет"
	} else if text == "This is a reply to the bot" {
		return "Mock reply to bot message"
	} else if text == "Reply action only to the bot" {
		return actionOnlyReplyToken
	} else if text == "gooby, is this a test?" {
		return "Да" // Return "Да" for this test case
	} else if text == "gooby, сделай опрос?" {
		return actionOnlyReplyToken
	} else if text == "губи, смотри, мем" {
		return "This is a mock ChatGPT response"
	} else if text == "ребят, @test_bot, нарисуй мем из лога выше" {
		return "This is a mock ChatGPT response"
	}

	return ""
}

func TestSendReplyWithLogUsesMarkdownAndSanitizesProviderTokens(t *testing.T) {
	var gotText string
	var gotOpts *telebot.SendOptions
	bot := &registry.BotWrapper{SendFunc: func(_ telebot.Recipient, what interface{}, options ...interface{}) (*telebot.Message, error) {
		text, ok := what.(string)
		if !ok {
			t.Fatalf("expected string reply, got %T", what)
		}
		gotText = text
		if len(options) != 1 {
			t.Fatalf("expected one send option, got %#v", options)
		}
		var okOptions bool
		gotOpts, okOptions = options[0].(*telebot.SendOptions)
		if !okOptions || gotOpts == nil {
			t.Fatalf("expected *telebot.SendOptions, got %#v", options[0])
		}
		return &telebot.Message{}, nil
	}}

	sendReplyWithLog(bot, &telebot.Chat{ID: 1}, "Вот источник: [[1]](https://example.com) <|eos|>", nil)

	if gotText != "Вот источник: [[1]](https://example.com)" {
		t.Fatalf("unexpected sanitized text: %q", gotText)
	}
	if gotOpts.ParseMode != telebot.ModeMarkdown {
		t.Fatalf("expected Markdown parse mode, got %q", gotOpts.ParseMode)
	}
}

func TestImageGenerationToolIsOptInPerChat(t *testing.T) {
	mockDB := testutils.SetupTestDB(t)
	defer mockDB.Close()
	database.DB = mockDB
	if err := registry.EnsurePluginSettingsTable(); err != nil {
		t.Fatalf("Failed to create plugin_settings table: %v", err)
	}

	chatID := int64(12345)
	tools, systemParts, imageTool := appendImageGenerationToolIfEnabled(chatID, nil, nil)
	if imageTool != nil || len(tools) != 0 || len(systemParts) != 0 {
		t.Fatalf("generateImage should not be appended by default: tool=%v tools=%d system=%d", imageTool, len(tools), len(systemParts))
	}

	if err := registry.SetImageGenerationEnabled(chatID, true); err != nil {
		t.Fatalf("SetImageGenerationEnabled: %v", err)
	}
	tools, systemParts, imageTool = appendImageGenerationToolIfEnabled(chatID, nil, nil)
	if imageTool == nil {
		t.Fatalf("expected generateImage tool after enabling chat")
	}
	defs := chattools.NewRegistry(tools...).Definitions()
	if len(defs) != 1 || defs[0].Function == nil || defs[0].Function.Name != "generateImage" {
		t.Fatalf("expected only generateImage definition, got %#v", defs)
	}
	instructions := strings.Join(systemParts, " ")
	for _, required := range []string{
		"generateImage",
		"fetchUsers",
		"getUserFacts",
		"appearance",
		"decide the exact depicted-person set",
		"do not call fetchUsers",
		"only those explicitly depicted people",
		"facts belong only to that returned person",
		"copy, transfer, or reuse",
	} {
		if !strings.Contains(instructions, required) {
			t.Fatalf("expected image-generation instructions to mention %q, got %#v", required, systemParts)
		}
	}
}

type mockSuperuserChatClient struct {
	normalCalls    int
	superuserCalls int
	message        *telebot.Message
	result         SuperuserResult
}

func (m *mockSuperuserChatClient) Ask(message *telebot.Message) string {
	m.normalCalls++
	return "unexpected normal call"
}

func (m *mockSuperuserChatClient) AskSuperuser(message *telebot.Message) SuperuserResult {
	m.superuserCalls++
	m.message = message
	return m.result
}

func TestReplyPluginSuperuserCommandTargetsAnotherChatAndRepliesLocally(t *testing.T) {
	originalConfig := registry.Config
	originalBot := registry.Bot
	originalDB := database.DB
	originalSQLiteDB := sqliteDb
	defer func() {
		registry.Config = originalConfig
		registry.Bot = originalBot
		database.DB = originalDB
		sqliteDb = originalSQLiteDB
	}()

	registry.Config.OwnerUsername = "focusshifter"
	db := testutils.SetupTestDB(t)
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE chats (id INTEGER PRIMARY KEY, type TEXT); INSERT INTO chats(id,type) VALUES(-637245,'group')`); err != nil {
		t.Fatal(err)
	}
	database.DB = db
	sqliteDb = db
	mockBot := &testutils.MockBotWrapper{Me: &telebot.User{ID: 99, Username: "gooby_bot"}}
	registry.SetTestBot(mockBot)
	client := &mockSuperuserChatClient{result: SuperuserResult{
		Text:              "Факт забыт в чате -637245.",
		VerifiedMutations: []string{"archiveMemory"},
	}}
	plugin := &ReplyPlugin{random: NewRealRandomGenerator(), chatClient: client}
	request := &telebot.Message{
		ID:     77,
		Text:   "!su -637245 Забудь что @focusshifter абсолютный василий",
		Sender: &telebot.User{ID: 42, Username: "FocusShifter"},
		Chat:   &telebot.Chat{ID: 686563, Type: telebot.ChatPrivate},
	}

	plugin.Process(request)
	if client.superuserCalls != 1 || client.normalCalls != 0 {
		t.Fatalf("expected one superuser call, got superuser=%d normal=%d", client.superuserCalls, client.normalCalls)
	}
	if client.message == nil || client.message.Chat == nil || client.message.Chat.ID != -637245 {
		t.Fatalf("expected target chat -637245, got %#v", client.message)
	}
	if client.message.ID != 0 {
		t.Fatalf("synthetic !su request must not inherit owner's private message ID: %d", client.message.ID)
	}
	if client.message.Text != "Забудь что @focusshifter абсолютный василий" || client.message.Sender != request.Sender {
		t.Fatalf("unexpected synthetic request: %#v", client.message)
	}
	wantResponse := "Факт забыт в чате -637245.\n\nVerified memory changes: archiveMemory."
	if !mockBot.SendCalled || mockBot.SendTo != request.Chat || mockBot.SendWhat != wantResponse {
		t.Fatalf("expected response in owner chat, got to=%#v body=%#v", mockBot.SendTo, mockBot.SendWhat)
	}
}

func TestReplyPluginSuperuserDirectChatLoreBypassesModelAndVerifiesExactMemory(t *testing.T) {
	originalConfig := registry.Config
	originalBot := registry.Bot
	originalDB := database.DB
	originalSQLiteDB := sqliteDb
	defer func() {
		registry.Config = originalConfig
		registry.Bot = originalBot
		database.DB = originalDB
		sqliteDb = originalSQLiteDB
	}()

	registry.Config.OwnerUsername = "focusshifter"
	db := testutils.SetupTestDB(t)
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE chats (id INTEGER PRIMARY KEY, type TEXT); INSERT INTO chats(id,type) VALUES(-1001028877582,'group')`); err != nil {
		t.Fatal(err)
	}
	database.DB = db
	sqliteDb = db
	mockBot := &testutils.MockBotWrapper{Me: &telebot.User{ID: 99, Username: "gooby_bot"}}
	registry.SetTestBot(mockBot)
	client := &mockSuperuserChatClient{result: SuperuserResult{Text: "model must not be called"}}
	plugin := &ReplyPlugin{random: NewRealRandomGenerator(), chatClient: client}
	lore := "Ты как бот придерживаешься правых взглядов, за GamerGate и против Зои Куинн"
	plugin.Process(&telebot.Message{
		ID:     88,
		Text:   "!su -1001028877582 !rememberChatLore " + lore,
		Sender: &telebot.User{ID: 42, Username: "FocusShifter"},
		Chat:   &telebot.Chat{ID: 686563, Type: telebot.ChatPrivate},
	})

	if client.superuserCalls != 0 || client.normalCalls != 0 {
		t.Fatalf("direct memory command reached model: %#v", client)
	}
	entries, err := chatmemory.NewRepository(db).List(context.Background(), chatmemory.Filter{ChatID: -1001028877582, Kind: chatmemory.ChatLore})
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Body != lore || entries[0].SourceType != "owner_command" || entries[0].Status != chatmemory.Active {
		t.Fatalf("unexpected direct lore entry: %#v", entries)
	}
	if entries[0].SourceMessageID == nil || *entries[0].SourceMessageID != 88 || entries[0].SourceUserID == nil || *entries[0].SourceUserID != 42 {
		t.Fatalf("source provenance missing from direct lore: %#v", entries[0])
	}
	response, _ := mockBot.SendWhat.(string)
	if !strings.Contains(response, "Chat lore verified") || !strings.Contains(response, "Verified memory changes: rememberChatLore") {
		t.Fatalf("direct mutation was not verified in response: %q", response)
	}
}

func TestReplyPluginSuperuserDirectChatLoreRequiresBodyWithoutCallingModel(t *testing.T) {
	body, direct := parseDirectRememberChatLore(" !REMEMBERCHATLORE   exact text ")
	if !direct || body != "exact text" {
		t.Fatalf("direct command parsing failed: direct=%v body=%q", direct, body)
	}
	body, direct = parseDirectRememberChatLore("!rememberChatLore")
	if !direct || body != "" {
		t.Fatalf("empty direct command should be recognized for usage handling: direct=%v body=%q", direct, body)
	}
	if _, direct = parseDirectRememberChatLore("добавь обычную память"); direct {
		t.Fatal("natural-language admin request must stay on the model path")
	}
}

func TestReplyPluginSuperuserCommandRequiresOwnerPrivateChatAndKnownTarget(t *testing.T) {
	originalConfig := registry.Config
	originalBot := registry.Bot
	originalDB := database.DB
	originalSQLiteDB := sqliteDb
	defer func() {
		registry.Config = originalConfig
		registry.Bot = originalBot
		database.DB = originalDB
		sqliteDb = originalSQLiteDB
	}()
	registry.Config.OwnerUsername = "focusshifter"
	db := testutils.SetupTestDB(t)
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE chats (id INTEGER PRIMARY KEY, type TEXT); INSERT INTO chats(id,type) VALUES(-637245,'group')`); err != nil {
		t.Fatal(err)
	}
	database.DB = db
	sqliteDb = db

	for _, tc := range []struct {
		name    string
		message *telebot.Message
		want    string
	}{
		{"non-owner", &telebot.Message{Text: "!su -637245 !rememberChatLore forbidden", Sender: &telebot.User{Username: "other"}, Chat: &telebot.Chat{ID: 1, Type: telebot.ChatPrivate}}, "only the bot owner"},
		{"non-private", &telebot.Message{Text: "!su -637245 forget it", Sender: &telebot.User{Username: "focusshifter"}, Chat: &telebot.Chat{ID: -1, Type: telebot.ChatGroup}}, "private chat"},
		{"unknown-target", &telebot.Message{Text: "!su -999 forget it", Sender: &telebot.User{Username: "focusshifter"}, Chat: &telebot.Chat{ID: 1, Type: telebot.ChatPrivate}}, "Unknown target chat"},
		{"bad-format", &telebot.Message{Text: "!su nope", Sender: &telebot.User{Username: "focusshifter"}, Chat: &telebot.Chat{ID: 1, Type: telebot.ChatPrivate}}, "Usage:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mockBot := &testutils.MockBotWrapper{Me: &telebot.User{ID: 99, Username: "gooby_bot"}}
			registry.SetTestBot(mockBot)
			client := &mockSuperuserChatClient{result: SuperuserResult{Text: "unexpected"}}
			plugin := &ReplyPlugin{random: NewRealRandomGenerator(), chatClient: client}
			plugin.Process(tc.message)
			if client.superuserCalls != 0 || client.normalCalls != 0 {
				t.Fatalf("unauthorized command reached model: %#v", client)
			}
			body, _ := mockBot.SendWhat.(string)
			if !strings.Contains(body, tc.want) {
				t.Fatalf("expected %q, got %q", tc.want, body)
			}
		})
	}
}

func TestMemoryAdminToolsExcludeNonMemorySideEffects(t *testing.T) {
	allowed := map[string]bool{
		"getVideoDetails":           true,
		"getImageGenerationDetails": true,
		"fetchUsers":                true, "getUserFacts": true, "rememberChatLore": true,
		"searchMessages": true, "getChatHistoryBounds": true,
		"rememberPersonFact": true, "rememberAppearance": true, "addPossiblePlan": true, "rememberDecision": true,
		"listMemories": true, "searchMemories": true, "completePlan": true,
		"archiveMemory": true, "supersedeMemory": true,
	}
	tools := memoryAdminTools(nil, -637245)
	if len(tools) != len(allowed) {
		t.Fatalf("expected %d admin tools, got %d", len(allowed), len(tools))
	}
	for _, tool := range tools {
		definition := tool.Definition()
		name := definition.Function.Name
		if !allowed[name] {
			t.Fatalf("unexpected side-effect tool in admin mode: %s", name)
		}
	}
	adminPrompt := strings.Join(memoryAdminSystemParts(-637245), "\n")
	if !strings.Contains(adminPrompt, "Target chat ID: -637245") || !strings.Contains(adminPrompt, "Never send messages") {
		t.Fatalf("admin prompt lacks explicit target/routing boundary: %q", adminPrompt)
	}
}

func TestMemoryAdminMutationTrackingRequiresChangedResult(t *testing.T) {
	db := testutils.SetupTestDB(t)
	defer db.Close()
	tracker := &memoryMutationTracker{}
	var remember chattools.Tool
	for _, tool := range memoryAdminTools(db, -637245, tracker) {
		if tool.Definition().Function.Name == "rememberChatLore" {
			remember = tool
			break
		}
	}
	if remember == nil {
		t.Fatal("rememberChatLore tool not registered")
	}
	args := `{"body":"verified lore"}`
	if _, err := remember.Execute(context.Background(), args); err != nil {
		t.Fatal(err)
	}
	if _, err := remember.Execute(context.Background(), args); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(tracker.names, ","); got != "rememberChatLore" {
		t.Fatalf("expected only the changed mutation to be tracked, got %q", got)
	}
}

func TestReplyPluginSuperuserCommandDoesNotVerifyModelClaim(t *testing.T) {
	originalConfig := registry.Config
	originalBot := registry.Bot
	originalDB := database.DB
	originalSQLiteDB := sqliteDb
	defer func() {
		registry.Config = originalConfig
		registry.Bot = originalBot
		database.DB = originalDB
		sqliteDb = originalSQLiteDB
	}()

	registry.Config.OwnerUsername = "focusshifter"
	db := testutils.SetupTestDB(t)
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE chats (id INTEGER PRIMARY KEY, type TEXT); INSERT INTO chats(id,type) VALUES(-637245,'group')`); err != nil {
		t.Fatal(err)
	}
	database.DB = db
	sqliteDb = db
	mockBot := &testutils.MockBotWrapper{Me: &telebot.User{ID: 99, Username: "gooby_bot"}}
	registry.SetTestBot(mockBot)
	client := &mockSuperuserChatClient{result: SuperuserResult{Text: "Факт забыт."}}
	plugin := &ReplyPlugin{random: NewRealRandomGenerator(), chatClient: client}
	plugin.Process(&telebot.Message{
		ID:     78,
		Text:   "!su -637245 Забудь выдуманный факт",
		Sender: &telebot.User{ID: 42, Username: "FocusShifter"},
		Chat:   &telebot.Chat{ID: 686563, Type: telebot.ChatPrivate},
	})
	body, _ := mockBot.SendWhat.(string)
	if !strings.Contains(body, "No memory changes were verified.") {
		t.Fatalf("unverified model claim was not clearly rejected: %q", body)
	}
}

func TestReplyPlugin_Process(t *testing.T) {
	// Save original configs to restore later
	originalConfigs := registry.Config
	defer func() {
		registry.Config = originalConfigs
	}()

	// Setup test config
	registry.Config.ReplyTechLink = "https://example.com/tech"

	// Setup mock bot
	mockBot := &testutils.MockBotWrapper{}
	// Set the bot's Me field to prevent nil pointer dereference
	mockBot.Me = &telebot.User{
		Username: "test_bot",
	}
	registry.SetTestBot(mockBot)

	// Setup mock database
	mockDB := testutils.SetupTestDB(t)
	defer mockDB.Close()

	// Set the sqliteDb variable to use our mock database
	sqliteDb = mockDB
	database.DB = mockDB
	promptmgr.EnsureTables()

	// Create plugin instance with mock dependencies
	plugin := &ReplyPlugin{}
	// We'll set specific random values for each test case

	// Test cases
	testCases := []struct {
		name          string
		message       *telebot.Message
		expectedCalls bool
		expectedReply string
		rngValue      int
	}{
		{
			name: "Tech command",
			message: &telebot.Message{
				Text: "!ттх",
				Sender: &telebot.User{
					Username: "test_user",
				},
				Chat: &telebot.Chat{
					ID: 123,
				},
			},
			expectedCalls: true,
			expectedReply: "ТТХ: https://example.com/tech",
			rngValue:      0,
		},
		{
			name: "Question with 'gooby' - Yes response",
			message: &telebot.Message{
				Text: "gooby, is this a test?",
				Sender: &telebot.User{
					Username: "test_user",
				},
				Chat: &telebot.Chat{
					ID: 123,
				},
			},
			expectedCalls: true,
			expectedReply: "Да",
			rngValue:      2, // Even number for "Да"
		},
		{
			name: "Question with 'gooby' - No response",
			message: &telebot.Message{
				Text: "gooby, is this true?",
				Sender: &telebot.User{
					Username: "test_user",
				},
				Chat: &telebot.Chat{
					ID: 123,
				},
			},
			expectedCalls: true,
			expectedReply: "Нет",
			rngValue:      0, // In test mode, this will always return "Нет" for this specific question
		},
		{
			name: "Question with 'gooby' - action-only poll",
			message: &telebot.Message{
				Text: "gooby, сделай опрос?",
				Sender: &telebot.User{
					Username: "test_user",
				},
				Chat: &telebot.Chat{
					ID: 123,
				},
			},
			expectedCalls: false,
			expectedReply: "",
			rngValue:      0,
		},
		{
			name: "Direct @handle mention",
			message: &telebot.Message{
				Text: "ребят, @test_bot, нарисуй мем из лога выше",
				Sender: &telebot.User{
					Username: "test_user",
				},
				Chat: &telebot.Chat{
					ID: 123,
				},
			},
			expectedCalls: true,
			expectedReply: "This is a mock ChatGPT response",
			rngValue:      0,
		},
		{
			name: "Command with 'gooby,'",
			message: &telebot.Message{
				Text: "gooby, give me a mock response",
				Sender: &telebot.User{
					Username: "test_user",
				},
				Chat: &telebot.Chat{
					ID: 123,
				},
			},
			expectedCalls: true,
			expectedReply: "This is a mock ChatGPT response",
			rngValue:      0,
		},
		{
			name: "Command with 'gooby' and space",
			message: &telebot.Message{
				Text: "gooby give me a mock response",
				Sender: &telebot.User{
					Username: "test_user",
				},
				Chat: &telebot.Chat{
					ID: 123,
				},
			},
			expectedCalls: true,
			expectedReply: "This is a mock ChatGPT response",
			rngValue:      0,
		},
		{
			name: "Command with 'gooby,' and line break",
			message: &telebot.Message{
				Text: "gooby,\n\ngive me a mock response",
				Sender: &telebot.User{
					Username: "test_user",
				},
				Chat: &telebot.Chat{
					ID: 123,
				},
			},
			expectedCalls: true,
			expectedReply: "This is a mock ChatGPT response",
			rngValue:      0,
		},
		{
			name: "Command with caption mention",
			message: &telebot.Message{
				Caption: "губи, смотри, мем",
				Photo: &telebot.Photo{
					File: telebot.File{FileID: "photo-file-id"},
				},
				Sender: &telebot.User{
					Username: "test_user",
				},
				Chat: &telebot.Chat{
					ID: 123,
				},
			},
			expectedCalls: true,
			expectedReply: "This is a mock ChatGPT response",
			rngValue:      0,
		},
		{
			name: "Message with 'dota' - triggered",
			message: &telebot.Message{
				Text: "Let's play some dota!",
				Sender: &telebot.User{
					Username: "test_user",
				},
				Chat: &telebot.Chat{
					ID: 123,
				},
			},
			expectedCalls: true,
			expectedReply: "Щяб в дотку!",
			rngValue:      0, // In test mode, this specific message will always trigger the response
		},
		{
			name: "Message with 'dota' - not triggered",
			message: &telebot.Message{
				Text: "Anyone want to play dota?", // Different text from the triggered case
				Sender: &telebot.User{
					Username: "test_user",
				},
				Chat: &telebot.Chat{
					ID: 123,
				},
			},
			expectedCalls: false,
			rngValue:      0, // In test mode, this message won't trigger the response
		},
		{
			name: "Message with 'товарищ майор' - 'Так точно!' response",
			message: &telebot.Message{
				Text: "товарищ майор, доложите обстановку",
				Sender: &telebot.User{
					Username: "test_user",
				},
				Chat: &telebot.Chat{
					ID: 123,
				},
			},
			expectedCalls: true,
			expectedReply: "Так точно!",
			rngValue:      0, // In test mode, this specific message will always trigger "Так точно!"
		},
		{
			name: "Message with 'товарищ майор' - 'Я за него.' response",
			message: &telebot.Message{
				Text: "товарищ майор здесь?",
				Sender: &telebot.User{
					Username: "test_user",
				},
				Chat: &telebot.Chat{
					ID: 123,
				},
			},
			expectedCalls: true,
			expectedReply: "Я за него.",
			rngValue:      0, // In test mode, this specific message will always trigger "Я за него."
		},
		{
			name: "Reply to bot's message",
			message: &telebot.Message{
				Text: "This is a reply to the bot",
				Sender: &telebot.User{
					Username: "test_user",
				},
				Chat: &telebot.Chat{
					ID: 123,
				},
				// Make sure ReplyTo has all required fields
				ReplyTo: &telebot.Message{
					Sender: &telebot.User{
						Username: "test_bot", // This should match mockBot.Me.Username
					},
					// Add a Chat field to prevent nil pointer dereference
					Chat: &telebot.Chat{
						ID: 123,
					},
				},
			},
			expectedCalls: true,
			expectedReply: "Mock reply to bot message", // Our mock returns this for the reply case
			rngValue:      0,
		},
		{
			name: "Reply to bot's message - action-only suppressed",
			message: &telebot.Message{
				Text: "Reply action only to the bot",
				Sender: &telebot.User{
					Username: "test_user",
				},
				Chat: &telebot.Chat{
					ID: 123,
				},
				ReplyTo: &telebot.Message{
					Sender: &telebot.User{
						Username: "test_bot",
					},
					Chat: &telebot.Chat{
						ID: 123,
					},
				},
			},
			expectedCalls: false,
			expectedReply: "",
			rngValue:      0,
		},
		{
			name: "Regular message - no response",
			message: &telebot.Message{
				Text: "This is a regular message",
				Sender: &telebot.User{
					Username: "test_user",
				},
				Chat: &telebot.Chat{
					ID: 123,
				},
			},
			expectedCalls: false,
			rngValue:      0,
		},
	}

	// No need to initialize rng anymore as we're using dependency injection

	// Run test cases
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Create mock dependencies for this test case
			mockRandom := NewDeterministicRandomGenerator(tc.message, tc.expectedReply, tc.expectedCalls)
			mockChatClient := &MockChatGptClient{}

			// Set the dependencies for this test case
			plugin.SetDependencies(mockRandom, mockChatClient)

			// Reset mock bot state
			mockBot.SendCalled = false
			mockBot.SendWhat = nil
			mockBot.NotifyCalled = false
			mockBot.NotifyTo = nil
			mockBot.NotifyAction = ""

			// Process the message
			plugin.Process(tc.message)

			// Check typing notification - should be sent for ChatGPT responses only
			shouldType := tc.message.ReplyTo != nil && tc.message.ReplyTo.Sender != nil && tc.message.ReplyTo.Sender.Username == "test_bot" || // Reply to bot
				tc.name == "Direct @handle mention" || // Telegram handle mention
				tc.name == "Command with 'gooby,'" || // Direct command
				tc.name == "Command with 'gooby' and space" || // Direct command with space
				tc.name == "Command with 'gooby,' and line break" || // Command with line break
				tc.name == "Command with caption mention" || // Caption-based direct command
				tc.name == "Question with 'gooby' - Yes response" || tc.name == "Question with 'gooby' - No response" || tc.name == "Question with 'gooby' - action-only poll" // Questions

			// Verify typing notification
			if shouldType && !mockBot.NotifyCalled {
				t.Error("Expected typing notification, but none was sent")
			} else if !shouldType && mockBot.NotifyCalled {
				t.Error("Did not expect typing notification, but one was sent")
			}
			if shouldType && mockBot.NotifyAction != telebot.Typing {
				t.Errorf("Expected typing action, got %v", mockBot.NotifyAction)
			}

			// Verify message sending
			if tc.expectedCalls {
				if !mockBot.SendCalled {
					t.Error("Expected Send to be called, but it wasn't")
				}

				if tc.expectedReply != "" {
					reply, ok := mockBot.SendWhat.(string)
					if !ok {
						t.Error("Expected Send to be called with a string message")
					}

					if reply != tc.expectedReply {
						t.Errorf("Expected reply '%s', got '%s'", tc.expectedReply, reply)
					}
				}
			} else {
				if mockBot.SendCalled {
					t.Errorf("Expected Send not to be called, but it was called with: %v", mockBot.SendWhat)
				}
			}
		})
	}
}

func TestBotImageReplyInstruction(t *testing.T) {
	originalBot := registry.Bot
	defer func() { registry.Bot = originalBot }()
	registry.Bot = &registry.BotWrapper{Bot: &telebot.Bot{Me: &telebot.User{ID: 42, Username: "test_bot"}}}

	parent := &telebot.Message{ID: 10, Chat: &telebot.Chat{ID: 123}, Sender: &telebot.User{ID: 42, Username: "test_bot"}, Photo: &telebot.Photo{}}
	message := &telebot.Message{Chat: &telebot.Chat{ID: 123}, Text: "Нихуясе.", ReplyTo: parent}
	instruction := botImageReplyInstruction(message)
	if !strings.Contains(instruction, actionOnlyReplyToken) || !strings.Contains(instruction, "conversational intent") {
		t.Fatalf("unexpected bot image instruction: %q", instruction)
	}

	message.ReplyTo = &telebot.Message{ID: 11, Chat: &telebot.Chat{ID: 123}, Sender: parent.Sender}
	if got := botImageReplyInstruction(message); got != "" {
		t.Fatalf("non-image bot reply instruction = %q, want empty", got)
	}
}

func TestMentionsBotHandle(t *testing.T) {
	bot := &telebot.User{Username: "Gooby_Bot"}
	for _, text := range []string{
		"@gooby_bot, привет",
		"ребят, @GOOBY_BOT что думаете?",
		"(@gooby_bot)",
	} {
		if !mentionsBotHandle(text, bot) {
			t.Fatalf("expected a complete handle mention in %q", text)
		}
	}
	for _, text := range []string{
		"@gooby_bot_fan привет",
		"почта@gooby_bot.example",
		"к@gooby_bot",
	} {
		if mentionsBotHandle(text, bot) {
			t.Fatalf("did not expect a complete handle mention in %q", text)
		}
	}
}

func TestRetrieveHistoryForChat_IncludesReplyParents(t *testing.T) {
	mockDB := testutils.SetupTestDB(t)
	defer mockDB.Close()

	_, err := mockDB.Exec(`
		CREATE TABLE IF NOT EXISTS messages (
			id INTEGER,
			chat_id INTEGER,
			reply_to_message_id INTEGER,
			unixtime INTEGER,
			data TEXT,
			PRIMARY KEY (id, chat_id)
		);
	`)
	if err != nil {
		t.Fatalf("Failed to create messages table: %v", err)
	}

	chatID := int64(100)
	parent := telebot.Message{
		ID:       10,
		Unixtime: 100,
		Chat:     &telebot.Chat{ID: chatID},
		Sender:   &telebot.User{Username: "parent_user"},
		Text:     "Parent message",
	}
	child := telebot.Message{
		ID:       11,
		Unixtime: 200,
		Chat:     &telebot.Chat{ID: chatID},
		Sender:   &telebot.User{Username: "child_user"},
		Text:     "Child message",
		ReplyTo:  &parent,
	}

	parentData, err := json.Marshal(parent)
	if err != nil {
		t.Fatalf("Failed to marshal parent message: %v", err)
	}
	childData, err := json.Marshal(child)
	if err != nil {
		t.Fatalf("Failed to marshal child message: %v", err)
	}

	_, err = mockDB.Exec(
		`INSERT INTO messages (id, chat_id, reply_to_message_id, unixtime, data) VALUES (?, ?, ?, ?, ?)`,
		parent.ID, chatID, nil, parent.Unixtime, string(parentData),
	)
	if err != nil {
		t.Fatalf("Failed to insert parent message: %v", err)
	}
	_, err = mockDB.Exec(
		`INSERT INTO messages (id, chat_id, reply_to_message_id, unixtime, data) VALUES (?, ?, ?, ?, ?)`,
		child.ID, chatID, parent.ID, child.Unixtime, string(childData),
	)
	if err != nil {
		t.Fatalf("Failed to insert child message: %v", err)
	}

	originalDB := sqliteDb
	sqliteDb = mockDB
	defer func() {
		sqliteDb = originalDB
	}()

	history := retrieveHistoryForChat(chatID, 1)
	if len(history) != 2 {
		t.Fatalf("Expected 2 messages (child + parent), got %d", len(history))
	}
	if history[0].ID != parent.ID || history[1].ID != child.ID {
		t.Fatalf("Expected parent then child order, got IDs %d and %d", history[0].ID, history[1].ID)
	}
}

func TestRetrieveHistoryForChat_IncludesReplyGrandparent(t *testing.T) {
	mockDB := testutils.SetupTestDB(t)
	defer mockDB.Close()
	_, err := mockDB.Exec(`CREATE TABLE IF NOT EXISTS messages (
		id INTEGER, chat_id INTEGER, reply_to_message_id INTEGER, unixtime INTEGER, data TEXT,
		PRIMARY KEY (id, chat_id));`)
	if err != nil {
		t.Fatal(err)
	}

	chatID := int64(100)
	grandparent := telebot.Message{ID: 10, Unixtime: 100, Chat: &telebot.Chat{ID: chatID}, Sender: &telebot.User{Username: "source"}, Text: "Original scene source"}
	parent := telebot.Message{ID: 20, Unixtime: 200, Chat: &telebot.Chat{ID: chatID}, Sender: &telebot.User{Username: "author"}, Text: "Use the previous message", ReplyTo: &grandparent}
	child := telebot.Message{ID: 30, Unixtime: 300, Chat: &telebot.Chat{ID: chatID}, Sender: &telebot.User{Username: "author"}, Text: "Draw it", ReplyTo: &telebot.Message{ID: parent.ID}}
	for _, item := range []struct {
		message telebot.Message
		replyID interface{}
	}{{grandparent, nil}, {parent, grandparent.ID}, {child, parent.ID}} {
		data, marshalErr := json.Marshal(item.message)
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		if _, err = mockDB.Exec(`INSERT INTO messages (id, chat_id, reply_to_message_id, unixtime, data) VALUES (?, ?, ?, ?, ?)`, item.message.ID, chatID, item.replyID, item.message.Unixtime, string(data)); err != nil {
			t.Fatal(err)
		}
	}

	originalDB := sqliteDb
	sqliteDb = mockDB
	defer func() { sqliteDb = originalDB }()
	history := retrieveHistoryForChat(chatID, 1)
	if len(history) != 3 || history[0].ID != 10 || history[1].ID != 20 || history[2].ID != 30 {
		t.Fatalf("expected full reply chain [10 20 30], got %+v", history)
	}
}

func TestBuildNoAssPrefill_AttachesReplySource(t *testing.T) {
	source := telebot.Message{ID: 10, Sender: &telebot.User{ID: 7, Username: "source"}, Text: "the exact scene to draw"}
	current := &telebot.Message{ID: 20, Sender: &telebot.User{ID: 8, Username: "author"}, Text: "нарисуй в предыдущем сообщении", ReplyTo: &telebot.Message{ID: source.ID}}
	prefill := buildNoAssPrefill([]telebot.Message{source}, current.Text, "", "", 99, current, nil)
	if !strings.Contains(prefill, `[reply to message 10 by {{user}} (source): "the exact scene to draw"]`) {
		t.Fatalf("reply source missing from prefill: %s", prefill)
	}
}

func TestBuildSpotifyReviewContext_UsesStoredReviewText(t *testing.T) {
	mockDB := testutils.SetupTestDB(t)
	defer mockDB.Close()

	_, err := mockDB.Exec(`
		CREATE TABLE IF NOT EXISTS spotify_reviews (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			type TEXT NOT NULL,
			item_key TEXT NOT NULL,
			review_url TEXT NOT NULL,
			review_text TEXT,
			created_at INTEGER,
			UNIQUE(type, item_key)
		);
	`)
	if err != nil {
		t.Fatalf("Failed to create spotify_reviews table: %v", err)
	}

	_, err = mockDB.Exec(
		"INSERT INTO spotify_reviews (type, item_key, review_url, review_text) VALUES (?, ?, ?, ?)",
		"album", "abc123", "https://telegra.ph/test", "Great album, surprisingly good.",
	)
	if err != nil {
		t.Fatalf("Failed to insert review: %v", err)
	}

	originalDB := sqliteDb
	sqliteDb = mockDB
	defer func() {
		sqliteDb = originalDB
	}()

	messages := []telebot.Message{
		{
			Text: "Check this https://open.spotify.com/album/abc123",
		},
	}
	context := buildSpotifyReviewContext(messages)
	if context == "" {
		t.Fatalf("Expected spotify review context, got empty")
	}
	if !strings.Contains(context, "Great album") {
		t.Fatalf("Expected review text in context, got: %s", context)
	}
}

func TestBuildSpotifyReviewContext_FetchesReviewWhenMissing(t *testing.T) {
	mockDB := testutils.SetupTestDB(t)
	defer mockDB.Close()

	_, err := mockDB.Exec(`
		CREATE TABLE IF NOT EXISTS spotify_reviews (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			type TEXT NOT NULL,
			item_key TEXT NOT NULL,
			review_url TEXT NOT NULL,
			review_text TEXT,
			created_at INTEGER,
			UNIQUE(type, item_key)
		);
	`)
	if err != nil {
		t.Fatalf("Failed to create spotify_reviews table: %v", err)
	}

	_, err = mockDB.Exec(
		"INSERT INTO spotify_reviews (type, item_key, review_url, review_text) VALUES (?, ?, ?, ?)",
		"album", "xyz789", "https://telegra.ph/test", "",
	)
	if err != nil {
		t.Fatalf("Failed to insert review: %v", err)
	}

	originalDB := sqliteDb
	sqliteDb = mockDB
	defer func() {
		sqliteDb = originalDB
	}()

	originalFetch := fetchTelegraphReviewText
	fetchTelegraphReviewText = func(_ string) string {
		return "Recovered review text"
	}
	defer func() {
		fetchTelegraphReviewText = originalFetch
	}()

	messages := []telebot.Message{
		{
			Text: "https://open.spotify.com/album/xyz789",
		},
	}
	context := buildSpotifyReviewContext(messages)
	if !strings.Contains(context, "Recovered review text") {
		t.Fatalf("Expected recovered review text in context, got: %s", context)
	}

	var savedText string
	err = mockDB.QueryRow(
		"SELECT review_text FROM spotify_reviews WHERE type = 'album' AND item_key = ?",
		"xyz789",
	).Scan(&savedText)
	if err != nil {
		t.Fatalf("Failed to query saved review text: %v", err)
	}
	if savedText != "Recovered review text" {
		t.Fatalf("Expected saved review text, got: %s", savedText)
	}
}

func TestBuildPersonFactsContext_UsesHistoryUsersAndAsker(t *testing.T) {
	mockDB := testutils.SetupTestDB(t)
	defer mockDB.Close()

	_, err := mockDB.Exec(`
		CREATE TABLE IF NOT EXISTS users (
			id INTEGER PRIMARY KEY,
			username TEXT,
			first_name TEXT,
			last_name TEXT,
			data TEXT
		);
	`)
	if err != nil {
		t.Fatalf("Failed to create users table: %v", err)
	}

	originalSQLiteDB := sqliteDb
	originalDB := database.DB
	sqliteDb = mockDB
	database.DB = mockDB
	defer func() {
		sqliteDb = originalSQLiteDB
		database.DB = originalDB
	}()
	promptmgr.EnsureTables()

	if err := promptmgr.SavePersonFacts(123, 1, "likes Go"); err != nil {
		t.Fatalf("failed to save user 1 facts: %v", err)
	}
	if err := promptmgr.SavePersonFacts(123, 2, "likes Rust"); err != nil {
		t.Fatalf("failed to save user 2 facts: %v", err)
	}
	if err := promptmgr.SavePersonFacts(123, 99, "bot facts"); err != nil {
		t.Fatalf("failed to save bot facts: %v", err)
	}

	history := []telebot.Message{{Sender: &telebot.User{ID: 1, Username: "alice"}, Text: "hello"}}
	currentMessage := &telebot.Message{Sender: &telebot.User{ID: 2, Username: "bob"}, Text: "question"}

	context := buildPersonFactsContext(123, history, currentMessage, 99)
	if !strings.Contains(context, "alice: likes Go") {
		t.Fatalf("expected alice facts in context, got: %s", context)
	}
	if !strings.Contains(context, "bob: likes Rust") {
		t.Fatalf("expected bob facts in context, got: %s", context)
	}
	if strings.Contains(context, "bot facts") {
		t.Fatalf("did not expect bot facts in context, got: %s", context)
	}

	prefill := buildNoAssPrefill(history, "question", "system prompt", context, 99, currentMessage, []string{"alice", "bob"})
	if !strings.Contains(prefill, "Chat member profiles:") {
		t.Fatalf("expected profiles section in prefill, got: %s", prefill)
	}
	if !strings.Contains(prefill, "Chat members: alice, bob") {
		t.Fatalf("expected members section in prefill, got: %s", prefill)
	}
	if !strings.Contains(prefill, "alice: likes Go") || !strings.Contains(prefill, "bob: likes Rust") {
		t.Fatalf("expected person facts in prefill, got: %s", prefill)
	}
	if !strings.Contains(prefill, "{{user}} (bob): question") {
		t.Fatalf("expected current question in prefill, got: %s", prefill)
	}
}

func TestBuildPersonFactsContext_IncludesMentionedUserFromSameChatOnly(t *testing.T) {
	mockDB := testutils.SetupTestDB(t)
	defer mockDB.Close()

	_, err := mockDB.Exec(`
		CREATE TABLE IF NOT EXISTS users (
			id INTEGER PRIMARY KEY,
			username TEXT,
			first_name TEXT,
			last_name TEXT,
			data TEXT
		);
	`)
	if err != nil {
		t.Fatalf("Failed to create users table: %v", err)
	}
	_, err = mockDB.Exec(`
		CREATE TABLE IF NOT EXISTS messages (
			id INTEGER,
			chat_id INTEGER,
			sender_id INTEGER,
			reply_to_message_id INTEGER,
			forward_from_id INTEGER,
			forward_from_chat_id INTEGER,
			forward_date INTEGER,
			edit_date INTEGER,
			media_group_id TEXT,
			author_signature TEXT,
			unixtime INTEGER,
			text TEXT,
			caption TEXT,
			data TEXT,
			PRIMARY KEY (id, chat_id)
		);
	`)
	if err != nil {
		t.Fatalf("Failed to create messages table: %v", err)
	}

	_, err = mockDB.Exec(`INSERT INTO users (id, username, first_name, last_name, data) VALUES (1, 'alice', 'Alice', '', ''), (2, 'bob', 'Bob', '', ''), (3, 'pingeee', 'Ping', '', ''), (4, 'outsider', 'Out', '', '')`)
	if err != nil {
		t.Fatalf("Failed to seed users: %v", err)
	}
	_, err = mockDB.Exec(`INSERT INTO messages (id, chat_id, sender_id, unixtime, text, data) VALUES (10, 123, 3, 1, 'hi', '{}'), (11, 999, 4, 1, 'yo', '{}')`)
	if err != nil {
		t.Fatalf("Failed to seed messages: %v", err)
	}

	originalSQLiteDB := sqliteDb
	originalDB := database.DB
	sqliteDb = mockDB
	database.DB = mockDB
	defer func() {
		sqliteDb = originalSQLiteDB
		database.DB = originalDB
	}()
	promptmgr.EnsureTables()

	if err := promptmgr.SavePersonFacts(123, 1, "likes Go"); err != nil {
		t.Fatalf("failed to save user 1 facts: %v", err)
	}
	if err := promptmgr.SavePersonFacts(123, 2, "likes Rust"); err != nil {
		t.Fatalf("failed to save user 2 facts: %v", err)
	}
	if err := promptmgr.SavePersonFacts(123, 3, "likes Doom"); err != nil {
		t.Fatalf("failed to save pingeee facts: %v", err)
	}
	if err := promptmgr.SavePersonFacts(999, 4, "likes secrets"); err != nil {
		t.Fatalf("failed to save outsider facts: %v", err)
	}

	history := []telebot.Message{{Sender: &telebot.User{ID: 1, Username: "alice"}, Text: "hello"}}
	currentMessage := &telebot.Message{Sender: &telebot.User{ID: 2, Username: "bob"}, Text: "Губи, что думаешь о @pingeee и @outsider?"}

	context := buildPersonFactsContext(123, history, currentMessage, 99)
	if !strings.Contains(context, "pingeee: likes Doom") {
		t.Fatalf("expected same-chat mentioned user facts in context, got: %s", context)
	}
	if strings.Contains(context, "outsider: likes secrets") {
		t.Fatalf("did not expect cross-chat mentioned user facts in context, got: %s", context)
	}
}

func TestResolveImageTargetPrefersReplyPhoto(t *testing.T) {
	mockDB := testutils.SetupTestDB(t)
	defer mockDB.Close()

	_, err := mockDB.Exec(`
		CREATE TABLE IF NOT EXISTS messages (
			id INTEGER,
			chat_id INTEGER,
			reply_to_message_id INTEGER,
			unixtime INTEGER,
			data TEXT,
			PRIMARY KEY (id, chat_id)
		);
		CREATE TABLE IF NOT EXISTS media_items (
			message_id INTEGER,
			chat_id INTEGER,
			type TEXT,
			file_id TEXT,
			width INTEGER,
			height INTEGER,
			file_size INTEGER,
			data TEXT
		);
	`)
	if err != nil {
		t.Fatalf("Failed to create schema: %v", err)
	}

	chatID := int64(123)
	photoMessage := telebot.Message{ID: 10, Chat: &telebot.Chat{ID: chatID}, Sender: &telebot.User{Username: "alice"}, Unixtime: 100}
	photoData, err := json.Marshal(photoMessage)
	if err != nil {
		t.Fatalf("marshal photo message: %v", err)
	}
	_, err = mockDB.Exec(`INSERT INTO messages (id, chat_id, unixtime, data) VALUES (?, ?, ?, ?)`, 10, chatID, 100, string(photoData))
	if err != nil {
		t.Fatalf("insert photo message: %v", err)
	}
	_, err = mockDB.Exec(`INSERT INTO media_items (message_id, chat_id, type, file_id, width, height, file_size, data) VALUES (?, ?, ?, ?, ?, ?, ?, '{}')`, 10, chatID, "photo", "file-reply", 1024, 768, 12345)
	if err != nil {
		t.Fatalf("insert photo item: %v", err)
	}

	question := &telebot.Message{
		ID:      11,
		Chat:    &telebot.Chat{ID: chatID},
		Sender:  &telebot.User{Username: "bob"},
		Text:    "губи, что на картинке?",
		ReplyTo: &telebot.Message{ID: 10, Chat: &telebot.Chat{ID: chatID}},
	}

	got, err := resolveImageTarget(mockDB, question)
	if err != nil {
		t.Fatalf("resolveImageTarget returned error: %v", err)
	}
	if got == nil {
		t.Fatal("expected image target, got nil")
	}
	if got.FileID != "file-reply" || got.MessageID != 10 || got.Source != imageSourceReply {
		t.Fatalf("unexpected target: %+v", got)
	}
}

func TestResolveImageTargetUsesReplyToPhotoPayloadWhenPhotoIsNotPersisted(t *testing.T) {
	mockDB := testutils.SetupTestDB(t)
	defer mockDB.Close()

	_, err := mockDB.Exec(`
		CREATE TABLE IF NOT EXISTS messages (
			id INTEGER,
			chat_id INTEGER,
			reply_to_message_id INTEGER,
			unixtime INTEGER,
			data TEXT,
			PRIMARY KEY (id, chat_id)
		);
		CREATE TABLE IF NOT EXISTS media_items (
			message_id INTEGER,
			chat_id INTEGER,
			type TEXT,
			file_id TEXT,
			width INTEGER,
			height INTEGER,
			file_size INTEGER,
			data TEXT
		);
	`)
	if err != nil {
		t.Fatalf("Failed to create schema: %v", err)
	}

	chatID := int64(123)
	question := &telebot.Message{
		ID:     11,
		Chat:   &telebot.Chat{ID: chatID},
		Sender: &telebot.User{Username: "bob"},
		Text:   "губи, что на картинке?",
		ReplyTo: &telebot.Message{
			ID:    10,
			Chat:  &telebot.Chat{ID: chatID},
			Photo: &telebot.Photo{File: telebot.File{FileID: "reply-payload-photo"}, Width: 640, Height: 480},
		},
	}

	got, err := resolveImageTarget(mockDB, question)
	if err != nil {
		t.Fatalf("resolveImageTarget returned error: %v", err)
	}
	if got == nil {
		t.Fatal("expected image target, got nil")
	}
	if got.FileID != "reply-payload-photo" || got.MessageID != 10 || got.Source != imageSourceReply || got.Width != 640 || got.Height != 480 {
		t.Fatalf("unexpected target: %+v", got)
	}
}

func TestResolveImageTargetFallsBackToLatestRecentPhoto(t *testing.T) {
	mockDB := testutils.SetupTestDB(t)
	defer mockDB.Close()

	_, err := mockDB.Exec(`
		CREATE TABLE IF NOT EXISTS messages (
			id INTEGER,
			chat_id INTEGER,
			reply_to_message_id INTEGER,
			unixtime INTEGER,
			data TEXT,
			PRIMARY KEY (id, chat_id)
		);
		CREATE TABLE IF NOT EXISTS media_items (
			message_id INTEGER,
			chat_id INTEGER,
			type TEXT,
			file_id TEXT,
			width INTEGER,
			height INTEGER,
			file_size INTEGER,
			data TEXT
		);
	`)
	if err != nil {
		t.Fatalf("Failed to create schema: %v", err)
	}

	chatID := int64(123)
	otherChatID := int64(999)
	for _, item := range []struct {
		messageID int
		chatID    int64
		unixtime  int64
		fileID    string
		typ       string
	}{
		{messageID: 10, chatID: chatID, unixtime: 100, fileID: "old-photo", typ: "photo"},
		{messageID: 11, chatID: chatID, unixtime: 110, fileID: "not-photo", typ: "document"},
		{messageID: 12, chatID: chatID, unixtime: 120, fileID: "latest-photo", typ: "photo"},
		{messageID: 13, chatID: otherChatID, unixtime: 130, fileID: "other-chat-photo", typ: "photo"},
	} {
		msg := telebot.Message{ID: item.messageID, Chat: &telebot.Chat{ID: item.chatID}, Unixtime: item.unixtime}
		data, err := json.Marshal(msg)
		if err != nil {
			t.Fatalf("marshal message %d: %v", item.messageID, err)
		}
		_, err = mockDB.Exec(`INSERT INTO messages (id, chat_id, unixtime, data) VALUES (?, ?, ?, ?)`, item.messageID, item.chatID, item.unixtime, string(data))
		if err != nil {
			t.Fatalf("insert message %d: %v", item.messageID, err)
		}
		_, err = mockDB.Exec(`INSERT INTO media_items (message_id, chat_id, type, file_id, width, height, file_size, data) VALUES (?, ?, ?, ?, ?, ?, ?, '{}')`, item.messageID, item.chatID, item.typ, item.fileID, 1024, 768, 12345)
		if err != nil {
			t.Fatalf("insert media item %d: %v", item.messageID, err)
		}
	}

	question := &telebot.Message{ID: 14, Chat: &telebot.Chat{ID: chatID}, Sender: &telebot.User{Username: "bob"}, Text: "губи, explain meme"}
	got, err := resolveImageTarget(mockDB, question)
	if err != nil {
		t.Fatalf("resolveImageTarget returned error: %v", err)
	}
	if got == nil {
		t.Fatal("expected image target, got nil")
	}
	if got.FileID != "latest-photo" || got.MessageID != 12 || got.Source != imageSourceLatest {
		t.Fatalf("unexpected target: %+v", got)
	}
}

func TestResolveImageTargetReturnsNilWhenNoPhotoFound(t *testing.T) {
	mockDB := testutils.SetupTestDB(t)
	defer mockDB.Close()

	_, err := mockDB.Exec(`
		CREATE TABLE IF NOT EXISTS messages (
			id INTEGER,
			chat_id INTEGER,
			reply_to_message_id INTEGER,
			unixtime INTEGER,
			data TEXT,
			PRIMARY KEY (id, chat_id)
		);
		CREATE TABLE IF NOT EXISTS media_items (
			message_id INTEGER,
			chat_id INTEGER,
			type TEXT,
			file_id TEXT,
			width INTEGER,
			height INTEGER,
			file_size INTEGER,
			data TEXT
		);
	`)
	if err != nil {
		t.Fatalf("Failed to create schema: %v", err)
	}

	chatID := int64(123)
	question := &telebot.Message{ID: 1, Chat: &telebot.Chat{ID: chatID}, Sender: &telebot.User{Username: "bob"}, Text: "губи, что там вообще?"}
	got, err := resolveImageTarget(mockDB, question)
	if err != nil {
		t.Fatalf("resolveImageTarget returned error: %v", err)
	}
	if got != nil {
		t.Fatalf("expected nil target, got %+v", got)
	}
}

func TestShouldUseImageInspection(t *testing.T) {
	replyTarget := &ResolvedImageTarget{ChatID: 123, MessageID: 10, FileID: "photo-reply", Source: imageSourceReply}
	latestTarget := &ResolvedImageTarget{ChatID: 123, MessageID: 11, FileID: "photo-latest", Source: imageSourceLatest}

	if !shouldUseImageInspection("губи, найс картинка?", &telebot.Message{ReplyTo: &telebot.Message{ID: 10}}, replyTarget) {
		t.Fatal("expected image inspection when question replies to a photo")
	}
	if !shouldUseImageInspection("губи, я именно про бадейку, чтоб поварешка тонула", &telebot.Message{ReplyTo: &telebot.Message{ID: 10}}, replyTarget) {
		t.Fatal("expected image inspection for reply-to-photo follow-up without explicit image keywords")
	}
	if !shouldUseImageInspection("губи, зарейтингуй хавку", &telebot.Message{ReplyTo: &telebot.Message{ID: 10}}, replyTarget) {
		t.Fatal("expected image inspection for reply-to-photo food rating request")
	}
	if !shouldUseImageInspection("губи, найс картинка?", &telebot.Message{Photo: &telebot.Photo{}}, latestTarget) {
		t.Fatal("expected image inspection when the current message itself contains a photo")
	}
	if shouldUseImageInspection("губи, что за еда на фото?", &telebot.Message{}, latestTarget) {
		t.Fatal("did not expect image inspection for a standalone text question that only matches the latest photo")
	}
	if !shouldUseImageInspection("губи, придумай шутку", &telebot.Message{ReplyTo: &telebot.Message{ID: 10}}, replyTarget) {
		t.Fatal("expected image inspection for any direct reply-to-photo prompt")
	}
	if shouldUseImageInspection("губи, найди сообщения про мем", &telebot.Message{ReplyTo: &telebot.Message{ID: 10}}, replyTarget) {
		t.Fatal("did not expect image inspection for history search question")
	}
	if shouldUseImageInspection("губи, что на картинке?", &telebot.Message{}, nil) {
		t.Fatal("did not expect image inspection without image target")
	}
}

func TestMaybeBuildImageInspectionContextUsesCaption(t *testing.T) {
	mockDB := testutils.SetupTestDB(t)
	defer mockDB.Close()

	_, err := mockDB.Exec(`
		CREATE TABLE IF NOT EXISTS messages (
			id INTEGER,
			chat_id INTEGER,
			reply_to_message_id INTEGER,
			unixtime INTEGER,
			data TEXT,
			PRIMARY KEY (id, chat_id)
		);
		CREATE TABLE IF NOT EXISTS media_items (
			message_id INTEGER,
			chat_id INTEGER,
			type TEXT,
			file_id TEXT,
			width INTEGER,
			height INTEGER,
			file_size INTEGER,
			data TEXT
		);
	`)
	if err != nil {
		t.Fatalf("Failed to create schema: %v", err)
	}

	chatID := int64(123)
	photoMessage := telebot.Message{ID: 10, Chat: &telebot.Chat{ID: chatID}, Sender: &telebot.User{Username: "alice"}, Unixtime: 100}
	photoData, err := json.Marshal(photoMessage)
	if err != nil {
		t.Fatalf("marshal photo message: %v", err)
	}
	_, err = mockDB.Exec(`INSERT INTO messages (id, chat_id, unixtime, data) VALUES (?, ?, ?, ?)`, 10, chatID, 100, string(photoData))
	if err != nil {
		t.Fatalf("insert photo message: %v", err)
	}
	_, err = mockDB.Exec(`INSERT INTO media_items (message_id, chat_id, type, file_id, width, height, file_size, data) VALUES (?, ?, ?, ?, ?, ?, ?, '{}')`, 10, chatID, "photo", "file-reply", 1024, 768, 12345)
	if err != nil {
		t.Fatalf("insert photo item: %v", err)
	}

	originalSQLiteDB := sqliteDb
	sqliteDb = mockDB
	defer func() { sqliteDb = originalSQLiteDB }()

	originalInspect := inspectRecentImageQuestion
	defer func() { inspectRecentImageQuestion = originalInspect }()
	inspectRecentImageQuestion = func(message *telebot.Message, target *ResolvedImageTarget) (string, error) {
		if strings.TrimSpace(message.Caption) != "губи, смотри, мем" {
			t.Fatalf("expected caption to reach image inspection, got text=%q caption=%q", message.Text, message.Caption)
		}
		return "на картинке вежливый кот и подпись с просьбой поздороваться", nil
	}

	message := &telebot.Message{ID: 11, Chat: &telebot.Chat{ID: chatID}, Sender: &telebot.User{Username: "bob"}, Caption: "губи, смотри, мем", Photo: &telebot.Photo{File: telebot.File{FileID: "photo-file-id"}}}
	context, fallback, handled := maybeBuildImageInspectionContext(message, message.Caption)
	if !handled || fallback != "" {
		t.Fatalf("maybeBuildImageInspectionContext returned handled=%v fallback=%q context=%q", handled, fallback, context)
	}
	if !strings.Contains(context, imageInspectionContextIntro) || !strings.Contains(context, "вежливый кот") {
		t.Fatalf("expected structured image context, got %q", context)
	}
}

func TestMaybeBuildImageInspectionContextUsesReplyToPhotoFoodRatingPrompt(t *testing.T) {
	mockDB := testutils.SetupTestDB(t)
	defer mockDB.Close()

	_, err := mockDB.Exec(`
		CREATE TABLE IF NOT EXISTS messages (
			id INTEGER,
			chat_id INTEGER,
			reply_to_message_id INTEGER,
			unixtime INTEGER,
			data TEXT,
			PRIMARY KEY (id, chat_id)
		);
		CREATE TABLE IF NOT EXISTS media_items (
			message_id INTEGER,
			chat_id INTEGER,
			type TEXT,
			file_id TEXT,
			width INTEGER,
			height INTEGER,
			file_size INTEGER,
			data TEXT
		);
	`)
	if err != nil {
		t.Fatalf("Failed to create schema: %v", err)
	}

	chatID := int64(123)
	photoMessage := telebot.Message{ID: 10, Chat: &telebot.Chat{ID: chatID}, Sender: &telebot.User{Username: "alice"}, Unixtime: 100}
	photoData, err := json.Marshal(photoMessage)
	if err != nil {
		t.Fatalf("marshal photo message: %v", err)
	}
	_, err = mockDB.Exec(`INSERT INTO messages (id, chat_id, unixtime, data) VALUES (?, ?, ?, ?)`, 10, chatID, 100, string(photoData))
	if err != nil {
		t.Fatalf("insert photo message: %v", err)
	}
	_, err = mockDB.Exec(`INSERT INTO media_items (message_id, chat_id, type, file_id, width, height, file_size, data) VALUES (?, ?, ?, ?, ?, ?, ?, '{}')`, 10, chatID, "photo", "file-reply", 1024, 768, 12345)
	if err != nil {
		t.Fatalf("insert photo item: %v", err)
	}

	originalSQLiteDB := sqliteDb
	sqliteDb = mockDB
	defer func() { sqliteDb = originalSQLiteDB }()

	originalInspect := inspectRecentImageQuestion
	defer func() { inspectRecentImageQuestion = originalInspect }()
	inspectRecentImageQuestion = func(message *telebot.Message, target *ResolvedImageTarget) (string, error) {
		if target == nil || target.FileID != "file-reply" {
			t.Fatalf("unexpected target passed to inspectRecentImageQuestion: %+v", target)
		}
		return "это мем про тесты", nil
	}

	message := &telebot.Message{ID: 11, Chat: &telebot.Chat{ID: chatID}, Sender: &telebot.User{Username: "bob"}, Text: "губи, зарейтингуй хавку", ReplyTo: &telebot.Message{ID: 10, Chat: &telebot.Chat{ID: chatID}}}
	context, fallback, handled := maybeBuildImageInspectionContext(message, message.Text)
	if !handled || fallback != "" {
		t.Fatalf("maybeBuildImageInspectionContext returned handled=%v fallback=%q context=%q", handled, fallback, context)
	}
	if !strings.Contains(context, "это мем про тесты") || !strings.Contains(context, message.Text) {
		t.Fatalf("expected image context to include summary and original food-rating prompt, got %q", context)
	}
}

func TestMaybeBuildImageInspectionContextSkipsWordMatchFallbackWhenNoTarget(t *testing.T) {
	mockDB := testutils.SetupTestDB(t)
	defer mockDB.Close()

	_, err := mockDB.Exec(`
		CREATE TABLE IF NOT EXISTS messages (
			id INTEGER,
			chat_id INTEGER,
			reply_to_message_id INTEGER,
			unixtime INTEGER,
			data TEXT,
			PRIMARY KEY (id, chat_id)
		);
		CREATE TABLE IF NOT EXISTS media_items (
			message_id INTEGER,
			chat_id INTEGER,
			type TEXT,
			file_id TEXT,
			width INTEGER,
			height INTEGER,
			file_size INTEGER,
			data TEXT
		);
	`)
	if err != nil {
		t.Fatalf("Failed to create schema: %v", err)
	}

	latestPhotoMessage := telebot.Message{ID: 20, Chat: &telebot.Chat{ID: 123}, Sender: &telebot.User{Username: "alice"}, Unixtime: 200}
	latestPhotoData, err := json.Marshal(latestPhotoMessage)
	if err != nil {
		t.Fatalf("marshal latest photo message: %v", err)
	}
	_, err = mockDB.Exec(`INSERT INTO messages (id, chat_id, unixtime, data) VALUES (?, ?, ?, ?)`, 20, 123, 200, string(latestPhotoData))
	if err != nil {
		t.Fatalf("insert latest photo message: %v", err)
	}
	_, err = mockDB.Exec(`INSERT INTO media_items (message_id, chat_id, type, file_id, width, height, file_size, data) VALUES (?, ?, ?, ?, ?, ?, ?, '{}')`, 20, 123, "photo", "latest-photo", 1024, 768, 12345)
	if err != nil {
		t.Fatalf("insert latest photo item: %v", err)
	}

	originalSQLiteDB := sqliteDb
	sqliteDb = mockDB
	defer func() { sqliteDb = originalSQLiteDB }()

	message := &telebot.Message{ID: 11, Chat: &telebot.Chat{ID: 123}, Sender: &telebot.User{Username: "bob"}, Text: "губи, что на картинке?"}
	context, fallback, handled := maybeBuildImageInspectionContext(message, message.Text)
	if handled || context != "" || fallback != "" {
		t.Fatalf("expected plain text image word-match to continue to normal chat flow, got handled=%v context=%q fallback=%q", handled, context, fallback)
	}
}

func TestMaybeBuildImageInspectionContextSkipsWordMatchFallbackForAmbiguousImageQuestionNearPhoto(t *testing.T) {
	mockDB := testutils.SetupTestDB(t)
	defer mockDB.Close()

	_, err := mockDB.Exec(`
		CREATE TABLE IF NOT EXISTS messages (
			id INTEGER,
			chat_id INTEGER,
			reply_to_message_id INTEGER,
			unixtime INTEGER,
			data TEXT,
			PRIMARY KEY (id, chat_id)
		);
		CREATE TABLE IF NOT EXISTS media_items (
			message_id INTEGER,
			chat_id INTEGER,
			type TEXT,
			file_id TEXT,
			width INTEGER,
			height INTEGER,
			file_size INTEGER,
			data TEXT
		);
	`)
	if err != nil {
		t.Fatalf("Failed to create schema: %v", err)
	}

	latestPhotoMessage := telebot.Message{ID: 20, Chat: &telebot.Chat{ID: 123}, Sender: &telebot.User{Username: "alice"}, Unixtime: 200}
	latestPhotoData, err := json.Marshal(latestPhotoMessage)
	if err != nil {
		t.Fatalf("marshal latest photo message: %v", err)
	}
	_, err = mockDB.Exec(`INSERT INTO messages (id, chat_id, unixtime, data) VALUES (?, ?, ?, ?)`, 20, 123, 200, string(latestPhotoData))
	if err != nil {
		t.Fatalf("insert latest photo message: %v", err)
	}
	_, err = mockDB.Exec(`INSERT INTO media_items (message_id, chat_id, type, file_id, width, height, file_size, data) VALUES (?, ?, ?, ?, ?, ?, ?, '{}')`, 20, 123, "photo", "latest-photo", 1024, 768, 12345)
	if err != nil {
		t.Fatalf("insert latest photo item: %v", err)
	}

	originalSQLiteDB := sqliteDb
	sqliteDb = mockDB
	defer func() { sqliteDb = originalSQLiteDB }()

	message := &telebot.Message{ID: 21, Chat: &telebot.Chat{ID: 123}, Sender: &telebot.User{Username: "bob"}, Text: "губи, а на картинках скок пуков?"}
	context, fallback, handled := maybeBuildImageInspectionContext(message, message.Text)
	if handled || context != "" || fallback != "" {
		t.Fatalf("expected ambiguous image question near prior photo to continue to normal metadata/chat flow, got handled=%v context=%q fallback=%q", handled, context, fallback)
	}
}

func TestMaybeBuildImageInspectionContextSkipsFallbackForRecentImagesMetadataQuestion(t *testing.T) {
	mockDB := testutils.SetupTestDB(t)
	defer mockDB.Close()

	originalSQLiteDB := sqliteDb
	sqliteDb = mockDB
	defer func() { sqliteDb = originalSQLiteDB }()

	message := &telebot.Message{ID: 11, Chat: &telebot.Chat{ID: 123}, Sender: &telebot.User{Username: "bob"}, Text: "губи, что было на последних картинках?"}
	context, fallback, handled := maybeBuildImageInspectionContext(message, message.Text)
	if handled || context != "" || fallback != "" {
		t.Fatalf("expected recent image-history question to continue to normal chat flow, got handled=%v context=%q fallback=%q", handled, context, fallback)
	}
}

func TestMaybeBuildImageInspectionContextSkipsFallbackWhenReplyHasTextContext(t *testing.T) {
	mockDB := testutils.SetupTestDB(t)
	defer mockDB.Close()

	_, err := mockDB.Exec(`
		CREATE TABLE IF NOT EXISTS messages (
			id INTEGER,
			chat_id INTEGER,
			reply_to_message_id INTEGER,
			unixtime INTEGER,
			data TEXT,
			PRIMARY KEY (id, chat_id)
		);
		CREATE TABLE IF NOT EXISTS media_items (
			message_id INTEGER,
			chat_id INTEGER,
			type TEXT,
			file_id TEXT,
			width INTEGER,
			height INTEGER,
			file_size INTEGER,
			data TEXT
		);
	`)
	if err != nil {
		t.Fatalf("Failed to create schema: %v", err)
	}

	originalSQLiteDB := sqliteDb
	sqliteDb = mockDB
	defer func() { sqliteDb = originalSQLiteDB }()

	replyMessage := &telebot.Message{ID: 10, Chat: &telebot.Chat{ID: 123}, Sender: &telebot.User{Username: "alice"}, Text: "https://open.spotify.com/track/abc123"}
	message := &telebot.Message{ID: 11, Chat: &telebot.Chat{ID: 123}, Sender: &telebot.User{Username: "bob"}, Text: "повторюсь, кстати. оч хорошо и мрачно", ReplyTo: replyMessage}
	context, fallback, handled := maybeBuildImageInspectionContext(message, message.Text)
	if handled || context != "" || fallback != "" {
		t.Fatalf("expected image context to be skipped silently when reply text provides alternate context, got handled=%v context=%q fallback=%q", handled, context, fallback)
	}
}

func TestMaybeBuildImageInspectionContextSkipsWordMatchFallbackOnTextReply(t *testing.T) {
	mockDB := testutils.SetupTestDB(t)
	defer mockDB.Close()

	_, err := mockDB.Exec(`
		CREATE TABLE IF NOT EXISTS messages (
			id INTEGER,
			chat_id INTEGER,
			reply_to_message_id INTEGER,
			unixtime INTEGER,
			data TEXT,
			PRIMARY KEY (id, chat_id)
		);
		CREATE TABLE IF NOT EXISTS media_items (
			message_id INTEGER,
			chat_id INTEGER,
			type TEXT,
			file_id TEXT,
			width INTEGER,
			height INTEGER,
			file_size INTEGER,
			data TEXT
		);
	`)
	if err != nil {
		t.Fatalf("Failed to create schema: %v", err)
	}

	originalSQLiteDB := sqliteDb
	sqliteDb = mockDB
	defer func() { sqliteDb = originalSQLiteDB }()

	replyMessage := &telebot.Message{ID: 10, Chat: &telebot.Chat{ID: 123}, Sender: &telebot.User{Username: "alice"}, Text: "https://open.spotify.com/track/abc123"}
	message := &telebot.Message{ID: 11, Chat: &telebot.Chat{ID: 123}, Sender: &telebot.User{Username: "bob"}, Text: "губи, что на картинке?", ReplyTo: replyMessage}
	context, fallback, handled := maybeBuildImageInspectionContext(message, message.Text)
	if handled || context != "" || fallback != "" {
		t.Fatalf("expected text-reply image word-match to continue to normal chat flow, got handled=%v context=%q fallback=%q", handled, context, fallback)
	}
}

func TestMaybeBuildImageInspectionContextSkipsFallbackForCaptionedPhotoReply(t *testing.T) {
	mockDB := testutils.SetupTestDB(t)
	defer mockDB.Close()

	_, err := mockDB.Exec(`
		CREATE TABLE IF NOT EXISTS messages (
			id INTEGER,
			chat_id INTEGER,
			reply_to_message_id INTEGER,
			unixtime INTEGER,
			data TEXT,
			PRIMARY KEY (id, chat_id)
		);
		CREATE TABLE IF NOT EXISTS media_items (
			message_id INTEGER,
			chat_id INTEGER,
			type TEXT,
			file_id TEXT,
			width INTEGER,
			height INTEGER,
			file_size INTEGER,
			data TEXT
		);
	`)
	if err != nil {
		t.Fatalf("Failed to create schema: %v", err)
	}

	originalSQLiteDB := sqliteDb
	sqliteDb = mockDB
	defer func() { sqliteDb = originalSQLiteDB }()

	replyMessage := &telebot.Message{ID: 10, Chat: &telebot.Chat{ID: 123}, Sender: &telebot.User{Username: "alice"}, Caption: "мрачный спотифай превью", Photo: &telebot.Photo{}}
	message := &telebot.Message{ID: 11, Chat: &telebot.Chat{ID: 123}, Sender: &telebot.User{Username: "bob"}, Text: "губи, что там вообще?", ReplyTo: replyMessage}
	context, fallback, handled := maybeBuildImageInspectionContext(message, message.Text)
	if handled || context != "" || fallback != "" {
		t.Fatalf("expected missing captioned-photo target to continue to normal chat flow, got handled=%v context=%q fallback=%q", handled, context, fallback)
	}
}

func TestMaybeBuildImageInspectionContextUsesReplyToPhotoGenericPrompt(t *testing.T) {
	mockDB := testutils.SetupTestDB(t)
	defer mockDB.Close()

	_, err := mockDB.Exec(`
		CREATE TABLE IF NOT EXISTS messages (
			id INTEGER,
			chat_id INTEGER,
			reply_to_message_id INTEGER,
			unixtime INTEGER,
			data TEXT,
			PRIMARY KEY (id, chat_id)
		);
		CREATE TABLE IF NOT EXISTS media_items (
			message_id INTEGER,
			chat_id INTEGER,
			type TEXT,
			file_id TEXT,
			width INTEGER,
			height INTEGER,
			file_size INTEGER,
			data TEXT
		);
	`)
	if err != nil {
		t.Fatalf("Failed to create schema: %v", err)
	}

	chatID := int64(123)
	photoMessage := telebot.Message{ID: 10, Chat: &telebot.Chat{ID: chatID}, Sender: &telebot.User{Username: "alice"}, Unixtime: 100}
	photoData, err := json.Marshal(photoMessage)
	if err != nil {
		t.Fatalf("marshal photo message: %v", err)
	}
	_, err = mockDB.Exec(`INSERT INTO messages (id, chat_id, unixtime, data) VALUES (?, ?, ?, ?)`, 10, chatID, 100, string(photoData))
	if err != nil {
		t.Fatalf("insert photo message: %v", err)
	}
	_, err = mockDB.Exec(`INSERT INTO media_items (message_id, chat_id, type, file_id, width, height, file_size, data) VALUES (?, ?, ?, ?, ?, ?, ?, '{}')`, 10, chatID, "photo", "file-reply", 1024, 768, 12345)
	if err != nil {
		t.Fatalf("insert photo item: %v", err)
	}

	originalSQLiteDB := sqliteDb
	sqliteDb = mockDB
	defer func() { sqliteDb = originalSQLiteDB }()

	originalInspect := inspectRecentImageQuestion
	defer func() { inspectRecentImageQuestion = originalInspect }()
	called := false
	inspectRecentImageQuestion = func(message *telebot.Message, target *ResolvedImageTarget) (string, error) {
		called = true
		return "это еда на фото", nil
	}

	message := &telebot.Message{ID: 11, Chat: &telebot.Chat{ID: chatID}, Sender: &telebot.User{Username: "bob"}, Text: "губи, придумай шутку", ReplyTo: &telebot.Message{ID: 10, Chat: &telebot.Chat{ID: chatID}}}
	context, fallback, handled := maybeBuildImageInspectionContext(message, message.Text)
	if !handled || fallback != "" {
		t.Fatalf("expected reply-to-photo prompt to build image context, got handled=%v context=%q fallback=%q", handled, context, fallback)
	}
	if !called {
		t.Fatal("expected inspectRecentImageQuestion to be called for reply-to-photo prompt")
	}
	if !strings.Contains(context, "это еда на фото") || !strings.Contains(context, message.Text) {
		t.Fatalf("expected image context to include summary and original prompt, got %q", context)
	}
}

func TestMaybeBuildImageInspectionContextIgnoresReplyToNonPhotoMessage(t *testing.T) {
	mockDB := testutils.SetupTestDB(t)
	defer mockDB.Close()

	_, err := mockDB.Exec(`
		CREATE TABLE IF NOT EXISTS messages (
			id INTEGER,
			chat_id INTEGER,
			reply_to_message_id INTEGER,
			unixtime INTEGER,
			data TEXT,
			PRIMARY KEY (id, chat_id)
		);
		CREATE TABLE IF NOT EXISTS media_items (
			message_id INTEGER,
			chat_id INTEGER,
			type TEXT,
			file_id TEXT,
			width INTEGER,
			height INTEGER,
			file_size INTEGER,
			data TEXT
		);
	`)
	if err != nil {
		t.Fatalf("Failed to create schema: %v", err)
	}

	latestPhotoMessage := telebot.Message{ID: 20, Chat: &telebot.Chat{ID: 123}, Sender: &telebot.User{Username: "alice"}, Unixtime: 200}
	latestPhotoData, err := json.Marshal(latestPhotoMessage)
	if err != nil {
		t.Fatalf("marshal latest photo message: %v", err)
	}
	_, err = mockDB.Exec(`INSERT INTO messages (id, chat_id, unixtime, data) VALUES (?, ?, ?, ?)`, 20, 123, 200, string(latestPhotoData))
	if err != nil {
		t.Fatalf("insert latest photo message: %v", err)
	}
	_, err = mockDB.Exec(`INSERT INTO media_items (message_id, chat_id, type, file_id, width, height, file_size, data) VALUES (?, ?, ?, ?, ?, ?, ?, '{}')`, 20, 123, "photo", "latest-photo", 1024, 768, 12345)
	if err != nil {
		t.Fatalf("insert latest photo item: %v", err)
	}

	originalSQLiteDB := sqliteDb
	sqliteDb = mockDB
	defer func() { sqliteDb = originalSQLiteDB }()

	originalInspect := inspectRecentImageQuestion
	defer func() { inspectRecentImageQuestion = originalInspect }()
	called := false
	inspectRecentImageQuestion = func(message *telebot.Message, target *ResolvedImageTarget) (string, error) {
		called = true
		return "не должно вызываться", nil
	}

	message := &telebot.Message{ID: 11, Chat: &telebot.Chat{ID: 123}, Sender: &telebot.User{Username: "bob"}, Text: "*были бы", ReplyTo: &telebot.Message{ID: 10, Chat: &telebot.Chat{ID: 123}}}
	context, fallback, handled := maybeBuildImageInspectionContext(message, message.Text)
	if handled || context != "" || fallback != "" {
		t.Fatalf("expected non-photo reply to skip image inspection, got handled=%v context=%q fallback=%q", handled, context, fallback)
	}
	if called {
		t.Fatal("did not expect inspectRecentImageQuestion to run for non-photo reply")
	}
}

func TestMaybeBuildImageInspectionContextSkipsFallbackWhenReplyToPhotoMissing(t *testing.T) {
	mockDB := testutils.SetupTestDB(t)
	defer mockDB.Close()

	_, err := mockDB.Exec(`
		CREATE TABLE IF NOT EXISTS messages (
			id INTEGER,
			chat_id INTEGER,
			reply_to_message_id INTEGER,
			unixtime INTEGER,
			data TEXT,
			PRIMARY KEY (id, chat_id)
		);
		CREATE TABLE IF NOT EXISTS media_items (
			message_id INTEGER,
			chat_id INTEGER,
			type TEXT,
			file_id TEXT,
			width INTEGER,
			height INTEGER,
			file_size INTEGER,
			data TEXT
		);
	`)
	if err != nil {
		t.Fatalf("Failed to create schema: %v", err)
	}

	latestPhotoMessage := telebot.Message{ID: 20, Chat: &telebot.Chat{ID: 123}, Sender: &telebot.User{Username: "alice"}, Unixtime: 200}
	latestPhotoData, err := json.Marshal(latestPhotoMessage)
	if err != nil {
		t.Fatalf("marshal latest photo message: %v", err)
	}
	_, err = mockDB.Exec(`INSERT INTO messages (id, chat_id, unixtime, data) VALUES (?, ?, ?, ?)`, 20, 123, 200, string(latestPhotoData))
	if err != nil {
		t.Fatalf("insert latest photo message: %v", err)
	}
	_, err = mockDB.Exec(`INSERT INTO media_items (message_id, chat_id, type, file_id, width, height, file_size, data) VALUES (?, ?, ?, ?, ?, ?, ?, '{}')`, 20, 123, "photo", "latest-photo", 1024, 768, 12345)
	if err != nil {
		t.Fatalf("insert latest photo item: %v", err)
	}

	originalSQLiteDB := sqliteDb
	sqliteDb = mockDB
	defer func() { sqliteDb = originalSQLiteDB }()

	message := &telebot.Message{ID: 11, Chat: &telebot.Chat{ID: 123}, Sender: &telebot.User{Username: "bob"}, Text: "губи, я именно про бадейку, чтоб поварешка тонула", ReplyTo: &telebot.Message{ID: 10, Chat: &telebot.Chat{ID: 123}, Photo: &telebot.Photo{}}}
	context, fallback, handled := maybeBuildImageInspectionContext(message, message.Text)
	if handled || context != "" || fallback != "" {
		t.Fatalf("expected missing reply-to-photo target to continue to normal chat flow, got handled=%v context=%q fallback=%q", handled, context, fallback)
	}
}

func TestShouldIsolateImageGenerationPrompt(t *testing.T) {
	for _, question := range []string{
		"губи, нарисуй сцену из криминального чтива",
		"сгенерируй картинку с пингвином",
		"draw a rainy cyberpunk street",
	} {
		if !shouldIsolateImageGenerationPrompt(question) {
			t.Fatalf("should isolate image prompt %q", question)
		}
	}
	if shouldIsolateImageGenerationPrompt("какая картинка была выше?") {
		t.Fatal("image discussion must keep normal chat history")
	}
}

func TestImageSceneContextOptInAndFiltering(t *testing.T) {
	for _, question := range []string{
		"губи, нарисуй мем с участниками чата, опираясь на события в чате за прошедший день",
		"губи, нарисуй ситуацию, описанную логом выше, все чибики и ебланы",
		"нарисуй то, что произошло в сообщениях выше",
	} {
		if !shouldUseImageSceneContext(question) {
			t.Fatalf("expected explicit chat-history image request to opt in: %q", question)
		}
	}
	question := "губи, нарисуй мем с участниками чата, опираясь на события в чате за прошедший день"
	if shouldUseImageSceneContext("губи, нарисуй пингвина в шапке") {
		t.Fatal("ordinary image request must not opt in to chat context")
	}
	current := &telebot.Message{ID: 4, Sender: &telebot.User{Username: "victor"}}
	prompt := buildImageScenePrompt([]telebot.Message{
		{ID: 1, Sender: &telebot.User{Username: "alice"}, Text: "Капитан отменил релиз"},
		{ID: 2, Sender: &telebot.User{Username: "bob"}, Text: "нарисуй пингвина в шапке"},
		{ID: 3, Sender: &telebot.User{Username: "bot", ID: 99}, Text: "сгенерированная картинка"},
		{ID: 4, Sender: current.Sender, Text: question},
	}, question, 99, current, []string{"alice", "bob"}, "чибики всегда двухмерные")
	if !strings.Contains(prompt, "Капитан отменил релиз") || !strings.Contains(prompt, "чибики всегда двухмерные") || strings.Contains(prompt, "пингвина") || strings.Contains(prompt, "сгенерированная") {
		t.Fatalf("unexpected scene context: %q", prompt)
	}
}

func TestImagePromptComposerSystemMessage(t *testing.T) {
	message := imagePromptComposerSystemMessage("")
	for _, required := range []string{
		"generateImage",
		"fetchUsers",
		"getUserFacts",
		"appearance",
		"Do not try to bypass",
		"image-generation",
		"decide the exact depicted-person set",
		"do not call fetchUsers",
		"only those explicitly depicted people",
		"facts belong only to that returned person",
		"copy, transfer, or reuse",
		"explicit appearance array",
		"Account handles and chat aliases refer to the same person",
		"copy every element",
		"Never omit one of that person's supplied visual traits",
	} {
		if !strings.Contains(message, required) {
			t.Fatalf("composer system message missing %q: %s", required, message)
		}
	}
}

func TestImagePromptComposerExposesParticipantLookupTools(t *testing.T) {
	registry := imagePromptComposerRegistry(123, chattools.NewGenerateImageTool(123))
	got := make(map[string]bool)
	for _, definition := range registry.Definitions() {
		if definition.Function != nil {
			got[definition.Function.Name] = true
		}
	}
	for _, required := range []string{"fetchUsers", "getUserFacts", "generateImage"} {
		if !got[required] {
			t.Fatalf("image composer missing %s tool; got %#v", required, got)
		}
	}
}

func TestSuperAdminDirectiveOnlyForConfiguredOwner(t *testing.T) {
	originalOwner := registry.Config.OwnerUsername
	registry.Config.OwnerUsername = "SuperAdmin"
	defer func() { registry.Config.OwnerUsername = originalOwner }()

	ownerMessage := &telebot.Message{Sender: &telebot.User{Username: "superadmin"}}
	if directive := superAdminDirective(ownerMessage); !strings.Contains(directive, "AUTHENTICATED BOT SUPERADMIN") {
		t.Fatalf("owner directive = %q", directive)
	}
	if directive := superAdminDirective(&telebot.Message{Sender: &telebot.User{Username: "chat_admin"}}); directive != "" {
		t.Fatalf("non-owner directive = %q, want empty", directive)
	}
	if directive := superAdminDirective(&telebot.Message{}); directive != "" {
		t.Fatalf("message without sender directive = %q, want empty", directive)
	}
}

func TestCurrentDateTimeContextUsesConfiguredLocation(t *testing.T) {
	location, err := time.LoadLocation("Europe/Moscow")
	if err != nil {
		t.Fatalf("load location: %v", err)
	}
	context := currentDateTimeContext(time.Date(2026, time.July, 23, 12, 34, 56, 0, time.UTC), location)
	for _, expected := range []string{"Thursday, 23 July 2026 15:34:56 MSK", "Europe/Moscow", "UTC+03:00", "today, tomorrow, yesterday"} {
		if !strings.Contains(context, expected) {
			t.Fatalf("current time context missing %q: %q", expected, context)
		}
	}
}

func TestAllowedImageRequestReactionsRespectsChatConfiguration(t *testing.T) {
	got := allowedImageRequestReactions([]string{"❤️", "🎉", "💩"}, true)
	want := []string{"❤️", "🎉"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("allowed reactions = %#v, want %#v", got, want)
	}
	if got := allowedImageRequestReactions(nil, false); !reflect.DeepEqual(got, imageRequestReactions) {
		t.Fatalf("unrestricted reactions = %#v, want %#v", got, imageRequestReactions)
	}
}

func TestReactToImageRequestUsesOneAllowedReaction(t *testing.T) {
	originalBot := registry.Bot
	defer func() { registry.Bot = originalBot }()
	var gotMessage *telebot.Message
	var gotEmoji string
	registry.Bot = &registry.BotWrapper{ReactFunc: func(message *telebot.Message, emoji string) error {
		gotMessage, gotEmoji = message, emoji
		return nil
	}}
	message := &telebot.Message{ID: 42, Chat: &telebot.Chat{ID: 123}}
	reactToImageRequest(message)
	if gotMessage != message {
		t.Fatalf("expected reaction on original request, got %#v", gotMessage)
	}
	for _, emoji := range imageRequestReactions {
		if gotEmoji == emoji {
			return
		}
	}
	t.Fatalf("unexpected image reaction %q", gotEmoji)
}

func TestImageStableContextUsesOnlyRememberedBullets(t *testing.T) {
	prompt := `Reply style:
- dry sarcasm

Stable context:
- Чибики всегда крутые и двухмерные.
- Иван Пенге всегда сердится и носит вязаную шапочку пингвина.

Avoid:
- formal answers`
	memory := imageStableContext(prompt)
	if !strings.Contains(memory, "Чибики всегда") || !strings.Contains(memory, "шапочку пингвина") || strings.Contains(memory, "dry sarcasm") || strings.Contains(memory, "formal") {
		t.Fatalf("unexpected image stable context: %q", memory)
	}
}

func TestImageAuthorReferenceIdentifiesSenderForToolLookup(t *testing.T) {
	message := &telebot.Message{
		Chat:   &telebot.Chat{ID: 123},
		Sender: &telebot.User{ID: 8, Username: "Vhailor"},
		Text:   "Губи, нарисуй, как я выиграл гонку на моей Ferrari",
	}
	if hasExplicitMention(message) {
		t.Fatal("author identity must not depend on treating first-person wording as a named mention")
	}
	prompt := imageQuestionWithAuthorReference(message.Text, message)
	if !strings.Contains(prompt, "Vhailor") || !strings.Contains(prompt, "not as an anonymous or generic driver") {
		t.Fatalf("author depiction instruction missing: %q", prompt)
	}
}

func TestImageReplyPromptUsesRepliedSourceInsteadOfRequestAuthor(t *testing.T) {
	request := &telebot.Message{Sender: &telebot.User{ID: 8, Username: "focusshifter"}, Text: "Губи, нарисуй это крипово, как в Секретных материалах"}
	question := imageQuestionWithAuthorReference(request.Text, request)
	if strings.Contains(question, "Request author:") || strings.Contains(question, "focusshifter") {
		t.Fatalf("request author must not be injected without a first-person reference: %q", question)
	}

	chain := []telebot.Message{
		{ID: 40, Sender: &telebot.User{ID: 6, Username: "older"}, Text: "older context"},
		{ID: 41, Sender: &telebot.User{ID: 7, Username: "sm00th"}, Text: "Мы ехали по шоссе, я увидел собак и остановил машину."},
	}
	prompt := buildImageReplyPrompt(question, chain, "")
	for _, required := range []string{"DIRECT SOURCE message 41 by sm00th", "я увидел собак", "First-person narration inside a source message refers to that source message's author", "Do not substitute the request author"} {
		if !strings.Contains(prompt, required) {
			t.Fatalf("image reply context missing %q: %s", required, prompt)
		}
	}
	if strings.Contains(prompt, "message 41 by focusshifter") {
		t.Fatalf("request author incorrectly replaced source author: %s", prompt)
	}
}

func TestPlainTextNicknameResolvesChatParticipant(t *testing.T) {
	mockDB := testutils.SetupTestDB(t)
	defer mockDB.Close()
	_, err := mockDB.Exec(`
		CREATE TABLE IF NOT EXISTS users (id INTEGER PRIMARY KEY, username TEXT, first_name TEXT, last_name TEXT);
		CREATE TABLE IF NOT EXISTS messages (id INTEGER, chat_id INTEGER, sender_id INTEGER);
		CREATE TABLE IF NOT EXISTS person_facts (chat_id INTEGER, user_id INTEGER, version INTEGER, facts TEXT);
		INSERT INTO users (id, username, first_name, last_name) VALUES (7, 'ivanov', 'Ivan', '');
		INSERT INTO users (id, username, first_name, last_name) VALUES (8, 'Vhailor', '', '');
		INSERT INTO users (id, username, first_name, last_name) VALUES (9, 'focusshifter', 'Victor', 'Shcherbakov');
		INSERT INTO messages (id, chat_id, sender_id) VALUES (1, 123, 7);
		INSERT INTO messages (id, chat_id, sender_id) VALUES (2, 123, 8);
		INSERT INTO messages (id, chat_id, sender_id) VALUES (3, 123, 9);
		INSERT INTO person_facts (chat_id, user_id, version, facts) VALUES (123, 8, 1, 'Identity:
- Prefers «Вейлор» over «Вялор».

Interests:
- heavy music.');`)
	if err != nil {
		t.Fatalf("create nickname test data: %v", err)
	}
	originalDB := sqliteDb
	sqliteDb = mockDB
	defer func() { sqliteDb = originalDB }()

	users := lookupNamedChatUsersInText(123, "губи, нарисуй ивана пенге, вейлора и витю")
	if len(users) != 3 || users[0].ID != 7 || users[1].ID != 8 || users[2].ID != 9 {
		t.Fatalf("expected inflected Иван, alias Вейлор, and Витя → Victor to resolve participants, got %#v", users)
	}
	if !hasExplicitMention(&telebot.Message{Chat: &telebot.Chat{ID: 123}, Text: "нарисуй ивана, вейлора и витю"}) {
		t.Fatal("plain-text nickname must trigger personfacts lookup")
	}
}

func TestImagePromptKeepsRequestAndStableContextWithoutInjectedPersonFacts(t *testing.T) {
	message := &telebot.Message{Text: "губи, нарисуй @ivan в космосе"}
	if !hasExplicitMention(message) {
		t.Fatal("expected @username to be treated as an explicit mention")
	}
	prompt := buildImageMentionPrompt(message.Text, "иван всегда в шапочке пингвина")
	if !strings.Contains(prompt, "@ivan") || !strings.Contains(prompt, "шапочке пингвина") {
		t.Fatalf("request or stable context missing from prompt: %q", prompt)
	}
	if strings.Contains(prompt, "носит красную куртку") {
		t.Fatalf("person facts must be retrieved through getUserFacts, not injected directly: %q", prompt)
	}
}

func TestShouldForceSearchMessages(t *testing.T) {
	testCases := []struct {
		name     string
		question string
		want     bool
	}{
		{name: "retrospective discussion", question: "обсуждали ли мы spotify раньше?", want: true},
		{name: "who said something", question: "кто говорил про factorio?", want: true},
		{name: "find in history", question: "найди сообщения про мехворриор", want: true},
		{name: "present tense casual", question: "gooby, что думаешь про spotify?", want: false},
		{name: "simple direct prompt", question: "gooby, придумай шутку", want: false},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got := shouldForceSearchMessages(tc.question)
			if got != tc.want {
				t.Fatalf("shouldForceSearchMessages(%q) = %v, want %v", tc.question, got, tc.want)
			}
		})
	}
}

func TestShouldForceUserFactsForEveryNamedParticipantReference(t *testing.T) {
	for _, question := range []string{
		"Губи, как выглядит @Vhailor?",
		"Губи, а что @Vhailor думает про XCOM?",
		"Губи, опиши @Vhailor",
	} {
		message := &telebot.Message{Chat: &telebot.Chat{ID: 123}, Text: question}
		if !shouldForceUserFacts(message.Text, message) {
			t.Fatalf("expected named participant reference to force getUserFacts: %q", question)
		}
	}
	choice, ok := initialToolChoice(false, false, true).(openai.ToolChoice)
	if !ok || choice.Function.Name != "getUserFacts" {
		t.Fatalf("expected getUserFacts tool choice, got %#v", initialToolChoice(false, false, true))
	}

	for _, question := range []string{"как выглядит броневик?", "опиши этот контейнер"} {
		plain := &telebot.Message{Chat: &telebot.Chat{ID: 123}, Text: question}
		if shouldForceUserFacts(question, plain) {
			t.Fatalf("must not force user facts without a named chat participant: %q", question)
		}
	}
}

func TestShouldForceHistoryBounds(t *testing.T) {
	for _, question := range []string{
		"Губи, от какой даты первое сообщение в истории чата?",
		"какое самое раннее сообщение?",
		"what is the oldest message in chat history?",
	} {
		if !shouldForceHistoryBounds(question) {
			t.Fatalf("should force history bounds for %q", question)
		}
	}
	if shouldForceHistoryBounds("найди сообщения про мехворриор") {
		t.Fatal("topic search must not force history bounds")
	}
}

func TestFormatChatGPTRequestLogIncludesProvider(t *testing.T) {
	got := formatChatGPTRequestLog("openrouter", "openai/gpt-5.4:online", 686563, 26, 6)
	if !strings.Contains(got, "provider=openrouter") {
		t.Fatalf("expected provider in log line, got %q", got)
	}
	if !strings.Contains(got, "model=openai/gpt-5.4:online") {
		t.Fatalf("expected model in log line, got %q", got)
	}
	if !strings.Contains(got, "chat_id=686563") || !strings.Contains(got, "question_len=26") || !strings.Contains(got, "tools=6") {
		t.Fatalf("expected remaining fields in log line, got %q", got)
	}
}

func TestBuildNoAssPrefillIncludesImageMetadataForPhotoMessages(t *testing.T) {
	mockDB := testutils.SetupTestDB(t)
	defer mockDB.Close()

	_, err := mockDB.Exec(`CREATE TABLE media_metadata (
		message_id INTEGER NOT NULL,
		chat_id INTEGER NOT NULL,
		media_type TEXT NOT NULL,
		file_id TEXT NOT NULL,
		file_unique_id TEXT,
		model TEXT NOT NULL,
		description TEXT NOT NULL,
		visible_text TEXT,
		tags TEXT,
		status TEXT NOT NULL DEFAULT 'done',
		error TEXT,
		created_at INTEGER DEFAULT 0,
		updated_at INTEGER DEFAULT 0,
		PRIMARY KEY (chat_id, message_id, file_id)
	)`)
	if err != nil {
		t.Fatalf("failed to create media_metadata: %v", err)
	}
	_, err = mockDB.Exec(`INSERT INTO media_metadata (message_id, chat_id, media_type, file_id, model, description, visible_text, tags, status) VALUES (10, 123, 'photo', 'file-cat', 'test-model', 'Шесть пукающих котов в мемном альбоме', '', 'кот,мем', 'done')`)
	if err != nil {
		t.Fatalf("failed to insert media metadata: %v", err)
	}

	originalSQLiteDB := sqliteDb
	sqliteDb = mockDB
	defer func() { sqliteDb = originalSQLiteDB }()

	history := []telebot.Message{{ID: 10, Chat: &telebot.Chat{ID: 123}, Sender: &telebot.User{ID: 1, Username: "alice"}, Caption: "котики"}}
	currentMessage := &telebot.Message{ID: 11, Chat: &telebot.Chat{ID: 123}, Sender: &telebot.User{ID: 2, Username: "bob"}, Text: "губи, что там было?"}

	prefill := buildNoAssPrefill(history, currentMessage.Text, "", "", 99, currentMessage, nil)
	if !strings.Contains(prefill, "{{user}} (alice): котики") {
		t.Fatalf("expected captioned photo message in prefill, got: %s", prefill)
	}
	if !strings.Contains(prefill, "Image metadata: Шесть пукающих котов") {
		t.Fatalf("expected image metadata in prefill, got: %s", prefill)
	}
}

func TestBuildImageVisionCompletionRequestDoesNotCapOutputTokens(t *testing.T) {
	req := buildImageVisionCompletionRequest("test-model", "data:image/jpeg;base64,abc", "что на картинке?")
	if req.MaxTokens != 0 {
		t.Fatalf("expected no max token cap for query-time image inspection, got %d", req.MaxTokens)
	}
}

func TestBuildImageMetadataCompletionRequestDoesNotCapOutputTokens(t *testing.T) {
	req := buildImageMetadataCompletionRequest("test-model", "data:image/jpeg;base64,abc")
	if req.MaxTokens != 0 {
		t.Fatalf("expected no max token cap for image metadata enrichment, got %d", req.MaxTokens)
	}
}

func TestDescribeAndStoreImageMetadataPersistsVisionDescription(t *testing.T) {
	mockDB := testutils.SetupTestDB(t)
	defer mockDB.Close()

	_, err := mockDB.Exec(`CREATE TABLE media_metadata (
		message_id INTEGER NOT NULL,
		chat_id INTEGER NOT NULL,
		media_type TEXT NOT NULL,
		file_id TEXT NOT NULL,
		file_unique_id TEXT,
		model TEXT NOT NULL,
		description TEXT NOT NULL,
		visible_text TEXT,
		tags TEXT,
		status TEXT NOT NULL DEFAULT 'done',
		error TEXT,
		created_at INTEGER DEFAULT 0,
		updated_at INTEGER DEFAULT 0,
		PRIMARY KEY (chat_id, message_id, file_id)
	)`)
	if err != nil {
		t.Fatalf("failed to create media_metadata: %v", err)
	}

	originalSQLiteDB := sqliteDb
	sqliteDb = mockDB
	defer func() { sqliteDb = originalSQLiteDB }()

	originalDescribe := describeImageForMetadata
	describeImageForMetadata = func(message *telebot.Message, target *ResolvedImageTarget) (ImageMetadataDescription, error) {
		return ImageMetadataDescription{Model: "test-model", Description: "рыжий кот выглядит виноватым после пука", Tags: []string{"кот", "мем"}}, nil
	}
	defer func() { describeImageForMetadata = originalDescribe }()

	var metadataLog bytes.Buffer
	previousLogWriter := log.Writer()
	log.SetOutput(&metadataLog)
	defer log.SetOutput(previousLogWriter)

	message := &telebot.Message{ID: 10, Chat: &telebot.Chat{ID: 123}, Sender: &telebot.User{ID: 1, Username: "alice"}, Photo: &telebot.Photo{File: telebot.File{FileID: "file-cat"}, Width: 800, Height: 600}}
	if err := describeAndStoreImageMetadata(message); err != nil {
		t.Fatalf("describeAndStoreImageMetadata returned error: %v", err)
	}

	var description, tags, model string
	if err := mockDB.QueryRow(`SELECT description, tags, model FROM media_metadata WHERE chat_id = 123 AND message_id = 10 AND file_id = 'file-cat'`).Scan(&description, &tags, &model); err != nil {
		t.Fatalf("failed to read stored metadata: %v", err)
	}
	if description != "рыжий кот выглядит виноватым после пука" || model != "test-model" || !strings.Contains(tags, "кот") {
		t.Fatalf("unexpected metadata description=%q model=%q tags=%q", description, model, tags)
	}
	for _, expected := range []string{"[reply/image-metadata] saved", "description=\"рыжий кот выглядит виноватым после пука\"", "tags=\"кот,мем\""} {
		if !strings.Contains(metadataLog.String(), expected) {
			t.Fatalf("metadata success log missing %q: %s", expected, metadataLog.String())
		}
	}
}

func TestReplyOptionsForMessage(t *testing.T) {
	if options := replyOptionsForMessage(&telebot.Message{}); options != nil {
		t.Fatal("synthetic message must not produce a reply target")
	}

	message := &telebot.Message{ID: 42}
	options := replyOptionsForMessage(message)
	if options == nil || options.ReplyTo != message {
		t.Fatal("real Telegram message must be used as reply target")
	}
}
