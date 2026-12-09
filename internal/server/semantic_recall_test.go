package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/database"
	"github.com/onionj/lili-agent/internal/embedding"
	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/stretchr/testify/require"
)

func TestSemanticRecallUsesSelectedSourcesAndVisibleHistory(t *testing.T) {
	ctx := tools.WithSharedSessions(t.Context())
	var mu sync.Mutex
	var sent []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Input []string }
		if r.URL.Path != "/v1/embeddings" || json.NewDecoder(r.Body).Decode(&in) != nil {
			w.WriteHeader(400)
			return
		}
		mu.Lock()
		sent = append(sent, in.Input...)
		mu.Unlock()
		type point struct {
			Index  int   `json:"index"`
			Vector []int `json:"embedding"`
		}
		var data []point
		for i, text := range in.Input {
			v := []int{1, 0}
			if strings.Contains(text, "مهتاب") || text == "moonlight" {
				v = []int{0, 1}
			}
			data = append(data, point{i, v})
		}
		json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer api.Close()
	dir := t.TempDir()
	env := &envs.Env{DataDir: dir, WorkspaceDir: filepath.Join(dir, "workspace"), RouterBaseURL: api.URL + "/v1", RouterModel: "fixture", InitialAdminUser: "test", InitialAdminPass: "test-password", JWTSecret: strings.Repeat("x", 32)}
	db, err := database.New(ctx, filepath.Join(dir, "main.db"))
	require.NoError(t, err)
	defer db.Close(ctx)
	log := logger.NewDefault()
	_, err = database.NewMigrationManager(db.SQL, log).RunMigrations(ctx, env)
	require.NoError(t, err)
	cache := database.NewCacheManager()
	defer cache.Close()
	server, err := New(env, db, cache, log, true)
	require.NoError(t, err)
	defer server.vectors.Close()
	sessions := server.agent.GetSessionStore()
	require.NoError(t, sessions.AddMessage(ctx, "first", llm.Message{Role: llm.RoleUser, Content: strings.Repeat("م", embedding.HistoryChunkSize) + "مهتاب در باغ"}))
	require.NoError(t, sessions.AddMessage(ctx, "second", llm.Message{Role: llm.RoleAssistant, Content: "مهتاب دوم"}))
	require.NoError(t, sessions.AddMessage(ctx, "first", llm.Message{Role: llm.RoleTool, Content: "PRIVATE TOOL OUTPUT"}))
	const lateEvidence = "مهتاب از پنجرهٔ اتاق چاپ دیده می‌شود."
	require.NoError(t, sessions.AddMessage(ctx, "late", llm.Message{Role: llm.RoleUser,
		Content: strings.Repeat("بسته‌ها شمارش شدند و برای بازبینی در انبار ماندند. ", 10) + lateEvidence}))
	path := filepath.Join(env.WorkspaceDir, "skills", "night")
	require.NoError(t, os.MkdirAll(path, 0700))
	require.NoError(t, os.WriteFile(filepath.Join(path, "SKILL.md"), []byte("---\nname: night\ndescription: نور مهتاب\n---\nPRIVATE SKILL BODY"), 0600))
	require.NoError(t, server.agent.GetMemoryManager().Save(ctx, "نور مهتاب"))
	registry := server.agent.GetToolsRegistry()
	run := func(name, args string) string {
		result, err := registry.Execute(ctx, name, []byte(args))
		require.NoError(t, err)
		out, err := json.Marshal(result)
		require.NoError(t, err)
		return string(out)
	}
	run("manage_settings", `{"action":"update","changes":[{"key":"embedding_enabled","value":true},{"key":"embedding_model","value":"test"},{"key":"embedding_history","value":false},{"key":"embedding_skills","value":false}]}`)
	ready := func() {
		require.Eventually(t, func() bool { return server.vectors.Status() == "ready" }, 3*time.Second, 10*time.Millisecond)
	}
	ready()
	require.Contains(t, run("manage_memory", `{"action":"search","query":"moonlight"}`), `"matched_by":"semantic"`)
	require.Contains(t, run("manage_memory", `{"action":"search","query":"مهتاب"}`), `"matched_by":"lexical+semantic"`)
	require.NotContains(t, run("session_history", `{"action":"search","query":"moonlight"}`), "مهتاب")
	require.NotContains(t, run("file_ops", `{"action":"search_skills","query":"moonlight"}`), "SKILL.md")
	mu.Lock()
	before := strings.Join(sent, " ")
	mu.Unlock()
	require.NotContains(t, before, "در باغ")
	require.NotContains(t, before, "night")
	run("manage_settings", `{"action":"update","changes":[{"key":"embedding_history","value":true},{"key":"embedding_skills","value":true}]}`)
	ready()
	late := run("session_history", `{"action":"search","session_id":"late","query":"moonlight"}`)
	require.Contains(t, late, lateEvidence)
	require.Contains(t, late, `"truncated":true`)
	require.Contains(t, late, `"snippet_offset":`)
	result := run("session_history", `{"action":"search","session_id":"first","query":"moonlight"}`)
	require.Contains(t, result, "مهتاب در باغ")
	require.Contains(t, result, `"matched_by":"semantic"`)
	require.Contains(t, result, `"truncated":true`)
	require.NotContains(t, result, "دوم")
	var matches struct{ Matches []tools.SessionHistoryMatch }
	require.NoError(t, json.Unmarshal([]byte(result), &matches))
	require.Len(t, matches.Matches, 1)
	id := matches.Matches[0].MessageID
	withoutCurrent, err := sessions.SearchSessionMessages(tools.WithCurrentUserMessage(ctx, id), "moonlight", "first", 10)
	require.NoError(t, err)
	require.Empty(t, withoutCurrent)
	require.Contains(t, run("session_history", fmt.Sprintf(`{"action":"around","session_id":"first","message_id":%q}`, id)), id)
	require.Contains(t, run("file_ops", `{"action":"search_skills","query":"moonlight"}`), "skills/night/SKILL.md")
	require.NoError(t, os.Remove(filepath.Join(path, "SKILL.md")))
	require.NotContains(t, run("file_ops", `{"action":"search_skills","query":"moonlight"}`), "skills/night/SKILL.md")
	require.NoError(t, sessions.DeleteSession(ctx, "first"))
	require.NotContains(t, run("session_history", `{"action":"search","query":"moonlight"}`), "در باغ")
	mu.Lock()
	all := strings.Join(sent, " ")
	mu.Unlock()
	require.NotContains(t, all, "PRIVATE TOOL OUTPUT")
	require.NotContains(t, all, "PRIVATE SKILL BODY")
}
