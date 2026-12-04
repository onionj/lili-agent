package telegram

import "github.com/onionj/lili-agent/internal/locale"

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/onionj/lili-agent/internal/agent"
	"github.com/onionj/lili-agent/internal/attachments"
	"github.com/onionj/lili-agent/internal/safety"
	"github.com/onionj/lili-agent/internal/settings"
	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/internal/transport"
	"github.com/onionj/lili-agent/pkg/logger"
)

// ── Telegram Bot API Types ──────────────────────────────────────────────────

type User struct {
	ID        int64  `json:"id"`
	IsBot     bool   `json:"is_bot"`
	FirstName string `json:"first_name"`
	Username  string `json:"username,omitempty"`
}

type Chat struct {
	ID      int64  `json:"id"`
	Type    string `json:"type"`
	Title   string `json:"title,omitempty"`
	IsForum bool   `json:"is_forum,omitempty"`
}

type Message struct {
	MessageID       int            `json:"message_id"`
	MessageThreadID int            `json:"message_thread_id,omitempty"` // For Telegram Forum Topics
	IsTopicMessage  bool           `json:"is_topic_message,omitempty"`
	From            *User          `json:"from,omitempty"`
	SenderChat      *Chat          `json:"sender_chat,omitempty"`
	Chat            Chat           `json:"chat"`
	Text            string         `json:"text,omitempty"`
	Caption         string         `json:"caption,omitempty"`
	Photos          []incomingFile `json:"photo,omitempty"`
	Document        *incomingFile  `json:"document,omitempty"`
	Voice           *incomingFile  `json:"voice,omitempty"`
	Audio           *incomingFile  `json:"audio,omitempty"`
	Date            int64          `json:"date"`
}

type Update struct {
	UpdateID      int            `json:"update_id"`
	Message       *Message       `json:"message,omitempty"`
	EditedMessage *Message       `json:"edited_message,omitempty"`
	CallbackQuery *CallbackQuery `json:"callback_query,omitempty"`
}

type InlineKeyboardButton struct {
	Text         string `json:"text"`
	CallbackData string `json:"callback_data"`
}

type InlineKeyboardMarkup struct {
	InlineKeyboard [][]InlineKeyboardButton `json:"inline_keyboard"`
}

type CallbackQuery struct {
	ID      string   `json:"id"`
	From    *User    `json:"from,omitempty"`
	Message *Message `json:"message,omitempty"`
	Data    string   `json:"data"`
}

type apiResponse[T any] struct {
	OK          bool   `json:"ok"`
	Result      T      `json:"result"`
	Description string `json:"description,omitempty"`
}

type sendMessagePayload struct {
	ChatID          int64                 `json:"chat_id"`
	MessageThreadID int                   `json:"message_thread_id,omitempty"`
	Text            string                `json:"text"`
	ParseMode       string                `json:"parse_mode,omitempty"`
	ReplyMarkup     *InlineKeyboardMarkup `json:"reply_markup,omitempty"`
}

type sendActionPayload struct {
	ChatID          int64  `json:"chat_id"`
	MessageThreadID int    `json:"message_thread_id,omitempty"`
	Action          string `json:"action"`
}

// ── Bot Implementation ──────────────────────────────────────────────────────

type Bot struct {
	token        string
	apiBaseURL   string
	username     string
	agent        *agent.Agent
	logger       *logger.Logger
	httpClient   *http.Client
	safetyMgr    *safety.Manager
	workspaceDir string
	transcriber  func() attachments.Transcriber
	allowedMu    sync.RWMutex
	allowedUsers map[int64]bool
	ingress      transport.Ingress
	gatewayOnce  sync.Once
	pollCtx      context.Context
	stopPolling  context.CancelFunc
	startOnce    sync.Once
}

func (b *Bot) SetSafetyManager(mgr *safety.Manager) {
	b.safetyMgr = mgr
}

// SetWorkspaceDir configures the file root before the bot starts polling.
func (b *Bot) SetWorkspaceDir(dir string) {
	b.workspaceDir = dir
}

// SetAllowedUsers replaces the entire list. Any invalid entry closes access.
func (b *Bot) SetAllowedUsers(users []string) {
	allowed, err := settings.TelegramSenderIDs(users)
	if err != nil && b.logger != nil && strings.TrimSpace(strings.Join(users, ",")) != "" {
		b.logger.Warn("Telegram access disabled", map[string]any{"reason": err.Error()})
	}
	b.allowedMu.Lock()
	b.allowedUsers = allowed
	b.allowedMu.Unlock()
}

