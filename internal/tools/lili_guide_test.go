package tools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/onionj/lili-agent/prompts"
	"github.com/stretchr/testify/require"
)

func TestInstallLiliGuideRefreshesOfficialAndPreservesCustomSkill(t *testing.T) {
	released, err := os.ReadFile("testdata/lili-guide-v0.0.12.md")
	require.NoError(t, err)
	for _, tt := range []struct {
		name, existing string
		archive        bool
	}{
		{name: "fresh"},
		{name: "published legacy", existing: string(released)},
		{name: "managed", existing: markBundledGuide("Old guide\n")},
		{name: "edited managed", existing: markBundledGuide(string(prompts.LiliSkill)) + "Local notes\n", archive: true},
		{name: "unmarked", existing: "---\nname: lili-agent\ndescription: Site workflow\n---\nCustom guide\n", archive: true},
		{name: "empty override", archive: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			workspace := t.TempDir()
			guide := filepath.Join(workspace, liliGuidePath)
			if tt.name != "fresh" {
				require.NoError(t, os.MkdirAll(filepath.Join(filepath.Dir(guide), "references"), 0755))
				require.NoError(t, os.WriteFile(guide, []byte(tt.existing), 0644))
				require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(guide), "references", "local.md"), []byte("local reference"), 0600))
			}
			tool := NewFileOpsTool(workspace)
			for range 2 {
				require.NoError(t, tool.InstallLiliGuide())
			}
			content, err := os.ReadFile(guide)
			require.NoError(t, err)
			require.Equal(t, markBundledGuide(string(prompts.LiliSkill)), string(content))
			archived, err := filepath.Glob(filepath.Join(workspace, "skills", "lili-agent-local-*"))
			require.NoError(t, err)
			if tt.archive {
				require.Len(t, archived, 1)
				preserved, err := os.ReadFile(filepath.Join(archived[0], "SKILL.md"))
				require.NoError(t, err)
				require.Equal(t, tt.existing, string(preserved))
				require.FileExists(t, filepath.Join(archived[0], "references", "local.md"))
				results, _, err := tool.SkillPage(t.Context(), "", 10, 0)
				require.NoError(t, err)
				require.Len(t, results, 2)
				require.Equal(t, filepath.Base(archived[0]), results[1].Name)
			} else {
				require.Empty(t, archived)
			}
		})
	}
}

func TestInstallLiliGuidePreservesSymlink(t *testing.T) {
	workspace := t.TempDir()
	path := filepath.Join(workspace, liliGuidePath)
	target := filepath.Join(t.TempDir(), "override.md")
	require.NoError(t, os.WriteFile(target, []byte("local guide"), 0600))
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0755))
	require.NoError(t, os.Symlink(target, path))
	require.NoError(t, NewFileOpsTool(workspace).InstallLiliGuide())
	link, err := os.Readlink(path)
	require.NoError(t, err)
	require.Equal(t, target, link)
}

func TestFileOpsProtectsOfficialSkillAndAllowsCustomSkill(t *testing.T) {
	workspace := t.TempDir()
	tool := NewHostFileOpsTool(workspace, nil)
	require.NoError(t, tool.InstallLiliGuide())
	for _, action := range []string{"write", "delete"} {
		for _, path := range []string{liliGuidePath, filepath.Join(workspace, liliGuidePath), "skills/Lili-Agent/SKILL.md"} {
			args, err := json.Marshal(map[string]string{"action": action, "path": path, "content": "override"})
			require.NoError(t, err)
			_, err = tool.Execute(t.Context(), args)
			require.ErrorContains(t, err, "separate skill")
		}
	}
	_, err := tool.Execute(t.Context(), json.RawMessage(`{"action":"write","path":"skills/operator-workflow/SKILL.md","content":"custom"}`))
	require.NoError(t, err)
}

func TestBrowserGuideShipsWithSkill(t *testing.T) {
	dir := t.TempDir()
	tool := NewFileOpsTool(dir)
	path := filepath.Join(dir, liliGuideDir, "browser.md")
	require.NoError(t, tool.InstallLiliGuide())
	want, err := os.ReadFile("../../docs/browser.md")
	require.NoError(t, err)
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, markBundledGuide(string(want)), string(raw))
	require.NoError(t, os.WriteFile(path, []byte("private notes"), 0600))
	require.NoError(t, tool.InstallLiliGuide())
	require.NoError(t, tool.InstallLiliGuide())
	archives, err := filepath.Glob(filepath.Join(dir, "skills", "lili-agent-local-*", "browser.md"))
	require.NoError(t, err)
	require.Len(t, archives, 1)
	notes, err := os.ReadFile(archives[0])
	require.NoError(t, err)
	require.Equal(t, "private notes", string(notes))
	for _, file := range []string{"SKILL.md", "browser.md"} {
		require.FileExists(t, filepath.Join(dir, liliGuideDir, file))
	}
}
