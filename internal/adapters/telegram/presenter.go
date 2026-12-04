package telegram

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/onionj/lili-agent/internal/agent"
	"github.com/onionj/lili-agent/internal/locale"
	"github.com/onionj/lili-agent/internal/safety"
	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/internal/transport"
)

type conversation struct {
	bot *Bot
	telegramTarget
	refreshTyping     func()
	approvalMessageID int
	retryID           int
	statusID          int
	steps             []string
	lastEdit          time.Time
}

var _ transport.Presenter = (*conversation)(nil)

func (v *conversation) Typing(ctx context.Context) func() {
	refresh, stop := v.bot.startTyping(ctx, v.chatID, v.typingThreadID)
	v.refreshTyping = refresh
	return stop
}

func (v *conversation) Progress(ctx context.Context, ev transport.ChatEvent) error {
	b, chatID, threadID := v.bot, v.chatID, v.threadID
	if ev.Type == agent.EventRetry && ev.Retry != nil {
		retry := ev.Retry
		at := retry.NextAt.UTC().Format("15:04:05 UTC")
		label := fmt.Sprintf(b.text(locale.RetryScheduled), retry.Attempt, retry.Limit, at)
		if v.retryID == 0 {
			v.retryID = b.sendInitialMessage(ctx, chatID, threadID, label)
		} else {
			b.editMessageContext(ctx, chatID, v.retryID, label)
		}
	}
	if ev.Type == agent.EventRetryStarted && v.retryID != 0 {
		label := b.text(locale.RetryStarted)
		b.editMessageContext(ctx, chatID, v.retryID, label)
	}
	if ev.Type == agent.EventToolCall {
		// Mark previous step as done
		if len(v.steps) > 0 {
			lastIdx := len(v.steps) - 1
			v.steps[lastIdx] = strings.Replace(v.steps[lastIdx], "⏳", "✓", 1)
		}
		// Add new active step
		statusText := b.formatToolStatus(ev.ToolName, ev.ToolArgs)
		v.steps = append(v.steps, "⏳ "+statusText)

		if v.statusID == 0 {
			// Only send the status message on the first real tool execution
			v.statusID = b.sendInitialMessage(ctx, chatID, threadID, b.renderStepsMessage(v.steps))
			v.refreshTyping()
			v.lastEdit = time.Now()
		} else if time.Since(v.lastEdit) >= 1200*time.Millisecond {
			// Enforce rate-limit of at least 1200ms between edits to prevent Telegram 429
			v.lastEdit = time.Now()
			if b.editMessageContext(ctx, chatID, v.statusID, b.renderStepsMessage(v.steps)) {
				v.refreshTyping()
			}
		}
	} else if ev.Type == agent.EventToolResult && len(v.steps) > 0 {
		lastIdx := len(v.steps) - 1
		v.steps[lastIdx] = strings.Replace(v.steps[lastIdx], "⏳", "✓", 1)
	}
	return nil
}

func (v *conversation) Approval(ctx context.Context, req *safety.ApprovalRequest) {
	if v.bot.sendApprovalPrompt(ctx, v.chatID, v.threadID, req) {
		v.refreshTyping()
	}
}

func (v *conversation) Decision(ctx context.Context, req *safety.ApprovalRequest) {
	message := locale.SafetyRejected
	if req.Status == safety.StatusApproved {
		message = locale.SafetyApproved
	}
	v.bot.editMessageContext(ctx, v.chatID, v.approvalMessageID, fmt.Sprintf(v.bot.text(message), req.ID))
}

func (v *conversation) Whiteboard(ctx context.Context, board *tools.WhiteboardResult) {
	v.bot.deliverWhiteboard(ctx, v.chatID, v.threadID, board)
	v.refreshTyping()
}

func (v *conversation) Answer(ctx context.Context, finalText string) {
	b, chatID, threadID := v.bot, v.chatID, v.threadID
	// 1. Detect and extract any raw inline SVG dumped by the model into chat text
	if svgMatches := transport.InlineSVG(finalText); len(svgMatches) > 0 {
		for _, rawSVG := range svgMatches {
			if ctx.Err() != nil {
				return
			}
			b.sendInlineSVG(ctx, chatID, threadID, rawSVG)
		}
		// Collapse the large raw SVG block into an expandable compact quote
		finalText = transport.ReplaceInlineSVG(finalText, func(match string) string {
			escaped := strings.ReplaceAll(match, "&", "&amp;")
			escaped = strings.ReplaceAll(escaped, "<", "&lt;")
			escaped = strings.ReplaceAll(escaped, ">", "&gt;")
			return fmt.Sprintf(b.text(locale.SvgSource), escaped)
		})
	}

	v.Reply(ctx, finalText)
}

func (v *conversation) Reply(ctx context.Context, finalText string) {
	b, chatID, threadID := v.bot, v.chatID, v.threadID
	if v.statusID != 0 {
		if len(finalText) <= maxTelegramChunk {
			edited := b.editMessageContext(ctx, chatID, v.statusID, finalText)
			if !edited {
				_ = b.sendReplyContext(ctx, chatID, threadID, finalText)
			}
		} else {
			firstChunk, remainder := splitTelegramMessage(finalText)
			if !b.editMessageContext(ctx, chatID, v.statusID, firstChunk) {
				remainder = finalText
			}
			_ = b.sendReplyContext(ctx, chatID, threadID, remainder)
		}
	} else {
		_ = b.sendReplyContext(ctx, chatID, threadID, finalText)
	}

	v.statusID = 0
}

func (v *conversation) File(ctx context.Context, file *os.File, info os.FileInfo, output *agent.ChatFile) error {
	return v.bot.uploadWorkspaceFile(ctx, v.chatID, v.threadID, file, info, output.Caption)
}

func (v *conversation) Close(interrupted bool) {
	if v.retryID != 0 {
		v.bot.deleteMessage(v.chatID, v.retryID)
	}
	if interrupted && v.statusID != 0 {
		go v.bot.deleteMessage(v.chatID, v.statusID)
	}
}
