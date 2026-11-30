package tools

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/onionj/lili-agent/prompts"
	"github.com/stretchr/testify/require"
)

func TestInstallLiliGuideUpgradesOnlyBundledCopies(t *testing.T) {
	current := string(prompts.LiliSkill)
	released, err := os.ReadFile("testdata/lili-guide-v0.0.12.md")
	require.NoError(t, err)
	legacy := string(released)
	for _, tt := range []struct {
		name, existing string
		upgrade        bool
	}{
		{name: "fresh", upgrade: true},
		{name: "published legacy", existing: legacy, upgrade: true},
		{name: "managed version", existing: markBundledGuide("Older bundled guide\n"), upgrade: true},
		{name: "empty override"},
		{name: "unmarked edited copy", existing: legacy + "\nLocal notes\n"},
		{name: "edited managed copy", existing: markBundledGuide("Older bundled guide\n") + "Local notes\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			workspace := t.TempDir()
			path := filepath.Join(workspace, liliGuidePath)
			if tt.name != "fresh" {
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0755))
				require.NoError(t, os.WriteFile(path, []byte(tt.existing), 0644))
			}
			tool := NewFileOpsTool(workspace)
			require.NoError(t, tool.InstallLiliGuide())
			want := tt.existing
			if tt.upgrade {
				want = markBundledGuide(current)
			}
			require.FileExists(t, path)
			actual, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, want, string(actual))
			require.NoError(t, tool.InstallLiliGuide())
			reopened, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, want, string(reopened))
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
