# Mux Goob

A telegram bot made with [Telebot](https://github.com/tucnak/telebot), heavily inspired by [Yatzie](https://github.com/go-telegram-bot/yatzie).

## Inline Codex reasoning settings

The owner can select reasoning effort in the model token itself, without a separate setting:

```text
!ai model openai/gpt-6.3-astra:medium:online
!ai model reply openai/gpt-6.3-astra:low:online <chat_id>
!ai model reply global <chat_id>
```

For GPT models on the `openai-codex` route, `:none`, `:minimal`, `:low`, `:medium`, `:high`, `:xhigh`, and `:max` become the request's `reasoning.effort`; `:online` independently enables native search. The two modifiers can appear in either order. The complete configured token is preserved in SQLite, command acknowledgements and `!ai get`; the provider receives the base model ID, not the effort suffix. Conflicting/duplicate modifiers are rejected. Accepted effort levels are model-dependent; an unsupported level is a provider error, never a silent downgrade. Omit the effort suffix to restore the provider default. This does not expose internal reasoning text or change timeouts, retries, image-generator quality or unrelated workloads. Foreign provider tags such as `:free` and `:thinking` remain opaque and are not reinterpreted as Codex options.

## Owner cron commands

Only the pinned numeric bot owner may manage jobs, from the owner's private chat. Cron expressions use the global IANA `time_zone` in `config.yml` (for example `Europe/Moscow`), rather than the server's timezone. A scheduled command is dispatched to the target chat as if it were sent by the configured owner.

The owner can run an existing job immediately with `!cron run <alias>` in its target chat, or `!cron run <chat_id> <alias>` from the owner's private chat. For example, `!cron run serbia19` or `!cron run captain` in the group. Group administrators and other members cannot launch jobs; an owner command in a group cannot target another chat. The target must still pass the whitelist and bot-membership checks. A manual run queues the normal scheduled command once and does not edit the job or move its next automatic occurrence. The acknowledgement confirms queue admission, not model/image completion; a busy or shutting-down queue produces an error. Synthetic scheduled commands cannot recursively invoke `!cron run`.

```text
!cron add <chat_id> "0 9 * * *" <alias> <command>
!cron list [chat_id]
!cron remove <chat_id> <alias>
!cron reschedule <chat_id> <alias> "0 10 * * *"
!cron update <chat_id> <alias> <command>
```

Jobs are persisted in SQLite and restored after a bot restart. Aliases are unique within a chat; adding an existing alias replaces both its schedule and command. Commands beginning with `!` run unchanged; plain-language instructions are automatically dispatched as a Gooby prompt.
