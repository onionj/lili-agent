package agent

import (
	"github.com/onionj/lili-agent/internal/tools"
	"os"
	"strings"
	"testing"

	"github.com/onionj/lili-agent/envs"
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