func (b *Bot) isUserAllowed(user *User) bool {
	if user == nil || user.IsBot {
		return false
	}
	b.allowedMu.RLock()
	defer b.allowedMu.RUnlock()
	return b.allowedUsers[user.ID]
}

var botTokenPattern = regexp.MustCompile(`^[1-9][0-9]*:[A-Za-z0-9_-]+$`)

// NewBot prepares a Telegram bot. Start connects it to Telegram.
func NewBot(token, proxyURL string, agent *agent.Agent, logger *logger.Logger) (*Bot, error) {
	token = strings.TrimSpace(token)
	if !botTokenPattern.MatchString(token) {
		return nil, fmt.Errorf("invalid Telegram bot token format")
	}

	client := &http.Client{Timeout: 65 * time.Second}
	if proxyURL = strings.TrimSpace(proxyURL); proxyURL != "" {
		u, err := url.Parse(proxyURL)
		if err != nil || u.Hostname() == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.HasSuffix(u.Host, ":") {
			return nil, errors.New("invalid TELEGRAM_PROXY_URL: expected a proxy address")
		}
		switch u.Scheme {
		case "http", "https", "socks5", "socks5h":
		default:
			return nil, errors.New("TELEGRAM_PROXY_URL supports http, https, socks5 and socks5h")
		}
		if port := u.Port(); port != "" {
			n, err := strconv.ParseUint(port, 10, 16)
			if err != nil || n == 0 {
				return nil, errors.New("invalid TELEGRAM_PROXY_URL port")
			}
		}
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.Proxy = http.ProxyURL(u)
		client.Transport = transport
	}
	pollCtx, stopPolling := context.WithCancel(context.Background())
	return &Bot{
		token:       token,
		apiBaseURL:  fmt.Sprintf("https://api.telegram.org/bot%s", token),
		agent:       agent,
		logger:      logger,
		httpClient:  client,
		pollCtx:     pollCtx,
		stopPolling: stopPolling,
	}, nil
}

type botCommand struct {
	Command     string `json:"command"`
	Description string `json:"description"`
}

func (b *Bot) setMyCommands(ctx context.Context) error {
	var commands []botCommand
	for _, cmd := range transport.CommandMenu() {
		commands = append(commands, botCommand{Command: cmd.Name, Description: b.text(cmd.Description)})
	}

	payload := map[string]any{
		"commands": commands,
	}
	resp, err := b.postJSON(ctx, "setMyCommands", payload)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	var result apiResponse[bool]
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return fmt.Errorf("decode Telegram command registration: %w", err)
	}
	if !result.OK {
		return fmt.Errorf("Telegram rejected command registration (HTTP %d)", resp.StatusCode)
	}
	return nil
}

var errBotTokenRejected = errors.New("Telegram bot token rejected")

func (b *Bot) getMe(ctx context.Context) (*User, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.apiBaseURL+"/getMe", nil)
	if err != nil {
		return nil, b.telegramRequestError("getMe", err)
	}
	resp, err := b.httpClient.Do(req)
	if err != nil {
		return nil, b.telegramRequestError("getMe", err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return nil, errBotTokenRejected
	}

	var apiResp apiResponse[User]
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return nil, err
	}
	if !apiResp.OK {
		return nil, fmt.Errorf("Telegram getMe failed (HTTP %d)", resp.StatusCode)
	}
	return &apiResp.Result, nil
}

// Start connects to Telegram and begins polling in the background.
func (b *Bot) Start(ingress transport.Ingress) {
	b.startOnce.Do(func() {
		b.ingress = ingress
		go b.connectAndPoll()
	})
}

