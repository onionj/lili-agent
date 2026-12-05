package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/onionj/lili-agent/internal/safety"
	"github.com/onionj/lili-agent/internal/scheduler"
	"github.com/stretchr/testify/require"
)

func executeFileOp(t *testing.T, tool *FileOpsTool, ctx context.Context, action, path, content string) (any, error) {
	t.Helper()
	args, err := json.Marshal(map[string]string{"action": action, "path": path, "content": content})
	require.NoError(t, err)
	return tool.Execute(ctx, args)
}

func TestFileOpsHostPaths(t *testing.T) {
	ctx := context.Background()
	workspace := t.TempDir()
	external := t.TempDir()
	path := filepath.Join(external, "nested", "notes.txt")
	tool := NewHostFileOpsTool(workspace, safety.NewManager(true))

	_, err := executeFileOp(t, tool, ctx, "write", path, "external fixture")
	require.NoError(t, err)
	out, err := executeFileOp(t, tool, ctx, "read", path, "")
	require.NoError(t, err)
	require.Equal(t, "external fixture", out.(map[string]any)["content"])
	out, err = executeFileOp(t, tool, ctx, "list", filepath.Dir(path), "")
	require.NoError(t, err)
	require.Equal(t, []string{"notes.txt"}, out.(map[string]any)["entries"])

	_, err = executeFileOp(t, tool, ctx, "write", "notes.txt", "workspace fixture")
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(workspace, "notes.txt"))
	require.NoError(t, os.Symlink(path, filepath.Join(workspace, "external-link")))
	_, err = executeFileOp(t, tool, ctx, "read", "external-link", "")
	require.Error(t, err)
	out, err = executeFileOp(t, tool, ctx, "read", filepath.Join(workspace, "external-link"), "")
	require.NoError(t, err)
	require.Equal(t, "external fixture", out.(map[string]any)["content"])
	_, err = executeFileOp(t, tool, ctx, "write", "../escape.txt", "forbidden")
	require.Error(t, err)

	alias := filepath.Join(external, "notes-link")
	require.NoError(t, os.Symlink(path, alias))
	_, err = executeFileOp(t, tool, ctx, "read", alias, "")
	require.NoError(t, err)
	_, err = executeFileOp(t, tool, ctx, "delete", path, "")
	require.ErrorContains(t, err, "approval in a chat session")
	for _, special := range []string{filepath.Dir(path), filepath.Join(external, "pipe")} {
		if special != filepath.Dir(path) {
			require.NoError(t, syscall.Mkfifo(special, 0600))
		}
		for _, action := range []string{"read", "write"} {
			_, err = executeFileOp(t, tool, ctx, action, special, "")
			require.ErrorContains(t, err, "only regular files")
		}
	}

	isolated := NewFileOpsTool(workspace)
	for _, action := range []string{"read", "write", "list", "delete"} {
		_, err := executeFileOp(t, isolated, ctx, action, path, "")
		require.ErrorContains(t, err, "outside workspace")
	}
}

func TestFileOpsHostDeleteRemovesOnlySymlink(t *testing.T) {
	const session = "test-session"
	ctx := scheduler.WithSession(t.Context(), session)
	mgr := safety.NewManager(true)
	workspace := t.TempDir()
	tool := NewHostFileOpsTool(workspace, mgr)
	external := t.TempDir()
	target := filepath.Join(external, "target")
	require.NoError(t, os.WriteFile(target, []byte("preserve"), 0600))
	link := filepath.Join(external, "link")
	require.NoError(t, os.Symlink(target, link))
	for _, forbidden := range []string{"/", workspace, external + "/../" + filepath.Base(external)} {
		_, err := executeFileOp(t, tool, ctx, "delete", forbidden, "")
		require.Error(t, err)
	}
	out, err := executeFileOp(t, tool, ctx, "delete", link, "")
	require.NoError(t, err)
	id := out.(map[string]any)["approval_request_id"].(string)
	req, err := mgr.Decide(id, session, true)
	require.NoError(t, err)
	_, err = tool.ExecuteApproved(ctx, req)
	require.NoError(t, err)
	_, err = os.Lstat(link)
	require.ErrorIs(t, err, os.ErrNotExist)
	require.FileExists(t, target)
}

