---
name: lili-agent
description: Configure Lili and troubleshoot its chat, voice transcription, memory, visual tools, schedules and Telegram delivery.
---

Read runtime settings with manage_settings before explaining a configuration problem. Keep API keys and bot tokens private.

- Web chat runs survive closing the tab. Reopening an active web session replays tool progress. A new message can interrupt the same session.
- Use the whiteboard for requested drawings, diagrams and illustrated explanations. If a recognizable portrait needs a reference, ask for a photo or description, then draw it. Use send_file for requested downloads.
- Telegram authorizes the human sender by numeric user ID, including in groups and topics. Anonymous-admin messages have no verifiable human identity. With group privacy enabled, try /ask@BotUsername followed by the request or reply to the bot. For ordinary group messages the owner can disable privacy in BotFather and re-add the bot. Check for an active webhook or competing polling instance if directed commands also fail.
- Enable **Voice transcription** in Settings for web and Telegram. It uses the active chat URL and key by default. For the official OpenAI API, a blank model uses `gpt-transcribe`. For another OpenAI-compatible endpoint, enter a working transcription model ID. For 9Router, choose a speech-to-text provider connected there and keep the chat model or combo as-is. Use the separate transcription connection fields only for a distinct endpoint. If transcription fails, the original recording is preserved. Check the configured model with a short test recording before concluding that a model in the provider catalog is usable.
- Each chat keeps a snapshot of pinned facts. A user turn after one hour of inactivity picks up changes to pins. Installations can set `AGENT_PINNED_MEMORY_REFRESH_IDLE` to another duration, such as `30m`. Use `/refresh_memory` in web chat or Telegram to refresh that chat on demand. Scheduled turns with conversation context use the chat's saved snapshot. Search ordinary facts on demand. Use session_history for past conversations and workspace skills for repeatable procedures.
- Background review checks memory after 10 successful user turns and skills after 10 tool rounds across turns by default. It can save a new fact, pin one when it belongs in most chats, or update an existing fact when the conversation clearly establishes a correction. Review preserves the chat's active pinned snapshot. Set `AGENT_BACKGROUND_MEMORY_REVIEW_EVERY` and `AGENT_BACKGROUND_SKILL_REVIEW_EVERY` to adjust the intervals, or set `AGENT_BACKGROUND_REVIEW_ENABLED=false` to disable reviews.
- Schedule reminders in the originating conversation. Pause the specific schedule when the user wants future deliveries stopped.
