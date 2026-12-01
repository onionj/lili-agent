package integration

import (
	"database/sql"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/agent"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

// LILI_TEST_LIVE_LEARNING=1 go test -count=1 ./test/integration -run TestLiveLearning
// Uses an existing local panel cookie (LILI_TEST_COOKIE), both review intervals
// set to 1, and keeps the synthetic conversations and skill for later inspection.
func TestLiveLearning(t *testing.T) {
	if os.Getenv("LILI_TEST_LIVE_LEARNING") != "1" {
		t.Skip("requires a running local panel and its existing cookie")
	}
	root, err := filepath.Abs("../..")
	require.NoError(t, err)
	t.Chdir(root)
	cfg := envs.NewEnv()
	require.True(t, cfg.AgentBackgroundReviewEnabled)
	require.Equal(t, 1, cfg.AgentBackgroundMemoryReviewEvery)
	require.Equal(t, 1, cfg.AgentBackgroundSkillReviewEvery)
	_, port, err := net.SplitHostPort(cfg.ServerAddress)
	require.NoError(t, err)
	base := &url.URL{Scheme: "http", Host: net.JoinHostPort("127.0.0.1", port)}
	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	cookie := os.Getenv("LILI_TEST_COOKIE")
	require.NotEmpty(t, cookie)
	headers := http.Header{}
	headers.Set("Cookie", cookie)
	jar.SetCookies(base, (&http.Request{Header: headers}).Cookies())
	client := http.Client{Jar: jar, Timeout: 3 * time.Minute, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != base.Scheme || req.URL.Host != base.Host || req.URL.Path == "/login" {
			return http.ErrUseLastResponse
		}
		return nil
	}}
	dbPath, err := filepath.Abs(cfg.DBPath)
	require.NoError(t, err)
	dsn := url.URL{Scheme: "file", Path: dbPath, RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", dsn.String())
	require.NoError(t, err)
	t.Cleanup(func() { db.Close() })
	post := func(t *testing.T, path string, data url.Values) *url.URL {
		t.Helper()
		res, err := client.PostForm(base.String()+path, data)
		require.NoError(t, err)
		defer res.Body.Close()
		_, err = io.Copy(io.Discard, res.Body)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, res.StatusCode)
		return res.Request.URL
	}
	session := func(t *testing.T) string {
		t.Helper()
		id := post(t, "/chat/new", nil).Query().Get("session_id")
		require.NotEmpty(t, id)
		t.Log("synthetic chat", id)
		return id
	}
	send := func(t *testing.T, id, message string) {
		post(t, "/chat/send", url.Values{"session_id": {id}, "message": {message}, "stream": {"1"}})
	}
	review := func(t *testing.T, id, message string) []agent.ReviewChange {
		t.Helper()
		var mark int
		require.NoError(t, db.QueryRow("SELECT COALESCE(MAX(id),0) FROM agent_review_runs").Scan(&mark))
		send(t, id, message)
		var outcome, changes string
		require.Eventually(t, func() bool {
			err := db.QueryRow("SELECT outcome,changes FROM agent_review_runs WHERE session_id=? AND id>? ORDER BY id DESC LIMIT 1", id, mark).Scan(&outcome, &changes)
			return err == nil && outcome != "unfinished"
		}, time.Minute, 250*time.Millisecond, "no completed background review (foreground writes may suppress it)")
		t.Log("review outcome", outcome)
		require.Contains(t, []string{"no_change", "applied", "partially_applied"}, outcome)
		var edits []agent.ReviewChange
		require.NoError(t, json.Unmarshal([]byte(changes), &edits))
		return edits
	}
	tag := "qa-" + uuid.NewString()[:8]
	t.Run("preference_and_correction", func(t *testing.T) {
		id := session(t)
		edits := review(t, id, "For every "+tag+" report we measure shipments in kilograms. Give a short example.")
		require.NotEmpty(t, edits)
		var original string
		require.NoError(t, db.QueryRow("SELECT id FROM agent_memories WHERE instr(lower(content),?)>0 AND (lower(content) LIKE '%kilogram%' OR lower(content) LIKE '%kg%')", tag).Scan(&original))
		require.Condition(t, func() bool {
			for _, e := range edits {
				if e.Target == original {
					return true
				}
			}
			return false
		})
		edits = review(t, id, "The standard for "+tag+" has changed. Shipments now use pounds. Give an updated example.")
		require.Condition(t, func() bool {
			for _, e := range edits {
				if e.Target == original && strings.Contains(strings.ToLower(e.After), "pound") {
					return true
				}
			}
			return false
		})
		var count int
		require.NoError(t, db.QueryRow("SELECT count(*) FROM agent_memories WHERE instr(lower(content),?)>0", tag).Scan(&count))
		require.Equal(t, 1, count)
	})
	t.Run("temporary", func(t *testing.T) {
		marker := tag + "-today"
		require.Empty(t, review(t, session(t), "Only for this reply, put "+marker+" at the end of a greeting."))
		var count int
		require.NoError(t, db.QueryRow("SELECT count(*) FROM agent_memories WHERE instr(lower(content),?)>0", marker).Scan(&count))
		require.Zero(t, count)
	})
	t.Run("skill_reuse", func(t *testing.T) {
		name := tag + "-card"
		dir := filepath.Join(cfg.WorkspaceDir, "skills", name)
		require.NoError(t, os.Mkdir(dir, 0700))
		file := filepath.Join(dir, "SKILL.md")
		require.NoError(t, os.WriteFile(file, []byte("---\nname: "+name+"\ndescription: Create "+name+" parcel cards.\n---\nPut the route on the last line.\nAlways include the parcel ID.\n"), 0600))
		edits := review(t, session(t), "Consult the "+name+" guide. We verified the new parcel format: the route always goes first. Draft a card for parcel C42, route R17.")
		require.Condition(t, func() bool {
			for _, e := range edits {
				if e.Target == name+"/SKILL.md" {
					return true
				}
			}
			return false
		})
		content, err := os.ReadFile(file)
		require.NoError(t, err)
		require.Contains(t, string(content), "Always include the parcel ID.")
		require.NotContains(t, string(content), "last line")
		id := session(t)
		send(t, id, "Make a "+name+" card for parcel K88 on route X29. Return only the card.")
		var answer string
		require.NoError(t, db.QueryRow("SELECT content FROM agent_chat_messages WHERE session_id=? AND role='assistant' AND content<>'' ORDER BY rowid DESC LIMIT 1", id).Scan(&answer))
		lines := strings.Split(strings.TrimSpace(strings.Trim(strings.TrimSpace(answer), "`")), "\n")
		require.Contains(t, lines[0], "X29")
		require.Contains(t, answer, "K88")
		rows, err := db.Query("SELECT tool_calls FROM agent_chat_messages WHERE session_id=? AND tool_calls<>''", id)
		require.NoError(t, err)
		defer rows.Close()
		var used bool
		for rows.Next() {
			var raw string
			require.NoError(t, rows.Scan(&raw))
			var calls []llm.ToolCall
			require.NoError(t, json.Unmarshal([]byte(raw), &calls))
			for _, c := range calls {
				used = used || c.Function.Name == "file_ops" && strings.Contains(c.Function.Arguments, name+"/SKILL.md")
			}
		}
		require.NoError(t, rows.Err())
		require.True(t, used)
	})
}