func TestFileOpsHostDeleteRequiresExactLiveApproval(t *testing.T) {
	for _, scenario := range []string{"approved", "rejected", "expired", "replaced entry", "redirected parent"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const session = "test-session"
				ctx := safety.WithWebApprovalRequests(scheduler.WithSession(context.Background(), session))
				mgr := safety.NewManager(true)
				tool := NewHostFileOpsTool(t.TempDir(), mgr)
				parent := t.TempDir()
				path := filepath.Join(parent, "delete-me")
				require.NoError(t, os.WriteFile(path, []byte("fixture"), 0600))
				done := make(chan error, 1)
				go func() { _, err := executeFileOp(t, tool, ctx, "delete", path, ""); done <- err }()
				synctest.Wait()
				pending := mgr.ListPending()
				require.Len(t, pending, 1)
				require.FileExists(t, path)
				req := pending[0]
				requestID := req.ID
				var err error
				_, err = tool.ExecuteApproved(ctx, req)
				require.Error(t, err)
				_, err = mgr.DecideWeb(requestID, "different-session", true)
				require.Error(t, err)
				if scenario == "expired" {
					time.Sleep(safety.ApprovalTimeout)
					_, err = mgr.DecideWeb(requestID, session, true)
					require.Error(t, err)
					require.ErrorIs(t, <-done, safety.ErrExpired)
					require.FileExists(t, path)
					return
				}
				switch scenario {
				case "replaced entry":
					replacement := filepath.Join(parent, "replacement")
					require.NoError(t, os.WriteFile(replacement, nil, 0600))
					require.NoError(t, os.Rename(replacement, path))
				case "redirected parent":
					original := parent + "-original"
					t.Cleanup(func() { _ = os.RemoveAll(original) })
					require.NoError(t, os.Rename(parent, original))
					redirect := t.TempDir()
					require.NoError(t, os.WriteFile(filepath.Join(redirect, "delete-me"), nil, 0600))
					require.NoError(t, os.Symlink(redirect, parent))
				}
				req, err = mgr.DecideWeb(requestID, session, scenario != "rejected")
				require.NoError(t, err)
				err = <-done
				if scenario == "approved" {
					require.NoError(t, err)
					require.NoFileExists(t, path)
					_, err = tool.ExecuteApproved(ctx, req)
					require.Error(t, err)
				} else {
					require.Error(t, err)
					require.FileExists(t, path)
				}
			})
		})
	}
}

func TestFileOpsHostDeleteHonorsDisabledSafety(t *testing.T) {
	ctx := t.Context()
	workspace := t.TempDir()
	parent := t.TempDir()
	path := filepath.Join(parent, "delete-me")
	require.NoError(t, os.WriteFile(path, []byte("fixture"), 0600))
	mgr := safety.NewManager(true)
	tool := NewHostFileOpsTool(workspace, mgr)

	mgr.SetEnabled(false)
	_, err := executeFileOp(t, NewFileOpsTool(workspace), ctx, "delete", path, "")
	require.ErrorContains(t, err, "outside workspace")
	_, err = executeFileOp(t, NewHostFileOpsTool(workspace, nil), ctx, "delete", path, "")
	require.ErrorContains(t, err, "requires approval")
	for _, protected := range []string{"/", workspace, parent} {
		_, err := executeFileOp(t, tool, ctx, "delete", protected, "")
		require.Error(t, err)
	}
	result, err := executeFileOp(t, tool, ctx, "delete", path, "")
	require.NoError(t, err)
	require.Equal(t, map[string]any{"path": path, "success": true}, result)
	require.NoFileExists(t, path)
	require.Empty(t, mgr.ListPending())
}