func (b *Bot) connectAndPoll() {
	delay := 3 * time.Second
	for b.pollCtx.Err() == nil {
		me, err := b.getMe(b.pollCtx)
		if b.pollCtx.Err() != nil {
			return
		}
		if err == nil {
			b.username = me.Username
			b.logger.Info("Telegram bot connected", map[string]any{
				"bot_username": me.Username, "bot_id": me.ID,
			})
			go func() {
				if err := b.setMyCommands(b.pollCtx); err != nil && b.pollCtx.Err() == nil {
					b.logger.Warn("Could not register Telegram commands", map[string]any{"error": err.Error()})
				}
			}()
			b.poll()
			return
		}
		if errors.Is(err, errBotTokenRejected) {
			b.logger.Warn("Telegram bot token rejected", nil)
			return
		}
		b.logger.Warn("Telegram connection failed (retrying)", map[string]any{"error": err.Error()})
		select {
		case <-b.pollCtx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(delay*2, 30*time.Second)
	}
}

func (b *Bot) poll() {
	b.logger.Info("Starting Telegram Bot long-polling loop", nil)
	defer b.logger.Info("Telegram bot stopped receiving updates", nil)
	offset := 0
	for b.pollCtx.Err() == nil {
		updates, err := b.getUpdates(b.pollCtx, offset, 45)
		if err != nil {
			if b.pollCtx.Err() != nil {
				return
			}
			b.logger.Warn("Failed to get Telegram updates (retrying)", map[string]any{"error": err.Error()})
			select {
			case <-b.pollCtx.Done():
				return
			case <-time.After(3 * time.Second):
			}
			continue
		}

		for _, u := range updates {
			if b.pollCtx.Err() != nil {
				return
			}
			if u.UpdateID >= offset {
				offset = u.UpdateID + 1
			}
			if u.Message != nil {
				b.handleMessage(u.Message)
			}
			if u.EditedMessage != nil {
				b.handleMessage(u.EditedMessage)
			}
			if u.CallbackQuery != nil {
				go b.handleCallbackQuery(u.CallbackQuery)
			}
		}
	}
}

// Stop stops the bot polling
func (b *Bot) Stop() {
	b.stopPolling()
}

func (b *Bot) getUpdates(ctx context.Context, offset, timeout int) ([]Update, error) {
	url := fmt.Sprintf("%s/getUpdates?offset=%d&timeout=%d", b.apiBaseURL, offset, timeout)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, b.telegramRequestError("getUpdates", err)
	}
	query := req.URL.Query()
	query.Set("allowed_updates", `["message","edited_message","callback_query"]`)
	req.URL.RawQuery = query.Encode()
	resp, err := b.httpClient.Do(req)
	if err != nil {
		return nil, b.telegramRequestError("getUpdates", err)
	}
	defer resp.Body.Close()

	var apiResp apiResponse[[]Update]
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return nil, err
	}
	if !apiResp.OK {
		return nil, fmt.Errorf("getUpdates error: %s", apiResp.Description)
	}
	return apiResp.Result, nil
}

func (b *Bot) deliverWhiteboard(ctx context.Context, chatID int64, threadID int, board *tools.WhiteboardResult) {
	if board.FilePath == "" {
		return
	}

	caption := board.Title
	if board.Caption != "" {
		caption += "\n" + board.Caption
	}
	if strings.EqualFold(filepath.Ext(board.FilePath), ".svg") {
		if pngPath, err := convertSVGToPNG(ctx, board.FilePath); err == nil {
			defer os.Remove(pngPath)
			if err := b.sendMediaFile(ctx, "sendPhoto", "photo", chatID, threadID, pngPath, caption); err == nil {
				_ = os.Remove(board.FilePath)
				return
			}
		}
	}
	if err := b.sendMediaFile(ctx, "sendDocument", "document", chatID, threadID, board.FilePath, caption); err != nil {
		b.logger.Warn("could not deliver whiteboard", map[string]any{"board_id": board.ID})
		return
	}
	_ = os.Remove(board.FilePath)
}

// renderStepsMessage formats accumulated steps preserving past states while capping display length
func (b *Bot) renderStepsMessage(steps []string) string {
	var sb strings.Builder
	sb.WriteString(b.text(locale.ToolsTitle))

	// Limit to the last 4 active/recent steps so the message stays compact
	start := 0
	if len(steps) > 4 {
		start = len(steps) - 4
		sb.WriteString(fmt.Sprintf(b.text(locale.ToolsEarlier), start))
	}

	for i := start; i < len(steps); i++ {
		sb.WriteString(steps[i] + "\n")
	}
	return sb.String()
}

