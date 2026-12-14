package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/onionj/lili-agent/internal/prompt"
	"github.com/onionj/lili-agent/internal/settings"
	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/onionj/lili-agent/pkg/logger"
	_ "modernc.org/sqlite"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type mockLLMClient struct {
	mu        sync.Mutex
	responses []*llm.ChatResponse
	callCount int
	requests  []llm.ChatRequest
}

func (m *mockLLMClient) Chat(ctx context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.callCount >= len(m.responses) {
		return nil, errors.New("no mock response configured")
	}
	m.requests = append(m.requests, req)
	resp := m.responses[m.callCount]
	m.callCount++
	return resp, nil
}

func (m *mockLLMClient) ChatStream(ctx context.Context, req llm.ChatRequest, onChunk func(chunk *llm.StreamChunk) error) (*llm.ChatResponse, error) {
	return m.Chat(ctx, req)
}

func (m *mockLLMClient) ListModels(ctx context.Context) ([]string, error) {
	return []string{"mock-model-1", "mock-model-2"}, nil
}

func setupTestAgent(t *testing.T, responses []*llm.ChatResponse) (*Agent, *sql.DB) {
	t.Helper()

	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)

	sessionStore, err := NewSessionStore(db)
	require.NoError(t, err)

	memoryManager, err := tools.NewMemoryManager(db)
	require.NoError(t, err)

	tempDir := t.TempDir()
	soulPath := filepath.Join(tempDir, "SOUL.md")
	_ = os.WriteFile(soulPath, []byte("You are Lili."), 0644)
	promptManager := prompt.NewManager(soulPath)

	toolRegistry := tools.NewRegistry()
	toolRegistry.Register(tools.NewCodeRunnerTool(tempDir, 0))

	mockClient := &mockLLMClient{responses: responses}

	agent := NewAgent(
		mockClient,
		toolRegistry,
		promptManager,
		memoryManager,
		sessionStore,
		logger.NewDefault(),
	)

	return agent, db
}

func TestFirstTurnFreezesInspectedFactsUntilSessionReset(t *testing.T) {
	response := &llm.ChatResponse{Choices: []llm.Choice{{Message: llm.Message{Role: llm.RoleAssistant, Content: "ok"}}}}
	ag, db := setupTestAgent(t, []*llm.ChatResponse{response, response, response})
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx := context.Background()
	const session = "test-chat"
	require.NoError(t, ag.sessionStore.SetSessionTitle(ctx, session, "Test"))
	item, err := ag.memoryManager.SaveNew(ctx, "Before inspection")
	require.NoError(t, err)
	require.NoError(t, ag.memoryManager.SetPinned(ctx, item.ID, true))
	require.NoError(t, ag.memoryManager.Save(ctx, "Banana harvest date"))
	inspect, err := ag.InspectSessionPrompt(ctx, session, "banana")
	require.NoError(t, err)
	require.Contains(t, inspect.RawMessages[0].Content, item.Content)
	require.NotContains(t, inspect.RawMessages[0].Content, "Banana harvest date")
	require.NoError(t, ag.memoryManager.Update(ctx, item.ID, "First turn fact"))
	_, err = ag.Process(ctx, session, "banana")
	require.NoError(t, err)
	require.NoError(t, ag.memoryManager.Update(ctx, item.ID, "After reset"))
	_, err = ag.Process(ctx, session, "follow-up")
	require.NoError(t, err)
	inspect, err = ag.InspectSessionPrompt(ctx, session, "banana")
	require.NoError(t, err)
	require.Contains(t, inspect.RawMessages[0].Content, "First turn fact")
	require.NoError(t, ag.sessionStore.ClearSession(ctx, session))
	_, err = ag.Process(ctx, session, "banana")
	require.NoError(t, err)
	client := ag.llmClient.(*mockLLMClient)
	client.mu.Lock()
	requests := append([]llm.ChatRequest(nil), client.requests...)
	client.mu.Unlock()
	require.Len(t, requests, 3)
	require.Contains(t, requests[0].Messages[0].Content, "First turn fact")
	require.Equal(t, requests[0].Messages[0], requests[1].Messages[0])
	require.NotContains(t, requests[0].Messages[0].Content, "Banana harvest date")
	require.Contains(t, requests[2].Messages[0].Content, "After reset")
	require.NoError(t, ag.sessionStore.DeleteSession(ctx, session))
	facts, err := ag.memoryManager.FrozenSessionFacts(ctx, session)
	require.NoError(t, err)
	require.Nil(t, facts)
}

