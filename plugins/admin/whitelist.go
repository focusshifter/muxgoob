package admin

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/focusshifter/muxgoob/registry"
	"github.com/tucnak/telebot"
)

const whitelistUsage = "Usage: !whitelist [list [page]] | !whitelist add <chat_id> | !whitelist remove <chat_id> | !whitelist check <chat_id>"

// All input and chat titles are untrusted. Never use a markup parse mode here.
func whitelistTitle(title string) string {
	title = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, title)
	runes := []rune(title)
	if len(runes) > 160 {
		title = string(runes[:160]) + "…"
	}
	return title
}

func (p *AdminPlugin) handleWhitelist(message *telebot.Message) {
	if !registry.IsWhitelistAdmin(message) || registry.Bot == nil {
		return
	}
	ctx := context.Background()
	send := func(text string) {
		registry.Bot.Send(message.Chat, text, &telebot.SendOptions{DisableWebPagePreview: true})
	}
	parts := strings.Fields(message.Text)
	if len(parts) == 1 {
		parts = append(parts, "list")
	}
	if len(parts) < 2 {
		send(whitelistUsage)
		return
	}
	switch parts[1] {
	case "list":
		page := 1
		if len(parts) == 3 {
			n, err := strconv.Atoi(parts[2])
			if err != nil || n < 1 || n > 1000000 || strconv.Itoa(n) != parts[2] {
				send(whitelistUsage)
				return
			}
			page = n
		} else if len(parts) != 2 {
			send(whitelistUsage)
			return
		}
		entries, err := registry.ListWhitelistedChats(ctx, message, (page-1)*50)
		if err != nil {
			send("Whitelist read failed.")
			return
		}
		if len(entries) == 0 {
			send("No whitelist entries on this page. Owner private DM is always exempt.")
			return
		}
		lines := []string{fmt.Sprintf("Chat whitelist — page %d (owner private DM is exempt):", page)}
		for _, entry := range entries {
			lines = append(lines, fmt.Sprintf("%d — %s (added by %d)", entry.ChatID, whitelistTitle(entry.Title), entry.AddedBy))
		}
		if len(entries) == 50 {
			lines = append(lines, fmt.Sprintf("Next: !whitelist list %d", page+1))
		}
		send(strings.Join(lines, "\n")) // BotWrapper.Send splits long plaintext safely.
	case "add", "remove", "check":
		if len(parts) != 3 {
			send(whitelistUsage)
			return
		}
		id, err := registry.ParseWhitelistChatID(parts[2])
		if err != nil {
			send("Invalid chat_id. Use a nonzero canonical decimal ID.")
			return
		}
		switch parts[1] {
		case "add":
			if err := registry.AddWhitelistedChat(ctx, message, id); err != nil {
				send("Whitelist add failed: bot membership, chat metadata and database must be available.")
				return
			}
			send(fmt.Sprintf("Chat %d added to whitelist.", id))
		case "remove":
			if err := registry.RemoveWhitelistedChat(ctx, message, id); err != nil {
				send("Whitelist removal failed.")
				return
			}
			text := fmt.Sprintf("Chat %d removed from whitelist.", id)
			if id == message.Chat.ID {
				text += " Owner private DM remains exempt."
			}
			send(text)
		case "check":
			status, err := registry.CheckWhitelistedChat(ctx, message, id)
			if err != nil {
				send(fmt.Sprintf("Chat %d: access denied; verification failed.", id))
				return
			}
			send(fmt.Sprintf("Chat %d: listed=%t, bot_member=%t, owner_dm_exempt=%t, allowed=%t", id, status.Listed, status.Member, status.OwnerExempt, status.OwnerExempt || (status.Listed && status.Member)))
		}
	default:
		send(whitelistUsage)
	}
}
