package tools

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFileOpsSearchesSkillNamesAndDescriptions(t *testing.T) {
	workspace := t.TempDir()
	put := func(name, text string) {
		t.Helper()
		dir := filepath.Join(workspace, "skills", name)
		require.NoError(t, os.MkdirAll(dir, 0700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(text), 0600))
	}
	for i := range 40 {
		put(fmt.Sprintf("archive-%02d", i), "---\nname: archive\ndescription: Write a battery inventory report.\n---\nInventory steps.")
	}
	put("quartz-v2", "---\r\nname: quartz-v2\r\ndescription: >\r\n  Draft our two-line inspection placard\r\n  for a battery return bin.\r\n---\r\nPRIVATE BODY MARKER")
	put("legacy-invoice", "A legacy guide with no YAML metadata.")
	put("دفتر", "---\nname: دفتر\ndescription: الگوي ثبت كليد دسترسی پروژه\n---\nGuide.")
	require.NoError(t, os.Symlink(filepath.Join(workspace, "skills", "quartz-v2"), filepath.Join(workspace, "skills", "alias")))

	search := func(query string, limit int) []map[string]string {
		t.Helper()
		args, err := json.Marshal(map[string]any{"action": "search_skills", "query": query, "limit": limit})
		require.NoError(t, err)
		result, err := NewHostFileOpsTool(workspace, nil).Execute(t.Context(), args)
		require.NoError(t, err)
		body, err := json.Marshal(result)
		require.NoError(t, err)
		require.NotContains(t, string(body), "PRIVATE BODY MARKER")
		require.NotContains(t, string(body), "skills/alias/")
		var decoded struct{ Skills []map[string]string }
		require.NoError(t, json.Unmarshal(body, &decoded))
		return decoded.Skills
	}

	skills := search("battery return inspection placard", 0)
	require.Len(t, skills, 3)
	require.Equal(t, "skills/quartz-v2/SKILL.md", skills[0]["path"])
	require.Contains(t, skills[0]["description"], "inspection placard")
	require.Len(t, search("battery", 5), 5)
	require.Equal(t, "skills/legacy-invoice/SKILL.md", search("legacy invoice", 1)[0]["path"])
	require.Equal(t, "skills/دفتر/SKILL.md", search("الگوی ثبت کلید", 1)[0]["path"])
	require.Empty(t, search("watermelon", 0))

	put("quartz-v2", "---\nname: quartz-v2\ndescription: Write a watermelon tasting card.\n---\nGuide.")
	require.Equal(t, "skills/quartz-v2/SKILL.md", search("watermelon", 1)[0]["path"])
}

func TestSkillSearchValidatesArgumentsAndEmptyWorkspace(t *testing.T) {
	tool := NewFileOpsTool(t.TempDir())
	for _, args := range []string{
		`{"action":"search_skills","query":""}`,
		`{"action":"search_skills","query":"placard","limit":6}`,
		`{"action":"search_skills","query":"placard","path":"/tmp"}`,
	} {
		_, err := tool.Execute(t.Context(), json.RawMessage(args))
		require.Error(t, err)
	}
	result, err := tool.Execute(t.Context(), json.RawMessage(`{"action":"search_skills","query":"placard"}`))
	require.NoError(t, err)
	body, err := json.Marshal(result)
	require.NoError(t, err)
	require.JSONEq(t, `{"skills":[]}`, string(body))
}