func TestSecondTurnPreservesModelPrefix(t *testing.T) {
	response := &llm.ChatResponse{Choices: []llm.Choice{{Message: llm.Message{Role: llm.RoleAssistant, Content: "ok"}}}}
	ag, db := setupTestAgent(t, []*llm.ChatResponse{response, response})
	defer db.Close()
	db.SetMaxOpenConns(1)
	_, err := settings.NewStore(db, nil)
	require.NoError(t, err)
	ag.promptManager, err = prompt.NewDatabaseManager(db, "")
	require.NoError(t, err)
	root := t.TempDir()
	dir := filepath.Join(root, "skills", "گزارش-محلی")
	require.NoError(t, os.MkdirAll(dir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("private guide body"), 0600))
	ag.toolsRegistry.Register(tools.NewFileOpsTool(root))
	ctx := context.Background()
	require.NoError(t, ag.sessionStore.SetSessionTitle(ctx, "tg:-123", "tg:-123"))
	_, err = ag.Process(WithSessionOrigin(ctx, "Telegram (supergroup, chat_id=-123, topic_id=7)"), "tg:-123", "first")
	require.NoError(t, err)
	_, err = ag.Process(ctx, "tg:-123", "second")
	require.NoError(t, err)
	requests := ag.llmClient.(*mockLLMClient).requests
	require.Len(t, requests, 2)
	first := requests[0].Messages
	require.Equal(t, first, requests[1].Messages[:len(first)])
	require.Contains(t, first[0].Content, "Session origin: Telegram (supergroup, chat_id=-123, topic_id=7)")
	require.NotContains(t, first[1].Content, "skills/گزارش-محلی/SKILL.md")
	require.Contains(t, first[0].Content, "`file_ops` with `search_skills`")
	preview, err := ag.InspectSessionPrompt(ctx, "new-preview", "hello")
	require.NoError(t, err)
	require.NotContains(t, preview.RawMessages[len(preview.RawMessages)-1].Content, "Workspace guides")
	require.NotContains(t, first[1].Content, "private guide body")
	history, err := ag.sessionStore.GetHistory(ctx, "tg:-123", 20)
	require.NoError(t, err)
	require.Equal(t, "first", history[0].Content)
}

func TestModelHistoryOmitsStoredWorkspaceGuideLists(t *testing.T) {
	ag, db := setupTestAgent(t, nil)
	defer db.Close()
	ctx := t.Context()
	for _, marker := range []string{
		"[Workspace guides: read the matching guide with file_ops.]",
		"[Available workspace guides: read a matching guide with file_ops before acting.]",
	} {
		t.Run(marker, func(t *testing.T) {
			const timestamp = "[۲۰:۱۲] "
			const voiceStatus = "[Current voice transcribed successfully]\n"
			const userText = "My file is skills/actual-user-text/SKILL.md."
			require.NoError(t, ag.sessionStore.AddMessage(ctx, marker, llm.Message{
				Role: llm.RoleUser, Content: userText,
				ModelPrefix: timestamp + marker + "\nskills/old/SKILL.md\nskills/other/SKILL.md\n" + voiceStatus,
			}))
			history, err := ag.sessionStore.GetModelHistory(ctx, marker, 10)
			require.NoError(t, err)
			require.Len(t, history, 1)
			require.Equal(t, timestamp+voiceStatus+userText, history[0].Content)
		})
	}
}

func TestAgent_DirectAnswer(t *testing.T) {
	responses := []*llm.ChatResponse{
		{
			Choices: []llm.Choice{
				{
					Message: llm.Message{
						Role:    llm.RoleAssistant,
						Content: "Hello! I am Lili.",
					},
					FinishReason: "stop",
				},
			},
			Usage: llm.Usage{TotalTokens: 25},
		},
	}

	agent, db := setupTestAgent(t, responses)
	defer db.Close()

	resp, err := agent.Process(context.Background(), "session-1", "Hi")
	require.NoError(t, err)
	assert.Equal(t, "Hello! I am Lili.", resp.Content)
	assert.Equal(t, 25, resp.Usage.TotalTokens)
}