// convertSVGToPNG renders an SVG file to high-resolution PNG using macOS QuickLook
func convertSVGToPNG(ctx context.Context, svgPath string) (string, error) {
	pngPath := svgPath + ".png"
	if fi, err := os.Stat(pngPath); err == nil && fi.Size() > 0 {
		return pngPath, nil
	}
	dir := filepath.Dir(svgPath)
	cmd := exec.CommandContext(ctx, "qlmanage", "-t", "-s", "1200", "-o", dir, svgPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("qlmanage failed: %w (output: %s)", err, string(out))
	}
	if fi, err := os.Stat(pngPath); err == nil && fi.Size() > 0 {
		return pngPath, nil
	}
	return "", fmt.Errorf("png thumbnail not generated at %s", pngPath)
}

func (b *Bot) sendInlineSVG(ctx context.Context, chatID int64, threadID int, svg string) {
	file, err := os.CreateTemp("", "lili_inline_*.svg")
	if err != nil {
		return
	}
	defer os.Remove(file.Name())
	defer os.Remove(file.Name() + ".png")
	_, err = io.WriteString(file, svg)
	closeErr := file.Close()
	if err != nil || closeErr != nil {
		return
	}
	if pngPath, err := convertSVGToPNG(ctx, file.Name()); err == nil {
		_ = b.sendMediaFile(ctx, "sendPhoto", "photo", chatID, threadID, pngPath, b.text(locale.SvgCaption))
	}
}

func (b *Bot) sendWorkspaceFile(ctx context.Context, chatID int64, threadID int, path, caption string) error {
	return transport.DeliverFile(b.workspaceDir, path, func(file *os.File, info os.FileInfo) error {
		return b.uploadWorkspaceFile(ctx, chatID, threadID, file, info, caption)
	})
}

func (b *Bot) uploadWorkspaceFile(ctx context.Context, chatID int64, threadID int, file *os.File, info os.FileInfo, caption string) error {
	name := info.Name()
	if caption == "" {
		caption = "📁 " + name
	}

	extension := strings.ToLower(filepath.Ext(name))
	if info.Size() <= maxTelegramPhotoSize &&
		(extension == ".png" || extension == ".jpg" || extension == ".jpeg" || extension == ".webp") {
		return b.uploadTelegramFile(ctx, "sendPhoto", "photo", chatID, threadID, file, name, caption)
	}
	return b.uploadTelegramFile(ctx, "sendDocument", "document", chatID, threadID, file, name, caption)
}

// SendPhoto uploads a rendered image from a trusted local path.
func (b *Bot) SendPhoto(chatID int64, threadID int, filePath string, caption string) error {
	return b.sendMediaFile(context.Background(), "sendPhoto", "photo", chatID, threadID, filePath, caption)
}

// SendDocument uploads a document from a trusted local path.
func (b *Bot) SendDocument(chatID int64, threadID int, filePath string, caption string) error {
	return b.sendMediaFile(context.Background(), "sendDocument", "document", chatID, threadID, filePath, caption)
}

func (b *Bot) sendMediaFile(ctx context.Context, method, field string, chatID int64, threadID int, filePath, caption string) error {
	file, err := os.Open(filePath)
	if err != nil {
		return err
	}
	defer file.Close()
	return b.uploadTelegramFile(ctx, method, field, chatID, threadID, file, filepath.Base(filePath), caption)
}

const (
	maxTelegramPhotoSize    = 10 * 1024 * 1024
	maxTelegramDocumentSize = 50 * 1024 * 1024
)

func (b *Bot) uploadTelegramFile(ctx context.Context, method, field string, chatID int64, threadID int, file *os.File, name, caption string) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("telegram upload requires a regular file")
	}
	limit := int64(maxTelegramDocumentSize)
	if field == "photo" {
		limit = maxTelegramPhotoSize
	}
	if info.Size() > limit {
		return fmt.Errorf("telegram upload exceeds %d MB", limit/(1024*1024))
	}

	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)
	_ = writer.WriteField("chat_id", fmt.Sprintf("%d", chatID))
	if threadID != 0 {
		_ = writer.WriteField("message_thread_id", fmt.Sprintf("%d", threadID))
	}
	if caption != "" {
		_ = writer.WriteField("caption", caption)
	}
	part, err := writer.CreateFormFile(field, name)
	if err != nil {
		return err
	}
	copied, err := io.Copy(part, io.LimitReader(file, limit+1))
	if err != nil {
		return err
	}
	if copied > limit {
		return fmt.Errorf("telegram upload exceeds %d MB", limit/(1024*1024))
	}
	if err := writer.Close(); err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.apiBaseURL+"/"+method, body)
	if err != nil {
		return b.telegramRequestError(method, err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	resp, err := b.httpClient.Do(req)
	if err != nil {
		return b.telegramRequestError(method, err)
	}
	defer resp.Body.Close()

	var apiResp apiResponse[Message]
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return fmt.Errorf("telegram %s HTTP %d: %w", method, resp.StatusCode, err)
	}
	if !apiResp.OK {
		return fmt.Errorf("telegram %s: %s", method, apiResp.Description)
	}
	return nil
}

