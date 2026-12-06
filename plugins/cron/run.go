package cron

import (
	"context"
	"database/sql"
	"fmt"
	"github.com/focusshifter/muxgoob/database"
	"github.com/focusshifter/muxgoob/registry"
	"github.com/tucnak/telebot"
	"log"
	"strconv"
	"time"
)

func (p *CronPlugin) handleRun(message *telebot.Message, parts []string) {
	// Synthetic scheduled commands must not recursively launch cron jobs.
	if message.ID <= 0 || !registry.IsOwnerMessage(message) || !registry.ChatAllowed(context.Background(), message.Chat.ID) {
		return
	}
	chatID := message.Chat.ID
	if parts[1] != "" {
		var err error
		chatID, err = strconv.ParseInt(parts[1], 10, 64)
		if err != nil {
			p.reply(message, "Invalid chat_id")
			return
		}
	}
	if chatID != message.Chat.ID && !registry.IsPrivateOwnerMessage(message) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !registry.ChatAllowed(ctx, chatID) {
		p.reply(message, "Cron target is not allowed.")
		return
	}
	if database.DB == nil {
		p.reply(message, "Cron database is unavailable.")
		return
	}
	job, err := loadJob(chatID, parts[2])
	if err == sql.ErrNoRows {
		p.reply(message, fmt.Sprintf("Cron job %q was not found for chat %d.", parts[2], chatID))
		return
	}
	if err != nil {
		log.Printf("[cron] Manual lookup failed: %v", err)
		p.reply(message, "Failed to load cron job.")
		return
	}
	// Use the scheduler's normal dispatch path; do not alter the stored command,
	// expression, timestamps or the scheduler's next automatic occurrence.
	if err = enqueueScheduledCommand(ctx, job); err != nil {
		log.Printf("[cron] Manual enqueue failed %d/%s: %v", job.ChatID, job.Alias, err)
		p.reply(message, "Failed to queue cron job; target unavailable or queue busy.")
		return
	}
	log.Printf("[cron] Manual job queued owner=%d target_chat=%d alias=%q", message.Sender.ID, chatID, job.Alias)
	p.reply(message, fmt.Sprintf("Cron job %q queued for chat %d. Schedule unchanged.", job.Alias, chatID))
}