func TestTurnKeepsIterationLimitWhenSettingsChange(t *testing.T) {
	responses := []*llm.ChatResponse{
		{Choices: []llm.Choice{{Message: llm.Message{
			Role: llm.RoleAssistant,
			ToolCalls: []llm.ToolCall{{
				ID: "call-1", Type: "function",
				Function: llm.ToolCallFunction{Name: "example_tool", Arguments: "{}"},
			}},
		}}}},
		{Choices: []llm.Choice{{Message: llm.Message{Role: llm.RoleAssistant, Content: "Finished the turn."}}}},
	}
	ag, db := setupTestAgent(t, responses)
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx := context.Background()
	require.NoError(t, ag.sessionStore.SetSessionTitle(ctx, "chat", "Test chat"))
	ag.UpdateConfig(AgentConfig{MaxIterations: 2})

	response, err := ag.ProcessStream(ctx, "chat", "Please check", func(event AgentEvent) error {
		if event.Type == EventToolCall {
			ag.UpdateConfig(AgentConfig{MaxIterations: 1})
		}
		return nil
	})

	require.NoError(t, err)
	require.Equal(t, "Finished the turn.", response.Content)
	require.Equal(t, 1, ag.GetConfig().MaxIterations)
}

func TestUnlimitedTurnContinuesForManyIterations(t *testing.T) {
	responses := make([]*llm.ChatResponse, 102)
	for i := 0; i < len(responses)-1; i++ {
		responses[i] = &llm.ChatResponse{Choices: []llm.Choice{{Message: llm.Message{
			Role: llm.RoleAssistant,
			ToolCalls: []llm.ToolCall{{
				ID: strconv.Itoa(i + 1), Type: "function",
				Function: llm.ToolCallFunction{Name: "example_tool", Arguments: "{}"},
			}},
		}}}}
	}
	responses[len(responses)-1] = &llm.ChatResponse{Choices: []llm.Choice{{Message: llm.Message{Role: llm.RoleAssistant, Content: "Finished all steps."}}}}
	ag, db := setupTestAgent(t, responses)
	defer db.Close()
	ctx := t.Context()
	require.NoError(t, ag.sessionStore.SetSessionTitle(ctx, "chat", "Unlimited turn"))
	ag.UpdateConfig(AgentConfig{MaxIterations: UnlimitedIterations})
	response, err := ag.Process(ctx, "chat", "Complete the work")
	require.NoError(t, err)
	require.Equal(t, "Finished all steps.", response.Content)
	require.Len(t, response.ToolCalls, 101)
}

func TestScheduledTurnUsesSchedulerDeadlinesInsteadOfChatIterationLimit(t *testing.T) {
	toolReply := &llm.ChatResponse{Choices: []llm.Choice{{Message: llm.Message{
		Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "test-call", Type: "function", Function: llm.ToolCallFunction{Name: "example_tool", Arguments: "{}"}}},
	}}}}
	complete := &llm.ChatResponse{Choices: []llm.Choice{{Message: llm.Message{Role: llm.RoleAssistant, Content: "Finished."}}}}
	ag, db := setupTestAgent(t, []*llm.ChatResponse{toolReply, complete})
	defer db.Close()
	ag.UpdateConfig(AgentConfig{MaxIterations: 1})
	response, err := ag.ProcessScheduledTask(t.Context(), "chat", "Complete scheduled work")
	require.NoError(t, err)
	require.Equal(t, "Finished.", response.Content)
	require.Equal(t, 1, ag.GetConfig().MaxIterations)
}

func TestAgent_ToolExecutionLoop(t *testing.T) {
	// First response calls tool, second response gives answer
	toolCallArgs, _ := json.Marshal(map[string]any{
		"language": "python",
		"code":     "print(10 * 5)",
	})

	responses := []*llm.ChatResponse{
		// Step 1: Model requests tool call
		{
			Choices: []llm.Choice{
				{
					Message: llm.Message{
						Role: llm.RoleAssistant,
						ToolCalls: []llm.ToolCall{
							{
								ID:   "call-1",
								Type: "function",
								Function: llm.ToolCallFunction{
									Name:      "run_code",
									Arguments: string(toolCallArgs),
								},
							},
						},
					},
					FinishReason: "tool_calls",
				},
			},
			Usage: llm.Usage{TotalTokens: 30},
		},
		// Step 2: Model finishes with answer based on tool output
		{
			Choices: []llm.Choice{
				{
					Message: llm.Message{
						Role:    llm.RoleAssistant,
						Content: "The answer is 50.",
					},
					FinishReason: "stop",
				},
			},
			Usage: llm.Usage{TotalTokens: 20},
		},
	}

	agent, db := setupTestAgent(t, responses)
	defer db.Close()

	var events []AgentEvent
	resp, err := agent.ProcessStream(context.Background(), "session-calc", "Calculate 10 * 5", func(ev AgentEvent) error {
		events = append(events, ev)
		return nil
	})

	require.NoError(t, err)
	assert.Equal(t, "The answer is 50.", resp.Content)
	assert.Equal(t, 50, resp.Usage.TotalTokens)

	// Verify events occurred in order: ToolCall -> ToolResult -> Done
	var hasToolCall, hasToolResult, hasDone bool
	for _, ev := range events {
		if ev.Type == EventToolCall {
			hasToolCall = true
			assert.Equal(t, "run_code", ev.ToolName)
		}
		if ev.Type == EventToolResult {
			hasToolResult = true
			assert.Contains(t, ev.ToolResult, "50")
		}
		if ev.Type == EventDone {
			hasDone = true
		}
	}
	assert.True(t, hasToolCall)
	assert.True(t, hasToolResult)
	assert.True(t, hasDone)
}

