package telegram

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/onionj/lili-agent/internal/agent"
	"github.com/onionj/lili-agent/internal/attachments"
	"github.com/onionj/lili-agent/internal/scheduler"
	"github.com/onionj/lili-agent/internal/tools"
)

type telegramWork struct {
	origin         string
	chatID         int64
	threadID       int
	typingThreadID int
	text           string
	files          []incomingFile
	command        string
	interrupts     bool
}

type telegramSession struct {
	active  context.CancelCauseFunc
	pending []telegramWork
}

func (m *Message) topicID() int {
	if m.IsTopicMessage && (m.Chat.Type == "private" || m.MessageThreadID > 1) {
		return m.MessageThreadID
	}
	return 0
}

func (m *Message) typingTopicID() int {
	threadID := m.topicID()
	// Forum General uses topic 1 for chat actions and the chat itself for replies.
	if threadID == 0 && m.Chat.Type == "supergroup" && m.Chat.IsForum {
		return 1
	}
	return threadID
}

func telegramSessionID(chatID int64, threadID int) string {
	if threadID > 0 {
		return fmt.Sprintf("tg:%d:topic:%d", chatID, threadID)
	}
	return fmt.Sprintf("tg:%d", chatID)
}

// handleMessage admits messages in Telegram update order. Model and command
// work runs independently so polling can deliver follow-ups immediately.
func (b *Bot) handleMessage(msg *Message) {
	if msg == nil || msg.SenderChat != nil || !b.isUserAllowed(msg.From) {
		return
	}
	text := strings.TrimSpace(msg.Text)
	files := msg.incomingFiles()
	if len(files) > 0 {
		text = strings.TrimSpace(msg.Caption)
	}
	if !agent.HasMessageText(text) && len(files) == 0 {
		return
	}
	questionMark := len(files) == 0 && (text == "?" || text == "؟")

	var command string
	if len(files) == 0 && strings.HasPrefix(text, "/") {
		fields := strings.Fields(text)
		name, target, hasTarget := strings.Cut(fields[0], "@")
		if hasTarget && (b.username == "" || !strings.EqualFold(target, b.username)) {
			return
		}
		switch name = strings.ToLower(name); name {
		case "/ask":
			prompt := strings.TrimSpace(strings.TrimPrefix(text, fields[0]))
			if agent.HasMessageText(prompt) {
				text = prompt
			} else {
				command = name
			}
		case "/start", "/help", "/clear", "/reset", "/compact", "/compress",
			"/memory", "/facts", "/remember", "/refresh_memory", "/learn", "/status", "/safety",
			"/approve", "/reject", "/prompt", "/read", "/stop", "/cancel":
			command = name
		}
	}

	origin := fmt.Sprintf("Telegram (%s, chat_id=%d", msg.Chat.Type, msg.Chat.ID)
	if msg.Chat.Title != "" {
		origin += fmt.Sprintf(", group title (untrusted label)=%q", msg.Chat.Title)
	}
	if topic := msg.typingTopicID(); topic > 0 {
		origin += fmt.Sprintf(", topic_id=%d", topic)
	}
	work := telegramWork{
		origin: origin + ")",
		chatID: msg.Chat.ID, threadID: msg.topicID(), typingThreadID: msg.typingTopicID(),
		text: text, files: files, command: command,
	}
	sessionID := telegramSessionID(work.chatID, work.threadID)
	if questionMark {
		b.sessionMu.Lock()
		session := b.sessions[sessionID]
		busy := session != nil && (session.active != nil || len(session.pending) != 0)
		b.sessionMu.Unlock()

		lang := b.agent.GetConfig().DefaultLanguage
		reply := "Send a question or use /help to see the commands."
		if lang == "fa" {
			reply = "سؤالت رو بفرست، یا برای دیدن دستورها /help رو بزن."
		}
		if busy || b.agent.IsSessionRunning(sessionID) {
			reply = "I'm still working on your previous message."
			if lang == "fa" {
				reply = "هنوز دارم روی پیام قبلی کار می‌کنم."
			}
		}
		go b.sendReply(work.chatID, work.threadID, reply)
		return
	}
	if command == "/read" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err := b.agent.GetSessionStore().MarkTelegramSessionRead(ctx, sessionID)
		cancel()
		go func() {
			if err != nil {
				b.sendReply(work.chatID, work.threadID, "وضعیت خواندن ذخیره نشد. دوباره امتحان کنید.")
			} else {
				b.sendReply(work.chatID, work.threadID, "نشان پیام خوانده‌نشده در پنل پاک شد.")
			}
		}()
		return
	}
	if command == "/stop" || command == "/cancel" {
		stopped := b.stopSession(sessionID)
		go func() {
			if stopped {
				b.sendReply(work.chatID, work.threadID, "⏹️ دستور توقف پردازش با موفقیت اعمال شد.")
			} else {
				b.sendReply(work.chatID, work.threadID, "هیچ پردازش فعالی برای متوقف کردن در این تاپیک وجود ندارد.")
			}
		}()
		return
	}
	b.enqueueWork(sessionID, work)
}

