package tools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFileOpsDelete(t *testing.T) {
	base := t.TempDir()
	workspace := filepath.Join(base, "workspace")
	tool := NewFileOpsTool(workspace)
	outside := filepath.Join(base, "outside.txt")
	require.NoError(t, os.WriteFile(outside, []byte("preserve"), 0600))
	require.NoError(t, os.Mkdir(filepath.Join(workspace, "dir"), 0700))
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "dir", "file"), []byte("inside"), 0600))
	require.NoError(t, os.Symlink("..", filepath.Join(workspace, "link")))
	remove := func(path string) error {
		args, err := json.Marshal(fileOpsArgs{Action: "delete", Path: path})
		require.NoError(t, err)
		_, err = tool.Execute(t.Context(), args)
		return err
	}
	for _, path := range []string{"dir", "../outside.txt", outside, "link/outside.txt", "link/.", "missing", "nonexistent/../dir/file"} {
		require.Errorf(t, remove(path), "delete %q", path)
	}
	for _, path := range []string{"dir/file", "dir", "link"} {
		require.NoError(t, remove(path))
		_, err := os.Lstat(filepath.Join(workspace, path))
		require.ErrorIs(t, err, os.ErrNotExist)
	}
	for _, path := range []string{"", ".", "dir/.."} {
		require.Errorf(t, remove(path), "delete %q", path)
	}
	require.DirExists(t, workspace)
	data, err := os.ReadFile(outside)
	require.NoError(t, err)
	require.Equal(t, "preserve", string(data))
}
