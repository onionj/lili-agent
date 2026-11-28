package prompt

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/onionj/lili-agent/prompts"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

func TestPromptManager_InspectPrompt(t *testing.T) {
	tempDir := t.TempDir()
	soulPath := filepath.Join(tempDir, "SOUL.md")
	err := os.WriteFile(soulPath, []byte("# Test Soul\nYou are a helpful test agent."), 0644)
	require.NoError(t, err)

	mgr := NewManager(soulPath)
	assert.Contains(t, mgr.GetSoul(), "Test Soul")

	memories := []string{"User prefers concise answers", "User language is Persian"}
	history := []llm.Message{
		{Role: llm.RoleUser, Content: "Hello"},
		{Role: llm.RoleAssistant, Content: "Hi, how are you?"},
	}

	inspection := mgr.InspectPrompt("Write a quick script", memories, history)

	assert.Greater(t, inspection.TotalEstimatedTokens, 0)
	assert.Greater(t, inspection.CacheableTokens, 0)
	assert.Greater(t, inspection.CacheRatioPercentage, 0.0)
	var pinned *PromptSection
	for i := range inspection.Sections {
		if inspection.Sections[i].Name == "Pinned facts at session start" {
			pinned = &inspection.Sections[i]
			break
		}
	}
	require.NotNil(t, pinned)
	assert.True(t, pinned.IsCacheable)
	assert.Contains(t, pinned.Content, memories[0])
	assert.NotEmpty(t, inspection.RawMessages)

	// Check raw messages has system prompt, history, and user query
	assert.Equal(t, llm.RoleSystem, inspection.RawMessages[0].Role)
	assert.Contains(t, inspection.RawMessages[0].Content, "Test Soul")
	assert.Contains(t, inspection.RawMessages[0].Content, "User prefers concise answers")
	assert.Contains(t, inspection.RawMessages[len(inspection.RawMessages)-1].Content, "Write a quick script")
}

func TestLegacySoulPathLoadsModularPrompts(t *testing.T) {
	t.Chdir(t.TempDir())
	require.NoError(t, os.Mkdir("prompts", 0755))
	require.NoError(t, os.WriteFile("prompts/SOUL.md", []byte("Lili persona"), 0644))
	require.NoError(t, os.WriteFile("prompts/TOOLS.md", []byte("Whiteboard instructions"), 0644))
	require.NoError(t, os.WriteFile("AGENTS.md", []byte("Repository guide"), 0644))

	manager := NewManager("SOUL.md")
	system := manager.BuildSystemPrompt(nil)
	assert.Contains(t, system, "Lili persona")
	assert.Contains(t, system, "Whiteboard instructions")
	assert.NotContains(t, system, "Repository guide")
}

func TestUpdateSoulPreservesToolInstructions(t *testing.T) {
	t.Chdir(t.TempDir())
	require.NoError(t, os.Mkdir("prompts", 0755))
	require.NoError(t, os.WriteFile("prompts/TOOLS.md", []byte("Whiteboard instructions"), 0644))
	manager := NewManager("prompts/SOUL.md")
	require.NoError(t, manager.UpdateSoul("Edited persona"))
	assert.Equal(t, "Edited persona", manager.GetSoul())
	assert.Contains(t, manager.BuildSystemPrompt(nil), "Whiteboard instructions")
	assert.Contains(t, manager.InspectPromptWithCustomSoul("Preview persona", "", nil, nil).RawMessages[0].Content, "Whiteboard instructions")
}

func TestDatabasePersonaUsesBuiltInDefaultsAndPersistsOverride(t *testing.T) {
	t.Chdir(t.TempDir())
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	_, err = db.Exec("CREATE TABLE agent_settings (key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at DATETIME NOT NULL)")
	require.NoError(t, err)

	manager, err := NewDatabaseManager(db, "")
	require.NoError(t, err)
	require.Equal(t, manager.DefaultSoul(), manager.GetSoul())
	require.Contains(t, manager.BuildSystemPrompt(nil), strings.TrimSpace(prompts.Tools))
	require.NoError(t, manager.UpdateSoul("My custom persona"))

	reopened, err := NewDatabaseManager(db, "")
	require.NoError(t, err)
	require.Equal(t, "Database override", reopened.SoulSource())
	require.Equal(t, "My custom persona", reopened.GetSoul())
	require.NotEqual(t, reopened.GetSoul(), reopened.DefaultSoul())
	require.NoFileExists(t, "SOUL.md")

	require.NoError(t, reopened.UpdateSoul(""))
	require.Equal(t, "Built-in", reopened.SoulSource())
	require.Equal(t, reopened.DefaultSoul(), reopened.GetSoul())
}
