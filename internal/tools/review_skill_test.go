package tools

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReviewSkillEditsPreserveUnrelatedText(t *testing.T) {
	workspace := t.TempDir()
	writeReviewFixture(t, workspace, "skills/reports/SKILL.md", "Guide\nExisting step\nKeep this.\n")
	writeReviewFixture(t, workspace, "skills/reports/references/example.md", "Reference text\n")
	writeReviewFixture(t, workspace, "skills/reports/scripts/example.sh", "Forbidden read\n")
	tool := NewHostFileOpsTool(workspace, nil)

	baseline, err := tool.ReviewSkill("reports")
	require.NoError(t, err)
	require.Equal(t, []ReviewSkillFile{
		{Path: "SKILL.md", Content: "Guide\nExisting step\nKeep this.\n"},
		{Path: "references/example.md", Content: "Reference text\n"},
	}, baseline)
	changed, err := tool.ApplyReviewSkill(context.Background(), "reports", baseline, []ReviewSkillEdit{{
		Path: "SKILL.md", Before: "Existing step", After: "Revised step",
	}})
	require.NoError(t, err)
	require.Equal(t, []string{"SKILL.md"}, changed)
	data, err := os.ReadFile(filepath.Join(workspace, "skills/reports/SKILL.md"))
	require.NoError(t, err)
	require.Equal(t, "Guide\nRevised step\nKeep this.\n", string(data))
}

func TestReviewSkillValidatesBatchBeforeWriting(t *testing.T) {
	workspace := t.TempDir()
	writeReviewFixture(t, workspace, "skills/reports/SKILL.md", "Guide\nExisting step\n")
	writeReviewFixture(t, workspace, "skills/reports/references/example.md", "Repeat\nRepeat\n")
	tool := NewFileOpsTool(workspace)
	baseline, err := tool.ReviewSkill("reports")
	require.NoError(t, err)

	changed, err := tool.ApplyReviewSkill(t.Context(), "reports", baseline, []ReviewSkillEdit{{
		Path: "SKILL.md", Before: baseline[0].Content, After: "Unrelated replacement",
	}})
	require.Error(t, err)
	require.Empty(t, changed)

	for _, edit := range []ReviewSkillEdit{
		{Path: "references/example.md", Before: "Repeat", After: "Change"},
		{Path: "references/example.md", After: "Overwrite without baseline match"},
		{Path: "references/../../escape.md", After: "Escape"},
		{Path: "references/example.sh", After: "Unapproved file"},
	} {
		changed, err := tool.ApplyReviewSkill(context.Background(), "reports", baseline, []ReviewSkillEdit{
			{Path: "SKILL.md", Before: "Existing step", After: "Revised step"}, edit,
		})
		require.Error(t, err)
		require.Empty(t, changed)
		after, err := tool.ReviewSkill("reports")
		require.NoError(t, err)
		require.Equal(t, baseline, after)
	}

	writeReviewFixture(t, workspace, "skills/reports/SKILL.md", "Guide\nExisting step\nOperator edit\n")
	changed, err = tool.ApplyReviewSkill(context.Background(), "reports", baseline, []ReviewSkillEdit{{
		Path: "SKILL.md", Before: "Existing step", After: "Revised step",
	}})
	require.Error(t, err)
	require.Empty(t, changed)
	after, err := os.ReadFile(filepath.Join(workspace, "skills/reports/SKILL.md"))
	require.NoError(t, err)
	require.Equal(t, "Guide\nExisting step\nOperator edit\n", string(after))
}

func TestReviewSkillCreatesValidatedMarkdownOnly(t *testing.T) {
	workspace := t.TempDir()
	tool := NewFileOpsTool(workspace)
	for _, content := range []string{
		"Just a guide\n",
		"---\nname: another-skill\ndescription: Report generation\n---\nGuide\n",
		"---\nname: reports\ndescription: 24\n---\nGuide\n",
		"---\nname: reports\ndescription: Report generation\nname: reports\n---\nGuide\n",
	} {
		changed, err := tool.ApplyReviewSkill(context.Background(), "reports", nil, []ReviewSkillEdit{{Path: "SKILL.md", After: content}})
		require.Error(t, err)
		require.Empty(t, changed)
		require.NoDirExists(t, filepath.Join(workspace, "skills", "reports"))
	}

	guide := "---\nname: reports\ndescription: Report generation\n---\nUse the template.\n"
	changed, err := tool.ApplyReviewSkill(context.Background(), "reports", nil, []ReviewSkillEdit{
		{Path: "references/template.md", After: "# Template\n"},
		{Path: "SKILL.md", After: guide},
	})
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"SKILL.md", "references/template.md"}, changed)
	files, err := tool.ReviewSkill("reports")
	require.NoError(t, err)
	require.Equal(t, []ReviewSkillFile{
		{Path: "SKILL.md", Content: guide},
		{Path: "references/template.md", Content: "# Template\n"},
	}, files)
	changed, err = tool.ApplyReviewSkill(context.Background(), "reports", nil, []ReviewSkillEdit{{Path: "SKILL.md", After: guide}})
	require.Error(t, err)
	require.Empty(t, changed)
}

func TestReviewSkillRejectsLinksAndBundledSkill(t *testing.T) {
	workspace, outside := t.TempDir(), t.TempDir()
	writeReviewFixture(t, outside, "SKILL.md", "External file\n")
	writeReviewFixture(t, workspace, "skills/reports/SKILL.md", "Keep this.\n")
	writeReviewFixture(t, workspace, "skills/lili-agent/SKILL.md", "Bundled file\n")
	require.NoError(t, os.Symlink(outside, filepath.Join(workspace, "skills/aliased")))
	require.NoError(t, os.Symlink(outside, filepath.Join(workspace, "skills/reports/references")))
	require.NoError(t, os.Mkdir(filepath.Join(workspace, "skills/hardlinked"), 0755))
	require.NoError(t, os.Link(filepath.Join(outside, "SKILL.md"), filepath.Join(workspace, "skills/hardlinked/SKILL.md")))
	tool := NewHostFileOpsTool(workspace, nil)

	for _, name := range []string{"aliased", "hardlinked", "../aliased", outside, "lili-agent", "LILI-AGENT"} {
		files, err := tool.ReviewSkill(name)
		require.Error(t, err)
		require.Empty(t, files)
	}
	baseline, err := tool.ReviewSkill("reports")
	require.NoError(t, err)
	require.Len(t, baseline, 1)
	changed, err := tool.ApplyReviewSkill(context.Background(), "reports", baseline, []ReviewSkillEdit{{
		Path: "references/escape.md", After: "Wrong place\n",
	}})
	require.Error(t, err)
	require.Empty(t, changed)
	require.NoFileExists(t, filepath.Join(outside, "escape.md"))
}

func TestReviewSkillCancellationPreventsWrites(t *testing.T) {
	workspace := t.TempDir()
	tool := NewFileOpsTool(workspace)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	changed, err := tool.ApplyReviewSkill(ctx, "reports", nil, []ReviewSkillEdit{{
		Path: "SKILL.md", After: "---\nname: reports\ndescription: Reports\n---\nGuide\n",
	}})
	require.ErrorIs(t, err, context.Canceled)
	require.Empty(t, changed)
	require.NoDirExists(t, filepath.Join(workspace, "skills"))
}

func writeReviewFixture(t *testing.T, workspace, path, content string) {
	t.Helper()
	path = filepath.Join(workspace, filepath.FromSlash(path))
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0600))
}
