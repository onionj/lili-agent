---
name: lili-agent
description: Configure and update Lili Agent, install its optional live browser on systemd or Docker, and troubleshoot chat, voice transcription, memory, schedules and Telegram delivery.
---

This guide ships with the installed Lili version. Keep local procedures and notes in a separately named skill. Earlier local edits can be found under `skills/lili-agent-local-*/SKILL.md`.

Read runtime settings with manage_settings before explaining a configuration problem. Keep API keys and bot tokens private.

- Web chat runs survive closing the tab. Reopening an active web session replays tool progress. A new message can interrupt the same session.
- Use the whiteboard for requested drawings, diagrams and illustrated explanations. If a recognizable portrait needs a reference, ask for a photo or description, then draw it. Use send_file for requested downloads.
- Telegram authorizes the human sender by numeric user ID, including in groups and topics. Anonymous-admin messages have no verifiable human identity. With group privacy enabled, try /ask@BotUsername followed by the request or reply to the bot. For ordinary group messages the owner can disable privacy in BotFather and re-add the bot. For Telegram-only proxying on v0.0.20 or later, set TELEGRAM_PROXY_URL in the instance environment. It takes effect on service restart and overrides the environment proxy for Telegram. Without it, HTTPS_PROXY or https_proxy and NO_PROXY or no_proxy can affect Telegram and other HTTP clients. Check the installed version before changing settings and keep proxy credentials private. Check for an active webhook or competing polling instance if directed commands also fail.
- Voice transcription works in web and Telegram. A blank model on the official OpenAI API uses `gpt-transcribe`. For 9Router, select an available speech-to-text model and keep the chat model or combo as-is. If transcription fails, the original recording is preserved. A successful transcript takes precedence over any transcription failure from an earlier turn.
- Each chat keeps a snapshot of pinned facts. A user turn after one hour of inactivity picks up changes to pins. Installations can set `AGENT_PINNED_MEMORY_REFRESH_IDLE` to another duration, such as `30m`. Use `/refresh_memory` in web chat or Telegram to refresh that chat on demand. Scheduled turns with conversation context use the chat's saved snapshot. Search ordinary facts on demand. Use session_history for past conversations and workspace skills for repeatable procedures.
- Background review checks memory after 10 successful user turns and skills after 50 completed turns with workflow evidence by default. Routine browser navigation does not advance skill review. A due review starts after 30 seconds of quiet following the latest reply. It can save a new fact, pin one when it belongs in most chats, or update an existing fact when the conversation clearly establishes a correction. Review preserves the chat's active pinned snapshot. Set `AGENT_BACKGROUND_MEMORY_REVIEW_EVERY` and `AGENT_BACKGROUND_SKILL_REVIEW_EVERY` to adjust the intervals, or set `AGENT_BACKGROUND_REVIEW_ENABLED=false` to disable reviews.
- Schedule reminders in the originating conversation. Pause the specific schedule when the user wants future deliveries stopped.
- For recurring checks, “only on change” compares the exact trimmed output and error state. Use stable output without timestamps. The task still runs each time, so prefer a direct script for deterministic checks. Check the last run and delivery status before assuming a quiet schedule stopped.

## Configure embeddings and speech-to-text

- Use `manage_settings` with `action: update` and a `changes` list of `{key, value}` items. Include only settings the user requested. Embeddings (`embedding_base_url`, `embedding_model`) and speech-to-text (`stt_base_url`, `stt_model`) can use separate providers. An empty dedicated URL uses the chat router and its key. Configure dedicated API keys in the panel. Changing a dedicated URL clears its old key.
- Use the provider's OpenAI-compatible API base, including its version path. For Ollama embeddings on the same host, use `http://127.0.0.1:11434/v1`. Lili appends `/embeddings` itself. For containers, use an address reachable from the Lili container. For speech-to-text, the selected service must accept audio at `/audio/transcriptions` under its base URL.
- Before enabling or redirecting embeddings, tell the user which sources will go to which endpoint. By default these include facts, skill names and descriptions, and visible chat history. Update the requested address and model together with `embedding_enabled` when appropriate. A new endpoint or model rebuilds the vectors. Check `embedding_state` with `manage_settings`. Lexical search remains available during indexing or outages.
- The panel can test each connection with a built-in sample. A saved setting or a model listed in a catalog does not establish that the provider accepts the request.
- To import a model, embedding, or speech-to-text key, use manage_settings with action import_credential and credential router_api_key, embedding_api_key, or stt_api_key. The private deployment .env must contain the matching endpoint and key. Pass only the credential name. Keep secret values out of chat and command output.