func TestLearnPreservesFactsWhenModelRequestsDeletion(t *testing.T) {
	ag, db := setupTestAgent(t, []*llm.ChatResponse{{
		Choices: []llm.Choice{{Message: llm.Message{Content: "[DELETE: coffee]\n- The user drinks tea."}}},
	}})
	defer db.Close()
	ctx := context.Background()
	require.NoError(t, ag.memoryManager.Save(ctx, "The user drinks coffee."))
	require.NoError(t, ag.sessionStore.AddMessage(ctx, "test", llm.Message{Role: llm.RoleUser, Content: "I drink tea now."}))
	saved, _, err := ag.LearnFromSession(ctx, "test", "", "en")
	require.NoError(t, err)
	require.Len(t, saved, 1)
	results, err := ag.memoryManager.Search(ctx, "coffee")
	require.NoError(t, err)
	require.Len(t, results, 1)
}

func TestCompressSessionPreservesTranscript(t *testing.T) {
	ag, db := setupTestAgent(t, []*llm.ChatResponse{{
		Choices: []llm.Choice{{Message: llm.Message{Content: "Earlier deployment decisions."}}},
	}})
	defer db.Close()
	ctx := context.Background()
	for _, topic := range []string{"first", "second", "third"} {
		require.NoError(t, ag.sessionStore.AddMessage(ctx, "test", llm.Message{Role: llm.RoleUser, Content: topic}))
		require.NoError(t, ag.sessionStore.AddMessage(ctx, "test", llm.Message{Role: llm.RoleAssistant, Content: topic + " answer"}))
	}
	_, err := ag.CompressSession(ctx, "test")
	require.NoError(t, err)
	history, err := ag.sessionStore.GetHistory(ctx, "test", 20)
	require.NoError(t, err)
	require.Len(t, history, 6)
	require.Equal(t, "first", history[0].Content)
	modelHistory, err := ag.sessionStore.GetModelHistory(ctx, "test", 20)
	require.NoError(t, err)
	require.Len(t, modelHistory, 5)
	require.Equal(t, llm.RoleSystem, modelHistory[0].Role)
	require.Contains(t, modelHistory[0].Content, "Earlier deployment decisions.")
	require.Equal(t, "second", modelHistory[1].Content)

	// A message budget that lands on an assistant reply keeps its user message.
	modelHistory, err = ag.sessionStore.GetModelHistory(ctx, "test", 1)
	require.NoError(t, err)
	require.Len(t, modelHistory, 3)
	require.Equal(t, "third", modelHistory[1].Content)

	// The same prefix is not summarized a second time.
	summary, err := ag.CompressSession(ctx, "test")
	require.NoError(t, err)
	require.Empty(t, summary)

	// If the provider fails, the previous summary and active messages survive.
	require.NoError(t, ag.sessionStore.AddMessage(ctx, "test", llm.Message{Role: llm.RoleUser, Content: "fourth"}))
	before, err := ag.sessionStore.GetModelHistory(ctx, "test", 20)
	require.NoError(t, err)
	_, err = ag.CompressSession(ctx, "test")
	require.ErrorContains(t, err, "no mock response")
	after, err := ag.sessionStore.GetModelHistory(ctx, "test", 20)
	require.NoError(t, err)
	require.Equal(t, before, after)
	history, err = ag.sessionStore.GetHistory(ctx, "test", 20)
	require.NoError(t, err)
	require.Len(t, history, 7)

}