func (b *Bot) formatToolStatus(toolName, toolArgs string) string {
	lang := "en"
	if b.agent != nil {
		lang = b.agent.GetConfig().DefaultLanguage
	}
	return tools.FormatToolStatusWithLang(lang, toolName, toolArgs)
}

type editMessagePayload struct {
	ChatID    int64  `json:"chat_id"`
	MessageID int    `json:"message_id"`
	Text      string `json:"text"`
	ParseMode string `json:"parse_mode,omitempty"`
}

// markdownToTelegramHTML converts Markdown into safe Telegram HTML so that underscores
// in identifiers (e.g. agent_chat_messages) do not trigger Telegram Markdown parse errors.
func markdownToTelegramHTML(text string) string {
	// Preserve pre-existing safe Telegram HTML tags
	reValidTag := regexp.MustCompile(`(?i)</?(?:b|strong|i|em|u|ins|s|strike|del|code|pre|blockquote(?:\s+expandable)?)(?:\s+class="[^"]*")?>`)
	tags := reValidTag.FindAllString(text, -1)
	for i, tag := range tags {
		placeholder := fmt.Sprintf("___LILI_TAG_%d___", i)
		text = strings.Replace(text, tag, placeholder, 1)
	}

	// 1. Escape HTML special characters
	text = strings.ReplaceAll(text, "&", "&amp;")
	text = strings.ReplaceAll(text, "<", "&lt;")
	text = strings.ReplaceAll(text, ">", "&gt;")

	// 2. Code blocks ```lang\ncode\n```
	reCodeBlock := regexp.MustCompile("(?s)```[a-zA-Z0-9_-]*\n?(.*?)```")
	text = reCodeBlock.ReplaceAllString(text, "<pre><code>$1</code></pre>")

	// 3. Inline code `code`
	reInlineCode := regexp.MustCompile("`([^`\n]+)`")
	text = reInlineCode.ReplaceAllString(text, "<code>$1</code>")

	// 4. Bold **text**
	reBold := regexp.MustCompile(`\*\*([^*\n]+)\*\*`)
	text = reBold.ReplaceAllString(text, "<b>$1</b>")

	// 5. Italic *text* or _text_
	reItalic := regexp.MustCompile(`(?:\*|_)([^*\n_]+)(?:\*|_)`)
	text = reItalic.ReplaceAllString(text, "<i>$1</i>")

	// Restore preserved safe HTML tags
	for i, tag := range tags {
		placeholder := fmt.Sprintf("___LILI_TAG_%d___", i)
		text = strings.Replace(text, placeholder, tag, 1)
	}

	return text
}

func (b *Bot) postJSON(ctx context.Context, method string, payload any) (*http.Response, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.apiBaseURL+"/"+method, bytes.NewReader(body))
	if err == nil {
		req.Header.Set("Content-Type", "application/json")
		var response *http.Response
		response, err = b.httpClient.Do(req)
		if err == nil {
			return response, nil
		}
	}
	return nil, b.telegramRequestError(method, err)
}

func (b *Bot) telegramRequestError(method string, err error) error {
	message := err.Error()
	if b.token != "" {
		message = strings.ReplaceAll(message, b.token, "[redacted]")
	}
	return fmt.Errorf("telegram %s: %s", method, message)
}

func (b *Bot) sendInitialMessage(ctx context.Context, chatID int64, threadID int, text string) int {
	messageID, _ := b.sendMessageText(ctx, chatID, threadID, text)
	return messageID
}

