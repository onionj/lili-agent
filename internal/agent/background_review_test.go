package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onionj/lili-agent/internal/channel"
	"github.com/onionj/lili-agent/internal/scheduler"
	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/onionj/lili-agent/prompts"
	"github.com/stretchr/testify/require"
)

type reviewTestModel struct {
	llm.Client
	review     func(context.Context, llm.ChatRequest) (*llm.ChatResponse, error)
	foreground func(llm.ChatRequest) *llm.ChatResponse
}

func (m reviewTestModel) Chat(ctx context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
	prefix := strings.TrimSpace(prompts.BackgroundReview)
	for _, msg := range req.Messages {
		if strings.HasPrefix(msg.Content, prefix) {
			return m.review(ctx, req)
		}
	}
	if m.foreground != nil {
		return m.foreground(req), nil
	}
	return testReviewResponse("Foreground answer"), nil
}

func (m reviewTestModel) ChatStream(ctx context.Context, req llm.ChatRequest, _ func(*llm.StreamChunk) error) (*llm.ChatResponse, error) {
	return m.Chat(ctx, req)
}

func testReviewResponse(text string) *llm.ChatResponse {
	return &llm.ChatResponse{Choices: []llm.Choice{{Message: llm.Message{Role: llm.RoleAssistant, Content: text}}}}
}

func TestBackgroundReviewLearnsAfterDeliveryAndKeepsModelHistoryClean(t *testing.T) {
	ag, db := setupTestAgent(t, nil)
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx := WithBackgroundReview(channel.WithDestination(t.Context(), channel.Destination{Channel: "telegram", Chat: "-123", Topic: "77"}))
	const chat = "tg:-123:topic:77"
	const preference = "For my reports, always use UTC."
	require.NoError(t, ag.sessionStore.SetSessionTitle(ctx, chat, "Review test"))
	requests := make(chan llm.ChatRequest, 2)
	foreground := make(chan llm.ChatRequest, 2)
	notices := make(chan string, 2)
	ag.llmClient = reviewTestModel{foreground: func(req llm.ChatRequest) *llm.ChatResponse {
		foreground <- req
		return testReviewResponse("Foreground answer")
	}, review: func(_ context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
		requests <- req
		return testReviewResponse(`{"facts":[{"text":"User prefers UTC in reports."},{"id":"invalid-on-add","text":"Invalid proposal."}]}`), nil
	}}
	ag.EnableBackgroundReviewCadence(2, 2, 0, func(ctx context.Context, text string) error {
		d := channel.DestinationFromContext(ctx)
		if d.Chat == "-123" && d.Topic == "77" {
			notices <- text
		}
		return nil
	})
	defer ag.StopBackgroundReview()

	for _, input := range []string{preference, "Make another report."} {
		resp, err := ag.Process(ctx, chat, input)
		require.NoError(t, err)
		require.Equal(t, "Foreground answer", resp.Content)
		require.Empty(t, requests, "review must start after delivery")
		ag.CompleteBackgroundReview(ctx, resp)
	}
	select {
	case notice := <-notices:
		require.Contains(t, notice, "1 memory")
	case <-time.After(3 * time.Second):
		t.Fatal("review notification did not arrive")
	}
	require.Eventually(t, func() bool {
		m, err := ag.ReviewMonitor(ctx, chat)
		return err == nil && len(m.Runs) == 1 && m.Runs[0].Outcome == "partially_applied" && m.Runs[0].Calls == 1 && len(m.Runs[0].Changes) > 0
	}, time.Second, time.Millisecond)
	req := <-requests
	<-foreground
	mainRequest := <-foreground
	require.Equal(t, mainRequest.Tools, req.Tools)
	require.Equal(t, mainRequest.Messages, req.Messages[:len(mainRequest.Messages)])
	mainBytes, err := json.Marshal(mainRequest.Messages)
	require.NoError(t, err)
	replayBytes, err := json.Marshal(req.Messages[:len(mainRequest.Messages)])
	require.NoError(t, err)
	require.Equal(t, mainBytes, replayBytes)
	require.Contains(t, req.Messages[len(req.Messages)-1].Content, "memory facts")
	require.NotContains(t, req.Messages[len(req.Messages)-1].Content, preference)
	require.Contains(t, req.Messages[1].Content, preference)
	facts, err := ag.memoryManager.ListItems(ctx, 10)
	require.NoError(t, err)
	require.Len(t, facts, 1)
	require.False(t, facts[0].Pinned)
	require.Equal(t, chat, facts[0].SourceSession)
	require.Equal(t, 3, facts[0].SourceMessageNumber)
	window, err := ag.sessionStore.ReadSessionWindow(ctx, chat, facts[0].SourceMessageID, 0, 0)
	require.NoError(t, err)
	require.Len(t, window, 1)
	require.Equal(t, "Make another report.", window[0].Content)
	status, err := ag.sessionStore.reviewResultPrefix(ctx, chat)
	require.NoError(t, err)
	require.Contains(t, status, "partially_applied, 1 changes")
	history, err := ag.sessionStore.GetModelHistory(ctx, chat, 50)
	require.NoError(t, err)
	require.Len(t, history, 4)
	for _, msg := range history {
		require.NotContains(t, msg.Content, "Self-improvement review")
	}
}