func TestCompactionRetriesUnusableSummary(t *testing.T) {
	for _, tc := range []struct{ name, second string }{{"recovery", "Summary"}, {"still empty", " "}} {
		t.Run(tc.name, func(t *testing.T) {
			ag, db := setupTestAgent(t, []*llm.ChatResponse{{Choices: []llm.Choice{{Message: llm.Message{Content: " "}}}}, {Choices: []llm.Choice{{Message: llm.Message{Content: tc.second}}}}})
			defer db.Close()
			for _, text := range []string{"first", "second", "third"} {
				require.NoError(t, ag.sessionStore.AddMessage(t.Context(), "s", llm.Message{Role: llm.RoleUser, Content: text}))
			}
			summary, err := ag.CompressSession(t.Context(), "s")
			if strings.TrimSpace(tc.second) == "" {
				require.Error(t, err)
				require.Empty(t, summary)
			} else {
				require.NoError(t, err)
				require.Equal(t, tc.second, summary)
			}
			require.Equal(t, 2, ag.llmClient.(*mockLLMClient).callCount)
			history, err := ag.sessionStore.GetHistory(t.Context(), "s", 10)
			require.NoError(t, err)
			require.Len(t, history, 3)
		})
	}
}

func TestAutomaticCompactionAfterThreshold(t *testing.T) {
	ag, db := setupTestAgent(t, []*llm.ChatResponse{{Choices: []llm.Choice{{Message: llm.Message{Content: "Earlier decisions"}}}}})
	defer db.Close()
	ctx := context.Background()
	const id = "auto-compact"
	db.SetMaxOpenConns(1)
	for _, topic := range []string{"first", "second", "third"} {
		require.NoError(t, ag.sessionStore.AddMessage(ctx, id, llm.Message{Role: llm.RoleUser, Content: topic}))
		require.NoError(t, ag.sessionStore.AddMessage(ctx, id, llm.Message{Role: llm.RoleAssistant, Content: topic + " answer"}))
	}
	require.NoError(t, ag.sessionStore.SetSessionTitle(ctx, id, id))
	cfg := ag.GetConfig()
	cfg.AutoCompressTokens = 1
	ag.UpdateConfig(cfg)
	ag.refreshSessionMetadata(id)
	require.Eventually(t, func() bool {
		messages, err := ag.sessionStore.GetModelHistory(ctx, id, 20)
		return err == nil && len(messages) == 5 && strings.Contains(messages[0].Content, "Earlier decisions")
	}, 3*time.Second, 10*time.Millisecond)
}

func TestCompactionRejectsStaleSnapshot(t *testing.T) {
	ag, db := setupTestAgent(t, nil)
	defer db.Close()
	ctx := context.Background()
	const sessionID = "snapshot"
	for _, content := range []string{"one", "two", "three"} {
		require.NoError(t, ag.sessionStore.AddMessage(ctx, sessionID, llm.Message{Role: llm.RoleUser, Content: content}))
	}
	first, err := ag.sessionStore.snapshotForCompaction(ctx, sessionID)
	require.NoError(t, err)
	require.NotEmpty(t, first.throughID)
	saved, err := ag.sessionStore.saveCompaction(ctx, sessionID, first, "first summary", "")
	require.NoError(t, err)
	require.True(t, saved)
	saved, err = ag.sessionStore.saveCompaction(ctx, sessionID, first, "stale summary", "")
	require.NoError(t, err)
	require.False(t, saved)

	require.NoError(t, ag.sessionStore.ClearSession(ctx, sessionID))
	saved, err = ag.sessionStore.saveCompaction(ctx, sessionID, first, "cleared summary", "")
	require.NoError(t, err)
	require.False(t, saved)
}

func TestModelHistoryCompletesInterruptedToolExchange(t *testing.T) {
	ag, db := setupTestAgent(t, nil)
	defer db.Close()
	ctx := context.Background()
	const session = "interrupted"
	for _, msg := range []llm.Message{
		{Role: llm.RoleUser, Content: "Run both"},
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "first"}, {ID: "second"}}},
		{Role: llm.RoleTool, ToolCallID: "first", Content: "completed"},
		{Role: llm.RoleAssistant, Content: "Stopped"},
	} {
		require.NoError(t, ag.sessionStore.AddMessage(ctx, session, msg))
	}
	history, err := ag.sessionStore.GetModelHistory(ctx, session, 20)
	require.NoError(t, err)
	require.Len(t, history, 5)
	require.Equal(t, "completed", history[2].Content)
	require.Equal(t, "second", history[3].ToolCallID)
	require.Contains(t, history[3].Content, "No tool result")
	raw, err := ag.sessionStore.GetHistory(ctx, session, 20)
	require.NoError(t, err)
	require.Len(t, raw, 4)
}

