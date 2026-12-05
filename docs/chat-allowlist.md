# Chat whitelist

The bot installs its chat-access policy before starting any plugin or accepting
Telegram updates. `owner_user_id` must be the administrator's numeric Telegram
user ID; missing/invalid identity or policy initialization aborts startup.

The administrator's private chat is exempt. All other targets require a persisted
`chat_allowlist` entry and current bot membership. Missing entries, database
errors and membership API failures deny access. Group administrators and a
matching display name/username cannot manage this list.

Owner-only commands, accepted exclusively in that numeric owner's private chat:

- `!whitelist` / `!whitelist list`
- `!whitelist add <chat_id>` (checks the target and bot membership)
- `!whitelist remove <chat_id>` (revokes access without leaving the group)
- `!whitelist check <chat_id>`

The list lives in SQLite, not in prompts or model memory. Changes take effect
without a model call or restart. Only negative membership answers may be cached; successful checks are
refreshed so bot removal does not grant a positive-cache grace period. The
allowlist is read afresh, and each completion/tool-loop iteration is reauthorized.

Admission is checked before incoming persistence and video-job enqueue, before
queued/scheduled dispatch and background inference, and again on outgoing bot
operations. This includes silent photo/video/FixupX processing: not replying is
not enough to prevent unauthorized token usage. Scheduled jobs for excluded
chats remain stored but cannot execute there. The owner's intentional private
read-only administrative research remains distinct from permission to send or
start media processing in another chat.

Historical chat data are not deleted when access is revoked. Private model tools
remain bound to their authenticated scope; a content-cache key or a source URL
is not authorization.