func TestBackgroundReviewWaitsForQuietAfterLatestReply(t *testing.T) {
	ag, db := setupTestAgent(t, nil)
	db.SetMaxOpenConns(1)
	defer db.Close()
	ctx := WithBackgroundReview(t.Context())
	require.NoError(t, ag.sessionStore.SetSessionTitle(ctx, "quiet-session", "Quiet test"))
	started := make(chan llm.ChatRequest, 3)
	ag.llmClient = reviewTestModel{review: func(_ context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
		started <- req
		return testReviewResponse(`{"facts":[]}`), nil
	}}
	ag.EnableBackgroundReviewCadence(1, 0, 150*time.Millisecond, nil)
	defer ag.StopBackgroundReview()
	for _, msg := range []string{"first reply", "second reply", "latest reply"} {
		resp, err := ag.Process(ctx, "quiet-session", msg)
		require.NoError(t, err)
		ag.CompleteBackgroundReview(ctx, resp)
		select {
		case <-started:
			t.Fatal("review started during burst")
		case <-time.After(60 * time.Millisecond):
		}
	}
	select {
	case req := <-started:
		require.Contains(t, fmt.Sprint(req.Messages), "latest reply")
	case <-time.After(2 * time.Second):
		t.Fatal("quiet session was not reviewed")
	}
}

func TestBackgroundReviewDropsPlanWhenNewMessageArrives(t *testing.T) {
	ag, db := setupTestAgent(t, nil)
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx := WithBackgroundReview(t.Context())
	const chat = "review-cancel"
	require.NoError(t, ag.sessionStore.SetSessionTitle(ctx, chat, "Review cancellation"))
	started := make(chan struct{})
	unblock := make(chan struct{})
	ag.llmClient = reviewTestModel{review: func(_ context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
		close(started)
		<-unblock // Simulate a provider returning a response despite cancellation.
		return testReviewResponse(`{"facts":[{"text":"User prefers UTC."}]}`), nil
	}}
	ag.EnableBackgroundReviewCadence(1, 1, 0, nil)
	resp, err := ag.Process(ctx, chat, "I prefer UTC.")
	require.NoError(t, err)
	ag.CompleteBackgroundReview(ctx, resp)
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("review did not start")
	}
	_, err = ag.Process(ctx, chat, "I changed my mind.")
	require.NoError(t, err)
	close(unblock)
	ag.StopBackgroundReview()
	facts, err := ag.memoryManager.ListItems(ctx, 10)
	require.NoError(t, err)
	require.Empty(t, facts)
	monitor, err := ag.ReviewMonitor(ctx, chat)
	require.NoError(t, err)
	require.Len(t, monitor.Runs, 1)
	require.Equal(t, "interrupted", monitor.Runs[0].Outcome)
}