func TestModelHistoryKeepsLegacySummaryWithShortHistoryBudget(t *testing.T) {
	ag, db := setupTestAgent(t, nil)
	defer db.Close()
	ctx := context.Background()
	for _, message := range []llm.Message{
		{Role: llm.RoleUser, Content: "Recent question"},
		{Role: llm.RoleAssistant, Content: "Recent answer"},
		{Role: llm.RoleSystem, Content: "[Conversation Context Summary]: Previous decisions."},
	} {
		require.NoError(t, ag.sessionStore.AddMessage(ctx, "legacy", message))
	}
	history, err := ag.sessionStore.GetModelHistory(ctx, "legacy", 1)
	require.NoError(t, err)
	require.Len(t, history, 3)
	require.Contains(t, history[0].Content, "Previous decisions.")
	require.Equal(t, "Recent question", history[1].Content)
}

func TestProcessScheduledTaskKeepsSyntheticInputOutOfHistory(t *testing.T) {
	responses := []*llm.ChatResponse{
		{Choices: []llm.Choice{{Message: llm.Message{
			Role: llm.RoleAssistant,
			ToolCalls: []llm.ToolCall{{
				ID:   "scheduled-tool",
				Type: "function",
				Function: llm.ToolCallFunction{
					Name:      "run_code",
					Arguments: `{"language":"python","code":"print(42)"}`,
				},
			}},
		}}}},
		{Choices: []llm.Choice{{Message: llm.Message{
			Role: llm.RoleAssistant, Content: "The result is 42.",
		}}}},
	}
	ag, db := setupTestAgent(t, responses)
	defer db.Close()

	ctx := context.Background()
	require.NoError(t, ag.GetSessionStore().AddMessage(ctx, "web-test", llm.Message{
		Role: llm.RoleUser, Content: "Real earlier message",
	}))
	resp, err := ag.ProcessScheduledTask(ctx, "web-test", "Internal scheduled instruction")
	require.NoError(t, err)
	require.Equal(t, "The result is 42.", resp.Content)
	require.Len(t, resp.ToolCalls, 1)
	require.Contains(t, resp.ToolCalls[0].Result, "42")

	history, err := ag.GetSessionStore().GetHistory(ctx, "web-test", 10)
	require.NoError(t, err)
	require.Len(t, history, 1)
	require.Equal(t, "Real earlier message", history[0].Content)
}

func TestModelHistoryIncludesAssistantReminderBeforeFirstUser(t *testing.T) {
	ag, db := setupTestAgent(t, nil)
	defer db.Close()
	ctx := context.Background()
	store := ag.GetSessionStore()
	require.NoError(t, store.AddMessage(ctx, "web-default", llm.Message{
		Role: llm.RoleAssistant, Content: "⏰ Call Mina",
	}))

	history, err := store.GetModelHistory(ctx, "web-default", 10)
	require.NoError(t, err)
	require.Len(t, history, 1)
	require.Equal(t, llm.RoleAssistant, history[0].Role)
	require.Equal(t, "⏰ Call Mina", history[0].Content)
}

func TestSteerKeepsInputWhenCanceledBeforeTurnStarts(t *testing.T) {
	ag, db := setupTestAgent(t, nil)
	defer db.Close()
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(ErrSteered)
	_, err := ag.Process(ctx, "steered-before-start", "Original request")
	require.NoError(t, err)
	history, err := ag.GetSessionStore().GetHistory(context.Background(), "steered-before-start", 10)
	require.NoError(t, err)
	require.Len(t, history, 2)
	require.Equal(t, "Original request", history[0].Content)
	require.Contains(t, history[1].Content, "follow-up")
}

func TestLearnRejectsOversizedFact(t *testing.T) {
	ag, db := setupTestAgent(t, []*llm.ChatResponse{{Choices: []llm.Choice{{Message: llm.Message{Content: "- One valid fact.\n- 123456789" + strings.Repeat("ژ", 172)}}}}})
	defer db.Close()
	ctx := context.Background()
	require.NoError(t, ag.sessionStore.AddMessage(ctx, "chat", llm.Message{Role: llm.RoleUser, Content: "Remember this preference"}))
	_, _, err := ag.LearnFromSession(ctx, "chat", "", "en")
	require.ErrorIs(t, err, tools.ErrInvalidFact)
	items, err := ag.memoryManager.List(ctx, 10)
	require.NoError(t, err)
	require.Empty(t, items)
}
