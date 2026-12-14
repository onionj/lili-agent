package tools

import (
	"bytes"
	"encoding/json"
	"image"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/onionj/lili-agent/internal/attachments"
	"github.com/onionj/lili-agent/internal/browser"
	"github.com/onionj/lili-agent/internal/browser/browsertest"
	"github.com/onionj/lili-agent/internal/scheduler"

	"github.com/stretchr/testify/require"
)

func TestBrowserUploadsGeneratedFileFromChatFolder(t *testing.T) {
	dir := t.TempDir()
	ctx := WithBrowserAccess(scheduler.WithSession(t.Context(), "chat-files"))
	var pngData bytes.Buffer
	require.NoError(t, png.Encode(&pngData, image.NewGray(image.Rect(0, 0, 8, 8))))
	var calls atomic.Int32
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var upload struct {
			Session, Ref, Name string
			Data               []byte
		}
		if r.URL.Path != "/upload" || json.NewDecoder(r.Body).Decode(&upload) != nil ||
			upload.Session != "chat-files" || upload.Ref != "e1" || upload.Name != "picture.png" ||
			!bytes.Equal(upload.Data, pngData.Bytes()) {
			t.Error("unexpected upload")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		calls.Add(1)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer worker.Close()
	client, err := browsertest.NewClient(worker.URL, strings.Repeat("x", 32), "")
	require.NoError(t, err)
	tool := NewBrowserTool(client, nil, nil, dir)
	out, err := tool.Execute(ctx, json.RawMessage(`{"action":"upload_folder"}`))
	require.NoError(t, err)
	folder := filepath.Join(dir, out.(string))
	require.NoError(t, os.WriteFile(filepath.Join(folder, "picture.png"), pngData.Bytes(), 0600))
	valid := json.RawMessage(`{"action":"upload","ref":"e1","workspace_file":"picture.png"}`)
	_, err = tool.Execute(ctx, valid)
	require.NoError(t, err)

	other := WithBrowserAccess(scheduler.WithSession(t.Context(), "chat-other"))
	_, err = tool.Execute(other, valid)
	require.Error(t, err)
	_, err = tool.Execute(ctx, json.RawMessage(`{"action":"upload","ref":"e1","workspace_file":"../chat-other/picture.png"}`))
	require.Error(t, err)
	_, err = tool.Execute(ctx, json.RawMessage(`{"action":"upload","ref":"e1","workspace_file":"picture.png","attachment":"picture.png"}`))
	require.Error(t, err)
	outside := filepath.Join(dir, "outside.png")
	require.NoError(t, os.WriteFile(outside, pngData.Bytes(), 0600))
	require.NoError(t, os.Symlink(outside, filepath.Join(folder, "link.png")))
	require.NoError(t, os.Link(outside, filepath.Join(folder, "hardlink.png")))
	for _, name := range []string{"link.png", "hardlink.png", outside} {
		args, err := json.Marshal(map[string]string{"action": "upload", "ref": "e1", "workspace_file": name})
		require.NoError(t, err)
		_, err = tool.Execute(ctx, args)
		require.Error(t, err)
	}
	require.NoError(t, os.Symlink(folder, filepath.Join(filepath.Dir(folder), "chat-other")))
	_, err = tool.Execute(other, valid)
	require.Error(t, err)
	large, err := os.Create(filepath.Join(folder, "large.png"))
	require.NoError(t, err)
	require.NoError(t, large.Truncate(browser.MaxUploadBytes+1))
	require.NoError(t, large.Close())
	_, err = tool.Execute(ctx, json.RawMessage(`{"action":"upload","ref":"e1","workspace_file":"large.png"}`))
	require.ErrorContains(t, err, "4 MiB")
	require.EqualValues(t, 1, calls.Load())
}

func TestBrowserArtifactsUseCurrentTurnAndStoreScreenshot(t *testing.T) {
	dir := t.TempDir()
	ctx := WithBrowserAccess(scheduler.WithSession(t.Context(), "chat-files"))
	file, err := attachments.Save(dir, attachments.Input{Name: "roster.txt", Body: strings.NewReader("Alice")}, 100)
	require.NoError(t, err)
	var calls atomic.Int32
	var photo bytes.Buffer
	require.NoError(t, jpeg.Encode(&photo, image.NewGray(image.Rect(0, 0, 8, 8)), nil))
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/screenshot":
			require.Equal(t, "chat-files", r.URL.Query().Get("session"))
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(photo.Bytes())
		case "/upload":
			var upload struct {
				Session, Ref, Name string
				Data               []byte
			}
			require.NoError(t, json.NewDecoder(r.Body).Decode(&upload))
			require.Equal(t, "chat-files", upload.Session)
			require.Equal(t, "r4", upload.Ref)
			require.Equal(t, "roster.txt", upload.Name)
			require.Equal(t, "Alice", string(upload.Data))
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer worker.Close()
	client, err := browsertest.NewClient(worker.URL, strings.Repeat("x", 32), "")
	require.NoError(t, err)
	tool := NewBrowserTool(client, nil, nil, dir)

	out, err := tool.Execute(ctx, json.RawMessage(`{"action":"screenshot"}`))
	require.NoError(t, err)
	path := out.(string)
	require.True(t, filepath.IsLocal(path))
	pixels, err := os.ReadFile(filepath.Join(dir, path))
	require.NoError(t, err)
	require.Equal(t, photo.Bytes(), pixels)
	args, err := json.Marshal(map[string]string{"action": "upload", "ref": "r4", "attachment": file.File.Path})
	require.NoError(t, err)
	_, err = tool.Execute(ctx, args)
	require.Error(t, err)
	turn := attachments.WithTurn(ctx, attachments.TurnInput{Workspace: dir, Files: []attachments.Received{file}})
	_, err = tool.Execute(turn, args)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, file.File.Path), []byte("Other"), 0600))
	_, err = tool.Execute(turn, args)
	require.Error(t, err)
	file.File.Size = browser.MaxUploadBytes + 1
	large := attachments.WithTurn(ctx, attachments.TurnInput{Workspace: dir, Files: []attachments.Received{file}})
	_, err = tool.Execute(large, args)
	require.ErrorContains(t, err, "4 MiB")
	require.EqualValues(t, 2, calls.Load())
}

func TestBrowserDownloadQuotaReturnsSpaceAfterDeletion(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	defer root.Close()
	require.NoError(t, root.Mkdir("downloads", 0700))
	file, err := root.OpenFile("downloads/older.bin", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	require.NoError(t, err)
	require.NoError(t, file.Truncate(browserDownloadsQuota-16))
	require.NoError(t, file.Close())
	dirRoot, err := root.OpenRoot("downloads")
	require.NoError(t, err)
	defer dirRoot.Close()
	remaining, err := browserDownloadSpace(dirRoot)
	require.NoError(t, err)
	require.EqualValues(t, 16, remaining)
	require.NoError(t, root.Remove("downloads/older.bin"))
	remaining, err = browserDownloadSpace(dirRoot)
	require.NoError(t, err)
	require.EqualValues(t, browserDownloadsQuota, remaining)
}