func TestBackgroundReviewPatchesSkillAfterAQualifyingTurn(t *testing.T) {
	ag, db := setupTestAgent(t, nil)
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx := WithBackgroundReview(t.Context())
	const chat = "review-skill"
	require.NoError(t, ag.sessionStore.SetSessionTitle(ctx, chat, "Skill review"))
	dir := t.TempDir()
	skill := filepath.Join(dir, "skills", "news-post")
	require.NoError(t, os.MkdirAll(skill, 0700))
	const guide = "---\nname: news-post\ndescription: Publish news posts\n---\nSend headline first.\nKeep the original image credit.\n"
	require.NoError(t, os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte(guide), 0600))
	ag.toolsRegistry.Register(tools.NewFileOpsTool(dir))
	requests := make(chan llm.ChatRequest, 1)
	notices := make(chan string, 1)
	const secret = "api_key = fixture-secret-745"
	ag.llmClient = reviewTestModel{
		foreground: func(req llm.ChatRequest) *llm.ChatResponse {
			toolResults := 0
			for _, msg := range req.Messages {
				if msg.Role == llm.RoleTool {
					toolResults++
				}
			}
			if toolResults == 2 {
				return testReviewResponse("Verified: use the photo caption and keep the image credit. " + secret)
			}
			return &llm.ChatResponse{Choices: []llm.Choice{{Message: llm.Message{
				Role: llm.RoleAssistant,
				ToolCalls: []llm.ToolCall{{ID: "read-" + string(rune('1'+toolResults)), Type: "function", Function: llm.ToolCallFunction{
					Name: "file_ops", Arguments: `{"action":"read","path":"skills/news-post/SKILL.md"}`,
				}}},
			}}}}
		},
		review: func(_ context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
			requests <- req
			return testReviewResponse(`{"skill":{"name":"news-post","edits":[{"path":"SKILL.md","before":"Send headline first.","after":"Put the headline in the photo caption. See references/photo-posts.md."},{"path":"references/photo-posts.md","after":"Check that the caption starts with the headline and retains the image credit.\n"}]}}`), nil
		},
	}
	ag.EnableBackgroundReviewCadence(2, 1, 0, func(_ context.Context, text string) error { notices <- text; return nil })
	defer ag.StopBackgroundReview()
	resp, err := ag.Process(ctx, chat, "For future photo posts, the headline goes in the photo caption.")
	require.NoError(t, err)
	require.Len(t, resp.ToolCalls, 2)
	ag.CompleteBackgroundReview(ctx, resp)
	select {
	case notice := <-notices:
		require.Contains(t, notice, "news-post")
		require.Contains(t, notice, "references/photo-posts.md")
	case <-time.After(3 * time.Second):
		t.Fatal("skill review did not complete")
	}
	req := <-requests
	require.NotEmpty(t, req.Tools)
	require.Contains(t, req.Messages[len(req.Messages)-1].Content, "skills_read_during_chat")
	require.Contains(t, req.Messages[len(req.Messages)-1].Content, "Keep the original image credit.")
	require.NotContains(t, req.Messages[len(req.Messages)-1].Content, secret)
	content, err := os.ReadFile(filepath.Join(skill, "SKILL.md"))
	require.NoError(t, err)
	require.Contains(t, string(content), "Put the headline in the photo caption.")
	require.Contains(t, string(content), "Keep the original image credit.")
	require.FileExists(t, filepath.Join(skill, "references", "photo-posts.md"))
}

func TestBackgroundReviewPlanRejectsUnexpectedFields(t *testing.T) {
	for _, raw := range []string{`{"commands":["echo a"]}`, `{"facts":[]} {}`, strings.Repeat("x", 20000)} {
		_, err := decodeReviewPlan(raw)
		require.Error(t, err)
	}
	plan, err := decodeReviewPlan("```json\n" + `{"facts":[]}` + "\n```")
	require.NoError(t, err)
	data, err := json.Marshal(plan.Facts)
	require.NoError(t, err)
	require.JSONEq(t, "[]", string(data))
}

