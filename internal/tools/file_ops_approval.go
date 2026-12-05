package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/onionj/lili-agent/internal/safety"
	"github.com/onionj/lili-agent/internal/scheduler"
)

func (t *FileOpsTool) deleteHostPath(ctx context.Context, path string) (any, error) {
	session := scheduler.SessionFromContext(ctx)
	requireApproval := t.safety == nil || t.safety.IsEnabled()
	if requireApproval && (t.safety == nil || session == "") {
		return nil, errors.New("deleting an external path requires approval in a chat session")
	}
	root, identity, err := t.openHostDelete(path)
	if err != nil {
		return nil, err
	}
	if !requireApproval {
		defer root.Close()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return removeHostEntry(root, path)
	}
	_ = root.Close()
	req := t.safety.CreatePending(t.Name(), path, "Deleting a path outside the workspace", safety.Execution{
		Session: session, Web: safety.IsWebApprovalRequest(ctx), FileIdentity: identity,
	})
	if req.Execution.Web {
		if err := t.safety.WaitWeb(ctx, req); err != nil {
			return nil, err
		}
		return t.ExecuteApproved(ctx, req)
	}

	return map[string]any{
		"status":              "requires_user_approval",
		"approval_request_id": req.ID,
		"approval_expires_at": req.ExpiresAt,
		"path":                path,
		"instruction":         "The file was not deleted. Ask the user to decide using the Safety prompt.",
	}, nil
}

// ExecuteApproved deletes the recorded entry after its chat operator approves it.
func (t *FileOpsTool) ExecuteApproved(ctx context.Context, req *safety.ApprovalRequest) (any, error) {
	if !t.hostAccess || t.safety == nil || req.ToolName != t.Name() ||
		req.Execution.Session != scheduler.SessionFromContext(ctx) ||
		req.Execution.Web != safety.IsWebApprovalRequest(ctx) ||
		!t.safety.ConsumeApproval(safety.WithApproval(ctx, req.ID), t.Name(), req.Command, req.Execution) {
		return nil, errors.New("approval is no longer valid")
	}
	root, identity, err := t.openHostDelete(req.Command)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if identity != req.Execution.FileIdentity {
		return nil, errors.New("the target or its parent changed after approval was requested")
	}
	return removeHostEntry(root, req.Command)
}

func removeHostEntry(root *os.Root, path string) (any, error) {
	if err := root.Remove(filepath.Base(path)); err != nil {
		return nil, fmt.Errorf("failed to delete external entry: %w", err)
	}
	return map[string]any{"path": path, "success": true}, nil
}

func (t *FileOpsTool) openHostDelete(path string) (*os.Root, string, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == filepath.Dir(path) {
		return nil, "", errors.New("delete requires an absolute path to a filesystem entry")
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, "", fmt.Errorf("open target parent: %w", err)
	}
	parent, err := root.Stat(".")
	if err != nil {
		root.Close()
		return nil, "", err
	}
	entry, err := root.Lstat(filepath.Base(path))
	if err != nil {
		root.Close()
		return nil, "", err
	}
	if entry.IsDir() {
		if workspace, err := os.Stat(t.workspaceDir); err == nil && os.SameFile(entry, workspace) {
			root.Close()
			return nil, "", errors.New("cannot delete the workspace root")
		}
	}
	// Hold the parent open through removal so moving it cannot redirect the operation.
	dirStat := parent.Sys().(*syscall.Stat_t)
	entryStat := entry.Sys().(*syscall.Stat_t)
	return root, fmt.Sprintf("%d:%d/%d:%d", dirStat.Dev, dirStat.Ino, entryStat.Dev, entryStat.Ino), nil
}