func (b *Bot) sendMessageText(ctx context.Context, chatID int64, threadID int, text string) (int, error) {
	payload := sendMessagePayload{
		ChatID: chatID, MessageThreadID: threadID,
		Text: markdownToTelegramHTML(text), ParseMode: "HTML",
	}
	apiResp, err := b.sendMessageRequest(ctx, payload)
	if err != nil {
		return 0, err
	}
	if !apiResp.OK && strings.Contains(strings.ToLower(apiResp.Description), "parse entities") {
		payload.Text = text
		payload.ParseMode = ""
		apiResp, err = b.sendMessageRequest(ctx, payload)
	}
	if err != nil {
		return 0, err
	}
	if !apiResp.OK {
		return 0, fmt.Errorf("telegram sendMessage: %s", apiResp.Description)
	}
	return apiResp.Result.MessageID, nil
}

func (b *Bot) sendMessageRequest(ctx context.Context, payload sendMessagePayload) (apiResponse[Message], error) {
	var apiResp apiResponse[Message]
	resp, err := b.postJSON(ctx, "sendMessage", payload)
	if err != nil {
		return apiResp, err
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return apiResp, fmt.Errorf("telegram sendMessage HTTP %d: %w", resp.StatusCode, err)
	}
	return apiResp, nil
}

func (b *Bot) editMessage(chatID int64, messageID int, text string) bool {
	return b.editMessageContext(context.Background(), chatID, messageID, text)
}

func (b *Bot) editMessageContext(ctx context.Context, chatID int64, messageID int, text string) bool {
	if messageID == 0 || text == "" {
		return false
	}
	payload := editMessagePayload{
		ChatID: chatID, MessageID: messageID,
		Text: markdownToTelegramHTML(text), ParseMode: "HTML",
	}
	for {
		resp, err := b.postJSON(ctx, "editMessageText", payload)
		if err != nil {
			return false
		}
		var apiResp apiResponse[any]
		err = json.NewDecoder(resp.Body).Decode(&apiResp)
		_ = resp.Body.Close()
		if err == nil && apiResp.OK {
			return true
		}
		if payload.ParseMode == "" || !strings.Contains(strings.ToLower(apiResp.Description), "parse entities") {
			return false
		}
		payload.ParseMode = ""
		payload.Text = text
	}
}

func (b *Bot) deleteMessage(chatID int64, messageID int) {
	resp, err := b.postJSON(context.Background(), "deleteMessage", map[string]any{"chat_id": chatID, "message_id": messageID})
	if err == nil {
		_ = resp.Body.Close()
	}
}

func (b *Bot) startTyping(ctx context.Context, chatID int64, threadID int) (refresh, stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	updates := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.keepTyping(ctx, chatID, threadID, updates)
	}()
	return func() {
			select {
			case updates <- struct{}{}:
			default:
			}
		}, func() {
			cancel()
			<-done
		}
}

// Renew typing before Telegram's five-second limit, and after sending progress to the chat.
func (b *Bot) keepTyping(ctx context.Context, chatID int64, threadID int, refresh <-chan struct{}) {
	const interval = 3 * time.Second
	timer := time.NewTimer(interval)
	defer timer.Stop()
	for ctx.Err() == nil {
		timer.Reset(interval)
		b.sendChatActionContext(ctx, chatID, threadID, "typing")
		select {
		case <-ctx.Done():
			return
		case <-refresh:
		case <-timer.C:
		}
	}
}

func (b *Bot) sendChatActionContext(ctx context.Context, chatID int64, threadID int, action string) {
	requestCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	payload := sendActionPayload{ChatID: chatID, MessageThreadID: threadID, Action: action}
	resp, err := b.postJSON(requestCtx, "sendChatAction", payload)
	if err == nil {
		defer resp.Body.Close()
		var result apiResponse[bool]
		err = json.NewDecoder(resp.Body).Decode(&result)
		if err == nil && !result.OK {
			err = fmt.Errorf("Telegram HTTP %d: %s", resp.StatusCode, result.Description)
		}
	}
	if err != nil && ctx.Err() == nil {
		b.logger.Debug("Telegram chat action failed", map[string]any{"error": err.Error()})
	}
}

// SendMessage sends an arbitrary message to a Telegram chat or thread.
func (b *Bot) SendMessage(chatID int64, threadID int, text string) error {
	return b.SendMessageContext(context.Background(), chatID, threadID, text)
}