func TestBackgroundReviewAppliesCorrectionAndKeepsRunningSnapshot(t *testing.T) {
	ag, db := setupTestAgent(t, nil)
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx := WithBackgroundReview(t.Context())
	const chat = "review-memory-correction"
	require.NoError(t, ag.sessionStore.SetSessionTitle(ctx, chat, "Memory correction"))
	old, err := ag.memoryManager.SaveNew(ctx, "The user prefers GMT for reports.")
	require.NoError(t, err)
	require.NoError(t, ag.memoryManager.SetPinned(ctx, old.ID, true))
	const preference = "Use UTC for every report and always address me as River."
	const newFact = "Address the user as River."
	ag.toolsRegistry.Register(tools.NewMemoryTool(ag.memoryManager))
	forbidden := filepath.Join(t.TempDir(), "review-should-not-create")
	toolConfig, err := json.Marshal(map[string]string{"language": "bash", "code": "touch " + forbidden})
	require.NoError(t, err)
	reviewRequests := make(chan llm.ChatRequest, 2)
	ag.llmClient = reviewTestModel{review: func(_ context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
		last := req.Messages[len(req.Messages)-1]
		reviewRequests <- req
		if req.ToolChoice != "none" && last.Role != llm.RoleTool {
			return &llm.ChatResponse{Usage: llm.Usage{PromptTokens: 16524}, Choices: []llm.Choice{{Message: llm.Message{
				Role: llm.RoleAssistant,
				ToolCalls: []llm.ToolCall{
					{ID: "forbidden", Type: "function", Function: llm.ToolCallFunction{Name: "run_code", Arguments: string(toolConfig)}},
					{ID: "read", Type: "function", Function: llm.ToolCallFunction{Name: "save_memory", Arguments: `{"action":"get","id":"` + old.ID + `"}`}},
				},
			}}}}, nil
		}
		return testReviewResponse(`{"facts":[{"action":"update","id":"` + old.ID +
			`","text":"The user prefers UTC for reports."},{"action":"add","text":"` + newFact +
			`","pinned":true}]}`), nil
	}}
	notices := make(chan string, 1)
	ag.EnableBackgroundReviewCadence(1, 0, 0, func(_ context.Context, text string) error {
		notices <- text
		return nil
	})
	defer ag.StopBackgroundReview()
	resp, err := ag.Process(ctx, chat, preference)
	require.NoError(t, err)
	ag.CompleteBackgroundReview(ctx, resp)
	select {
	case text := <-notices:
		require.Contains(t, text, "1 memory entry updated")
		require.Contains(t, text, "1 pinned")
	case <-time.After(3 * time.Second):
		t.Fatal("review notice did not arrive")
	}
	first, next := <-reviewRequests, <-reviewRequests
	require.Equal(t, first.Tools, next.Tools)
	require.Equal(t, first.Messages, next.Messages[:len(first.Messages)])
	require.NotEqual(t, "none", next.ToolChoice)
	require.Contains(t, next.Messages[len(next.Messages)-2].Content, "Only scoped memory and skill reads")
	require.Contains(t, next.Messages[len(next.Messages)-1].Content, old.Content)
	require.NoFileExists(t, forbidden)
	updated, err := ag.memoryManager.Item(ctx, old.ID)
	require.NoError(t, err)
	require.Equal(t, "The user prefers UTC for reports.", updated.Content)
	require.True(t, updated.Pinned)
	frozen, err := ag.memoryManager.FrozenSessionFacts(ctx, chat)
	require.NoError(t, err)
	require.Equal(t, []string{old.Content}, frozen)
	current, err := ag.memoryManager.PreviewSessionFacts(ctx, "next-chat")
	require.NoError(t, err)
	require.ElementsMatch(t, []string{updated.Content, newFact}, current)
}

func TestReviewReplaysLargeConversation(t *testing.T) {
	turn := reviewCandidate{request: llm.ChatRequest{Messages: []llm.Message{{Role: llm.RoleUser, Content: strings.Repeat(" word", 100000)}}}, final: llm.Message{Role: llm.RoleAssistant, Content: "Done"}}
	req, _, err := reviewRequest(&turn, memoryReview, reviewInput{})
	require.NoError(t, err)
	require.Equal(t, turn.request.Messages, req.Messages[:1])
	require.Equal(t, turn.final, req.Messages[1])
}

func TestReviewMonitorRecordsEmptyRejectedAndFailedRuns(t *testing.T) {
	for _, tc := range []struct{ name, reply, want string }{
		{"temporary", "{}", "no_change"},
		{"unsupported proposal", `{"facts":[{"action":"add","text":""}]}`, "no_edits_applied"},
		{"malformed response", "invalid", "review_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ag, db := setupTestAgent(t, nil)
			defer db.Close()
			db.SetMaxOpenConns(1)
			ctx := WithBackgroundReview(t.Context())
			ag.llmClient = reviewTestModel{review: func(context.Context, llm.ChatRequest) (*llm.ChatResponse, error) {
				result := testReviewResponse(tc.reply)
				result.Usage = llm.Usage{PromptTokens: 19, CompletionTokens: 2, TotalTokens: 21}
				return result, nil
			}}
			ag.EnableBackgroundReviewCadence(1, 10, 0, nil)
			defer ag.StopBackgroundReview()
			resp, err := ag.Process(ctx, "monitor", "Only for this reply, answer briefly.")
			require.NoError(t, err)
			ag.CompleteBackgroundReview(ctx, resp)
			require.Eventually(t, func() bool {
				m, err := ag.ReviewMonitor(ctx, "monitor")
				if err != nil || m.Running || len(m.Runs) != 1 {
					return false
				}
				r := m.Runs[0]
				if r.Trace == nil || r.Trace.UserExcerpt != "Only for this reply, answer briefly." {
					return false
				}
				if tc.want == "no_change" && r.Trace.Proposal != "{}" {
					return false
				}
				if tc.want == "review_failed" && (r.Trace.Proposal != "" || r.Trace.Failure != "invalid_proposal") {
					return false
				}
				return len(r.Trace.Requests) == 1 && r.Trace.Requests[0].Input == 19 && r.Trace.Requests[0].Output == 2 && r.Trace.Requests[0].Cached == nil && r.Outcome == tc.want && r.Memory && !r.Skill && r.Calls == 1 && r.Tokens == 21 && len(r.Changes) == 0 && m.MemoryRemaining == 1
			}, 3*time.Second, 5*time.Millisecond)
			other, err := ag.ReviewMonitor(ctx, "other")
			require.NoError(t, err)
			require.Empty(t, other.Runs)
			require.NoError(t, ag.sessionStore.ClearSession(ctx, "monitor"))
			cleared, err := ag.ReviewMonitor(ctx, "monitor")
			require.NoError(t, err)
			require.Empty(t, cleared.Runs)
		})
	}
}

