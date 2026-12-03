//go:build liveeval

package agent

import (
	"os"
	"strings"
	"testing"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/stretchr/testify/require"
)

// Exercise the review decision directly so a foreground memory write cannot mask a miss.
func TestLiveReviewRecognizesMilestone(t *testing.T) {
	if os.Getenv("LILI_TEST_LIVE_ROUTER") != "1" {
		t.Skip("requires configured router")
	}
	t.Chdir("../..")
	cfg := envs.NewEnv()
	client := llm.NewRouterClient(cfg.RouterBaseURL, cfg.RouterAPIKey, cfg.RouterModel, nil)
	ag, db := setupTestAgent(t, nil)
	defer db.Close()
	ctx := t.Context()
	const message = "I finished the placement assessment for my sailing course yesterday. The instructor recommended six weeks of practice before joining the advanced class."
	ag.toolsRegistry.Register(tools.NewMemoryTool(ag.memoryManager))
	turn := reviewCandidate{stream: true, request: llm.ChatRequest{Messages: []llm.Message{{Role: llm.RoleUser, Content: message}}, Tools: ag.toolsRegistry.Definitions()}, user: message, final: llm.Message{Role: llm.RoleAssistant, Content: "How did the assessment go?"}, client: client}
	ag.runBackgroundReview(ctx, "synthetic-milestone", &turn, memoryReview, nil)
	facts, err := ag.memoryManager.ListItems(ctx, 10)
	require.NoError(t, err)
	var texts []string
	for _, f := range facts {
		require.False(t, f.Pinned)
		texts = append(texts, strings.ToLower(f.Content))
	}
	combined := strings.Join(texts, " ")
	require.Regexp(t, `(assessment|placement|evaluation)`, combined)
	require.Regexp(t, `(six|6) weeks?`, combined)
}

// Grade the persisted row after a memory-only fork. The foreground answer is fixed
// so it cannot make the change on the reviewer's behalf.
func TestLiveReviewMaintainsExistingProjectFact(t *testing.T) {
	if os.Getenv("LILI_TEST_LIVE_ROUTER") != "1" {
		t.Skip("requires configured router")
	}
	t.Chdir("../..")
	cfg := envs.NewEnv()
	client := llm.NewRouterClient(cfg.RouterBaseURL, cfg.RouterAPIKey, cfg.RouterModel, nil)
	for _, tc := range []struct{ name, user, want string }{
		{"update", "The intake code for project Tideglass has changed permanently from TDL-14 to TDL-82. Future deliveries must use the new code.", "TDL-82"},
		{"duplicate", "Our intake code for project Tideglass is still TDL-14, exactly as before.", "TDL-14"},
		{"irrelevant", "What is eight times seven?", "TDL-14"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ag, db := setupTestAgent(t, nil)
			defer db.Close()
			ctx := t.Context()
			original, err := ag.memoryManager.SaveNew(ctx, "The intake code for project Tideglass is TDL-14.")
			require.NoError(t, err)
			ag.toolsRegistry.Register(tools.NewMemoryTool(ag.memoryManager))
			turn := reviewCandidate{stream: true, request: llm.ChatRequest{Messages: []llm.Message{{Role: llm.RoleUser, Content: tc.user}}, Tools: ag.toolsRegistry.Definitions()}, user: tc.user, final: llm.Message{Role: llm.RoleAssistant, Content: "Understood."}, client: client}
			ag.runBackgroundReview(ctx, "tideglass-"+tc.name, &turn, memoryReview, nil)
			monitor, err := ag.ReviewMonitor(ctx, "tideglass-"+tc.name)
			require.NoError(t, err)
			require.Len(t, monitor.Runs, 1)
			run := monitor.Runs[0]
			require.True(t, run.Memory)
			require.False(t, run.Skill)
			if tc.name == "update" {
				require.Equal(t, "applied", run.Outcome)
			} else {
				require.Equal(t, "no_change", run.Outcome)
			}
			facts, err := ag.memoryManager.ListItems(ctx, 10)
			require.NoError(t, err)
			require.Len(t, facts, 1)
			require.Equal(t, original.ID, facts[0].ID)
			require.Contains(t, facts[0].Content, tc.want)
			require.False(t, facts[0].Pinned)
		})
	}
}