// SendMessageContext sends a message using the caller's cancellation and deadline.
func (b *Bot) SendMessageContext(ctx context.Context, chatID int64, threadID int, text string) error {
	return b.sendReplyContext(ctx, chatID, threadID, text)
}

func (b *Bot) sendReply(chatID int64, threadID int, text string) {
	_ = b.sendReplyContext(context.Background(), chatID, threadID, text)
}

const maxTelegramChunk = 4000

func splitTelegramMessage(text string) (string, string) {
	if len(text) <= maxTelegramChunk {
		return text, ""
	}
	cut := strings.LastIndex(text[:maxTelegramChunk], "\n")
	if cut <= 0 {
		cut = maxTelegramChunk
		for !utf8.RuneStart(text[cut]) {
			cut--
		}
	}
	return text[:cut], strings.TrimSpace(text[cut:])
}

func (b *Bot) sendReplyContext(ctx context.Context, chatID int64, threadID int, text string) error {
	for text != "" {
		chunk, remainder := splitTelegramMessage(text)
		if _, err := b.sendMessageText(ctx, chatID, threadID, chunk); err != nil {
			return err
		}
		text = remainder
	}
	return nil
}

func (b *Bot) handleCallbackQuery(cq *CallbackQuery) {
	if cq == nil || !b.isUserAllowed(cq.From) {
		return
	}
	b.answerCallbackQuery(cq.ID)
	if b.safetyMgr == nil {
		return
	}

	// data format: "safety:approve:<id>" or "safety:reject:<id>"
	parts := strings.Split(cq.Data, ":")
	if len(parts) == 3 && parts[0] == "safety" && cq.Message != nil && (parts[1] == "approve" || parts[1] == "reject") {
		action := parts[1]
		reqID := parts[2]
		approve := (action == "approve")

		sessionID := telegramSessionID(cq.Message.Chat.ID, cq.Message.topicID())
		target := telegramTarget{chatID: cq.Message.Chat.ID, threadID: cq.Message.topicID(), typingThreadID: cq.Message.typingTopicID()}
		in := transport.Incoming{
			SessionID: sessionID, CanManageSafety: true,
			Turn: transport.Turn{Destination: notificationDestination(target.chatID, target.threadID)},
		}
		_, err := b.receiver().Decide(in, &conversation{bot: b, telegramTarget: target, approvalMessageID: cq.Message.MessageID}, reqID, approve)
		if err != nil {
			b.sendReply(cq.Message.Chat.ID, cq.Message.topicID(), b.text(locale.SafetyExpired))
			return
		}

	}
}

func (b *Bot) answerCallbackQuery(callbackQueryID string) {
	payload := map[string]string{
		"callback_query_id": callbackQueryID,
	}
	data, _ := json.Marshal(payload)
	url := b.apiBaseURL + "/answerCallbackQuery"
	resp, err := b.httpClient.Post(url, "application/json", bytes.NewReader(data))
	if err == nil {
		defer resp.Body.Close()
	}
}

func (b *Bot) sendApprovalPrompt(ctx context.Context, chatID int64, threadID int, req *safety.ApprovalRequest) bool {
	reqID := req.ID
	text := fmt.Sprintf(b.text(locale.SafetyRequest),
		html.EscapeString(req.Reason), html.EscapeString(req.Execution.Language), html.EscapeString(req.Command), reqID, safety.ApprovalTimeout/time.Minute)
	if req.ToolName == "file_ops" {
		format := b.text(locale.SafetyDeletePrompt)
		text = fmt.Sprintf(format, html.EscapeString(req.Command), safety.ApprovalTimeout/time.Minute)
	}

	markup := &InlineKeyboardMarkup{
		InlineKeyboard: [][]InlineKeyboardButton{
			{
				{Text: b.text(locale.SafetyApproveButton), CallbackData: fmt.Sprintf("safety:approve:%s", reqID)},
				{Text: b.text(locale.SafetyRejectButton), CallbackData: fmt.Sprintf("safety:reject:%s", reqID)},
			},
		},
	}

	payload := sendMessagePayload{
		ChatID:          chatID,
		MessageThreadID: threadID,
		Text:            text,
		ParseMode:       "HTML",
		ReplyMarkup:     markup,
	}

	result, err := b.sendMessageRequest(ctx, payload)
	return err == nil && result.OK
}