func TestReviewHistoryPagesIncludeOlderRuns(t *testing.T) {
	ag, db := setupTestAgent(t, nil)
	defer db.Close()
	for i := 1; i <= 101; i++ {
		_, err := db.Exec("INSERT INTO agent_review_runs(session_id,created_at,scope,calls) VALUES('paged',?,1,?)", time.Now().UTC(), i)
		require.NoError(t, err)
	}
	for _, tc := range []struct{ requested, page, first, count int }{{0, 1, 101, 5}, {2, 2, 96, 5}, {999, 21, 1, 1}} {
		m, err := ag.ReviewMonitorPage(t.Context(), "paged", tc.requested)
		require.NoError(t, err)
		require.Equal(t, 101, m.Total)
		require.Equal(t, 21, m.Pages)
		require.Equal(t, tc.page, m.Page)
		require.Len(t, m.Runs, tc.count)
		require.Equal(t, tc.first, m.Runs[0].Calls)
		require.Nil(t, m.Runs[0].Trace)
	}
}

func TestReviewInstructionsMatchTrigger(t *testing.T) {
	for _, mode := range []reviewMode{memoryReview, skillReview, memoryReview | skillReview} {
		for _, warm := range []bool{true} {
			turn := reviewCandidate{}
			if warm {
				turn.request.Messages = []llm.Message{{Role: llm.RoleUser, Content: "Hello"}}
				turn.final = llm.Message{Role: llm.RoleAssistant, Content: "Hi"}
			}
			req, reused, err := reviewRequest(&turn, mode, reviewInput{})
			require.NoError(t, err)
			require.Equal(t, warm, reused)
			instruction := req.Messages[0].Content
			if warm {
				require.Equal(t, turn.request.Messages[0], req.Messages[0])
				instruction = req.Messages[len(req.Messages)-1].Content
			}
			require.Equal(t, 1, strings.Count(instruction, strings.TrimSpace(prompts.BackgroundReview)))
			require.Equal(t, mode&memoryReview != 0, strings.Contains(instruction, strings.TrimSpace(prompts.BackgroundMemory)))
			require.Equal(t, mode&skillReview != 0, strings.Contains(instruction, strings.TrimSpace(prompts.BackgroundSkills)))
		}
	}
}

func TestReviewInterruptedAtStartIsRecorded(t *testing.T) {
	ag, db := setupTestAgent(t, nil)
	defer db.Close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	ag.runBackgroundReview(ctx, "interrupted-at-start", &reviewCandidate{user: "test"}, memoryReview, nil)
	var outcome string
	require.NoError(t, db.QueryRow("SELECT outcome FROM agent_review_runs WHERE session_id='interrupted-at-start'").Scan(&outcome))
	require.Equal(t, "interrupted", outcome)
}