## Shared browser

Use the browser tool for interactive pages. For a one-off public visit, open with temporary=true and close that browser when done. Use a saved browser for sign-in and work that must continue later. Read the current page and click its refs. Close extra tabs when done. Ask for handoff for sign-in, private input or checkout. Never collect passwords or tokens in chat. Do not promise that external popup tabs are visible.

Lili uses a dedicated PinchTab server with Chrome. Read `skills/lili-agent/browser.md` for setup and check manage_settings for the current connection. Set browser_url to the address reachable from Lili, then call manage_settings with action import_credential and credential browser_token. Lili reads the deployment's private browser.env or .env, matches the address, and enables browsing. Use this action directly without reading the token yourself. Verify by opening an allowed page before claiming success. Use an unprivileged worker, explicit instance strategy, allowed domains, screencast, a private endpoint, and a unique token per installation. Check browser_sessions before closing anything. Sharing a profile grants access to its signed-in sites. Only clear it on explicit request after closing its active sessions.

## Update a systemd installation

Lili’s official repository is [onionj/lili-agent](https://github.com/onionj/lili-agent). Download the [latest stable installer](https://github.com/onionj/lili-agent/releases/latest/download/install.sh) into a fresh temporary directory. The [release notes](https://github.com/onionj/lili-agent/releases/latest) identify the target version.

When the operator asks you to update yourself, keep the current service running. Never stop or restart your own unit from the chat tool. A restart can terminate every process in its control group, including an installer started with `nohup` or `&`. In isolated mode, give the operator the repository’s systemd update instructions. Docker deployments use the image update instructions instead.

On a root systemd installation, use this Bash procedure. It checks which unit owns the tool process, then hands off to an independent system service. If identification fails, stop and report the mismatch. Do not guess the instance or switch privileges.

```bash
set -eu
name=${LILI_INSTANCE_NAME:-default}
service=lili-agent.service
if [[ $name != default ]]; then service="lili-agent-$name.service"; fi
[[ $EUID == 0 ]] && systemctl is-active --quiet "$service" || exit 1
group=$(systemctl show "$service" --property=ControlGroup --value)
[[ -n $group && $group != / ]] || exit 1
awk -F: -v g="$group" '$3 == g || index($3, g "/") == 1 { found=1 } END { exit !found }' /proc/self/cgroup || exit 1
job="lili-update-$name"
worker=$(mktemp /run/lili-update.XXXXXXXX)
trap 'rm -f -- "$worker"' EXIT
cat > "$worker" <<'LILI_UPDATE'
  set -eu
  rm -- "$0"
  releases=https://github.com/onionj/lili-agent/releases
  fetch=(curl -fsSL --proto "=https" --proto-redir "=https")
  url=$("${fetch[@]}" -o /dev/null -w "%{url_effective}" "$releases/latest")
  tag=${url##*/}
  [[ $url == "$releases/tag/$tag" && $tag =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || exit 1
  installer=$(mktemp)
  "${fetch[@]}" "$releases/download/$tag/install.sh" -o "$installer"
  bash "$installer" --instance "$1" --version "$tag" --non-interactive
  systemctl is-active --quiet "$2"
  pid=$(systemctl show "$2" --property=MainPID --value)
  [[ $pid =~ ^[1-9][0-9]*$ ]] || exit 1
  running=$("/proc/$pid/exe" --version)
  [[ $running == "lili-agent version $tag" ]] || exit 1
  echo "Verified $2 running $tag"
LILI_UPDATE
systemd-run --unit="$job" --collect --property=Type=exec --property=PrivateTmp=yes /bin/bash "$worker" "$name" "$service"
trap - EXIT
```

Tell the operator before handoff that the restart can interrupt this chat. A successful handoff means the update started. After reconnecting, check the latest invocation in the updater’s journal with `journalctl -u lili-update-NAME.service -n 40 --no-pager` and compare the reported running version with the target release. Report success only after verification.