func (b *Bot) enqueueWork(sessionID string, work telegramWork) {
	b.sessionMu.Lock()
	defer b.sessionMu.Unlock()

	session := b.sessions[sessionID]
	if session == nil {
		if b.sessions == nil {
			b.sessions = make(map[string]*telegramSession)
		}
		session = &telegramSession{}
		b.sessions[sessionID] = session
		go b.runSession(sessionID, session)
	}

	if work.command == "" {
		if session.active != nil {
			session.active(agent.ErrSteered)
			work.interrupts = true
		}
		if last := len(session.pending) - 1; last >= 0 && session.pending[last].command == "" &&
			len(session.pending[last].files)+len(work.files) <= attachments.MaxFiles {
			session.pending[last].text = strings.TrimSpace(session.pending[last].text + "\n\n" + work.text)
			session.pending[last].files = append(session.pending[last].files, work.files...)
			session.pending[last].interrupts = session.pending[last].interrupts || work.interrupts
			return
		}
	}
	session.pending = append(session.pending, work)
}

func (b *Bot) stopSession(sessionID string) bool {
	b.sessionMu.Lock()
	defer b.sessionMu.Unlock()

	var stopped bool
	if session := b.sessions[sessionID]; session != nil {
		if session.active != nil {
			session.active(agent.ErrStoppedByUser)
			stopped = true
		}
		pending := session.pending[:0]
		for _, work := range session.pending {
			if work.command == "" {
				stopped = true
			} else {
				pending = append(pending, work)
			}
		}
		clear(session.pending[len(pending):])
		session.pending = pending
	}
	return b.agent.CancelSession(sessionID) || stopped
}

func (b *Bot) runSession(sessionID string, session *telegramSession) {
	for {
		b.sessionMu.Lock()
		if len(session.pending) == 0 {
			delete(b.sessions, sessionID)
			b.sessionMu.Unlock()
			return
		}
		work := session.pending[0]
		session.pending[0] = telegramWork{}
		session.pending = session.pending[1:]

		ctx := scheduler.WithTelegramDestination(context.Background(), work.chatID, work.threadID)
		ctx = agent.WithSessionOrigin(ctx, work.origin)
		ctx = tools.WithTelegramSessionHistory(ctx, work.chatID)
		if work.command == "" {
			ctx = agent.WithInterruptingTurn(ctx)
		}
		if work.interrupts {
			ctx = agent.WithMidTurnFollowup(ctx)
		}
		ctx, cancel := context.WithCancelCause(ctx)
		if work.command == "" {
			session.active = cancel
		}
		b.sessionMu.Unlock()

		b.processMessage(ctx, sessionID, work)
		cancel(nil)

		b.sessionMu.Lock()
		session.active = nil
		b.sessionMu.Unlock()
	}
}