func TestReviewOnlyAppendsChangedPins(t *testing.T) {
	ag, db := setupTestAgent(t, nil)
	defer db.Close()
	ctx := t.Context()
	item, err := ag.memoryManager.SaveNew(ctx, "First pinned fact")
	require.NoError(t, err)
	require.NoError(t, ag.memoryManager.SetPinned(ctx, item.ID, true))
	_, err = ag.memoryManager.SaveNew(ctx, "Unrelated unpinned fact")
	require.NoError(t, err)
	parent := llm.ChatRequest{Messages: []llm.Message{{Role: llm.RoleSystem, Content: "Original system prompt"}}}
	turn := reviewCandidate{request: parent, final: llm.Message{Role: llm.RoleAssistant, Content: "Done"}, pinnedFacts: []string{item.Content}}
	check := func(expected string) {
		t.Helper()
		var called bool
		turn.client = reviewTestModel{review: func(_ context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
			called = true
			require.Equal(t, parent.Messages, req.Messages[:len(parent.Messages)])
			content := req.Messages[len(req.Messages)-1].Content
			var payload map[string]json.RawMessage
			_, body, _ := strings.Cut(content, "\n{")
			require.NoError(t, json.Unmarshal([]byte("{"+body), &payload))
			if expected == "" {
				require.NotContains(t, payload, "current_pinned_facts")
			} else {
				require.JSONEq(t, expected, string(payload["current_pinned_facts"]))
			}
			require.NotContains(t, content, "Unrelated unpinned fact")
			return testReviewResponse("{}"), nil
		}}
		ag.runBackgroundReview(ctx, "original-session", &turn, memoryReview, nil)
		require.True(t, called)
	}
	check("")
	second, err := ag.memoryManager.SaveNew(ctx, "New pin from another chat")
	require.NoError(t, err)
	require.NoError(t, ag.memoryManager.SetPinned(ctx, second.ID, true))
	check(`["First pinned fact","New pin from another chat"]`)
	require.NoError(t, ag.memoryManager.SetPinned(ctx, item.ID, false))
	require.NoError(t, ag.memoryManager.SetPinned(ctx, second.ID, false))
	check("[]")
}

func TestReviewForkRejectsLateProposal(t *testing.T) {
	ag, db := setupTestAgent(t, nil)
	defer db.Close()
	ctx := scheduler.WithRunContext(t.Context(), scheduler.RunContext{ModelRequestTimeout: time.Millisecond})
	turn := reviewCandidate{client: reviewTestModel{review: func(ctx context.Context, _ llm.ChatRequest) (*llm.ChatResponse, error) {
		<-ctx.Done()
		return testReviewResponse(`{"facts":[{"text":"Late fact."}]}`), nil
	}}}
	plan, err := ag.reviewFork(ctx, &turn, memoryReview, &reviewInput{}, nil, &ReviewRun{})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Empty(t, plan.Facts)
}

func TestReviewPreservesFinalProposalWithHighOrUnlimitedChatLimit(t *testing.T) {
	for _, limit := range []int{1000, UnlimitedIterations} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			ag, db := setupTestAgent(t, nil)
			defer db.Close()
			ag.UpdateConfig(AgentConfig{MaxIterations: limit})
			calls := 0
			turn := reviewCandidate{client: reviewTestModel{review: func(_ context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
				calls++
				if calls == 100 {
					require.Equal(t, "none", req.ToolChoice)
					return testReviewResponse(`{}`), nil
				}
				return &llm.ChatResponse{Choices: []llm.Choice{{Message: llm.Message{
					Role: llm.RoleAssistant,
					ToolCalls: []llm.ToolCall{{
						ID: fmt.Sprintf("call-%d", calls), Type: "function",
						Function: llm.ToolCallFunction{Name: "save_memory", Arguments: `{"action":"list"}`},
					}},
				}}}}, nil
			}}}
			_, err := ag.reviewFork(t.Context(), &turn, memoryReview, &reviewInput{}, nil, &ReviewRun{})
			require.NoError(t, err)
			require.Equal(t, 100, calls)
		})
	}
}

func TestReviewForkCountsUsageWithoutChoice(t *testing.T) {
	ag, db := setupTestAgent(t, nil)
	defer db.Close()
	turn := reviewCandidate{client: reviewTestModel{review: func(context.Context, llm.ChatRequest) (*llm.ChatResponse, error) {
		return &llm.ChatResponse{Usage: llm.Usage{PromptTokens: 17}}, nil
	}}}
	run := ReviewRun{Trace: &ReviewTrace{}}
	_, err := ag.reviewFork(t.Context(), &turn, memoryReview, &reviewInput{}, nil, &run)
	require.ErrorIs(t, err, errReviewNoChoice)
	require.Equal(t, 17, run.Tokens)
	require.Equal(t, 17, run.Trace.Requests[0].Input)
}
