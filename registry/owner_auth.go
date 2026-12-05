package registry

import "github.com/tucnak/telebot"

// IsOwnerMessage checks identity, not administrative permission. Ordinary owner
// conversation and current-chat reads may use it without requiring a private DM.
func IsOwnerMessage(m *telebot.Message) bool {
	if m == nil || m.Sender == nil {
		return false
	}
	if p := chatAccess.Load(); p != nil {
		return p.valid() && int64(m.Sender.ID) == p.ownerID
	}
	if Config.OwnerUserID > 0 {
		return int64(m.Sender.ID) == Config.OwnerUserID
	}
	// Compatibility for isolated legacy callers only. Runtime always installs
	// chat access (including a denying policy when initialization fails).
	return Config.OwnerUsername != "" && m.Sender.Username == Config.OwnerUsername
}

// IsPrivateOwnerMessage authorizes configuration, mutation and cross-chat reads.
// Installed runtime policy pins the numeric owner independently of config edits;
// neither mutable usernames nor platform group-admin roles confer authority.
func IsPrivateOwnerMessage(m *telebot.Message) bool {
	if chatAccess.Load() != nil {
		return IsWhitelistAdmin(m)
	}
	if m == nil || m.Chat == nil || m.Chat.Type != telebot.ChatPrivate || !IsOwnerMessage(m) {
		return false
	}
	return Config.OwnerUserID <= 0 || m.Chat.ID == Config.OwnerUserID
}
