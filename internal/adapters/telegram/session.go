package telegram

import (
	"context"
	"fmt"
	"strings"

	"github.com/onionj/lili-agent/internal/attachments"
	"github.com/onionj/lili-agent/internal/transport"
)

type telegramTarget struct {
	chatID         int64
	threadID       int
	typingThreadID int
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

	origin := fmt.Sprintf("Telegram (%s, chat_id=%d", msg.Chat.Type, msg.Chat.ID)
	if msg.Chat.Title != "" {
		origin += fmt.Sprintf(", group title (untrusted label)=%q", msg.Chat.Title)
	}
	if topic := msg.typingTopicID(); topic > 0 {
		origin += fmt.Sprintf(", topic_id=%d", topic)
	}
	target := telegramTarget{chatID: msg.Chat.ID, threadID: msg.topicID(), typingThreadID: msg.typingTopicID()}
	in := transport.Incoming{
		Turn:         transport.Turn{Destination: notificationDestination(target.chatID, target.threadID), Origin: origin + ")"},
		SessionID:    telegramSessionID(target.chatID, target.threadID),
		HistoryScope: telegramSessionID(target.chatID, 0),
		Text:         text, BotName: b.username, CanManageSafety: true,
	}
	for _, file := range files {
		in.Files = append(in.Files, func(ctx context.Context) (attachments.Received, error) { return b.receiveAttachment(ctx, file) })
	}
	b.receiver().Submit(in, &conversation{bot: b, telegramTarget: target})
}

func (b *Bot) receiver() transport.Ingress {
	b.gatewayOnce.Do(func() {
		if b.ingress == nil {
			b.ingress = &transport.Gateway{
				Chat: transport.Chat{Agent: b.agent, Safety: b.safetyMgr}, Logger: b.logger,
				Workspace: b.workspaceDir, Transcriber: b.transcriber,
			}
		}
	})
	return b.ingress
}
