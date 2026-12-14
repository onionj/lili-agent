package tools

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/google/uuid"
	"github.com/onionj/lili-agent/internal/attachments"
	"github.com/onionj/lili-agent/internal/browser"
)

const browserDownloadsQuota = 1 << 30

func (t *BrowserTool) browserArtifact(ctx context.Context, session string, act browser.Action) (string, error) {
	if act.Action == "upload" {
		turn := attachments.Turn(ctx)
		for _, received := range turn.Files {
			if received.File.Path != act.Attachment {
				continue
			}
			data, err := readBrowserAttachment(turn.Workspace, received)
			if err != nil {
				return "", err
			}
			if err := t.client.Upload(ctx, session, act.Ref, received.File.Name, data); err != nil {
				return "", err
			}
			return "File attached. Read the page before continuing.", nil
		}
		return "", errors.New("choose a file attached to the current user message")
	}
	if act.Action == "download" {
		return t.saveBrowserDownload(ctx, session, act)
	}
	folder, ext := "screenshots", ".jpg"
	if act.Action == "pdf" {
		folder, ext = "documents", ".pdf"
	}
	data, err := t.client.Capture(ctx, session, act)
	if err != nil {
		return "", err
	}
	workspace := t.workspaceDir
	if workspace == "" {
		workspace = "workspace"
	}
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if err := root.MkdirAll(folder, 0700); err != nil {
		return "", err
	}
	name := filepath.Join(folder, uuid.NewString()+ext)
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	_, writeErr := file.Write(data.Data)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		_ = root.Remove(name)
		return "", err
	}
	return filepath.ToSlash(name), nil
}

func readBrowserAttachment(workspace string, received attachments.Received) ([]byte, error) {
	item := received.File
	if item.Size <= 0 || item.Size > browser.MaxUploadBytes {
		return nil, errors.New("browser attachments must be between 1 byte and 4 MiB")
	}
	if workspace == "" {
		workspace = "workspace"
	}
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	path := filepath.FromSlash(item.Path)
	info, err := root.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != item.Size {
		return nil, errors.New("original attachment is unavailable")
	}
	file, err := root.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, item.Size+1))
	if err != nil || int64(len(data)) != item.Size || sha256.Sum256(data) != received.SHA256 {
		return nil, errors.New("original attachment has changed")
	}
	return data, nil
}

// BrowserView carries a frame in memory. Tool logs and history only see Status.
type BrowserView struct {
	Image  []byte `json:"-"`
	Status string `json:"status"`
}

func (t *BrowserTool) saveBrowserDownload(ctx context.Context, session string, act browser.Action) (string, error) {
	t.downloadsMu.Lock()
	defer t.downloadsMu.Unlock()
	workspace := t.workspaceDir
	if workspace == "" {
		workspace = "workspace"
	}
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return "", err
	}
	defer root.Close()
	const folder = "downloads"
	if err := root.MkdirAll(folder, 0700); err != nil {
		return "", err
	}
	dir, err := root.OpenRoot(folder)
	if err != nil {
		return "", err
	}
	defer dir.Close()

	remaining, err := browserDownloadSpace(dir)
	if err != nil {
		return "", err
	}
	quotaError := errors.New("browser downloads are limited to 1 GiB in the workspace; remove an existing download to continue")
	if remaining <= 0 {
		return "", quotaError
	}
	limit := min(remaining, int64(browser.MaxDownloadBytes))

	id := uuid.NewString()
	temp := ".partial-" + id
	file, err := dir.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	defer dir.Remove(temp)
	name, err := t.client.WriteDownload(ctx, session, act, file, limit)
	closeErr := file.Close()
	if errors.Is(err, browser.ErrDownloadLimit) {
		if limit < browser.MaxDownloadBytes {
			return "", quotaError
		}
		return "", fmt.Errorf("downloads are limited to %d MiB per file", browser.MaxDownloadBytes>>20)
	}
	if err := errors.Join(err, closeErr); err != nil {
		return "", err
	}

	if name == "" || !filepath.IsLocal(name) || filepath.Base(name) != name {
		name = id + ".bin"
	}
	err = dir.Link(temp, name)
	if errors.Is(err, os.ErrExist) {
		name = id + "-" + name
		err = dir.Link(temp, name)
	}
	if err != nil {
		return "", err
	}
	return filepath.ToSlash(filepath.Join(folder, name)), nil
}

func browserDownloadSpace(dir *os.Root) (int64, error) {
	remaining := int64(browserDownloadsQuota)
	err := fs.WalkDir(dir.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type().IsRegular() {
			info, err := entry.Info()
			if err != nil {
				return err
			}
			remaining -= min(info.Size(), remaining)
		}
		return nil
	})
	return remaining, err
}
