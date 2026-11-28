package agent

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/onionj/lili-agent/internal/scheduler"
	"github.com/onionj/lili-agent/pkg/llm"
)

func (a *Agent) scheduledMessages(ctx context.Context, sessionID, instruction string) ([]llm.Message, error) {
	run := scheduler.RunContextFrom(ctx)
	var conversation []llm.Message
	var memories []string
	if run.Conversation {
		var err error
		memories, err = a.memoryManager.FrozenSessionFacts(ctx, sessionID)
		if err != nil {
			return nil, fmt.Errorf("read scheduled conversation memory snapshot: %w", err)
		}
		recent, err := a.sessionStore.readSessionHistory(ctx, sessionID, 4, 0, 300, false)
		if err != nil {
			return nil, fmt.Errorf("read scheduled task conversation: %w", err)
		}
		slices.Reverse(recent)
		for _, message := range recent {
			content := message.Content
			if message.Truncated {
				content += "…"
			}
			conversation = append(conversation, llm.Message{Role: message.Role, Content: content})
		}
	}
	return a.promptManager.AssembleScheduledMessages(instruction, run.PreviousResult, conversation, time.Now(), memories...), nil
}
