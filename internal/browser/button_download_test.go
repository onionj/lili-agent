package browser

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestButtonDownloadMatchesBrowserOrigin(t *testing.T) {
	origin := "https://panel.example"
	for _, raw := range []string{origin + "/export?signature=temporary", "blob:" + origin + "/opaque-id"} {
		require.True(t, sameButtonDownloadOrigin(origin, raw), raw)
	}
	for _, raw := range []string{
		"https://other.example/export", "blob:https://other.example/file",
		"https://user@panel.example/export", "http://panel.example/export", "data:text/plain,x",
	} {
		require.False(t, sameButtonDownloadOrigin(origin, raw), raw)
	}
}

func TestButtonDownloadReadsOnlyTheBoundedChromeFile(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	defer root.Close()
	const guid = "35db3609-c211-4bf0-9816-4be952896d61"
	const linked = "75db3609-c211-4bf0-9816-4be952896d61"
	write := func(name, content string) {
		require.NoError(t, os.WriteFile(dir+"/"+name, []byte(content), 0600))
	}
	write(guid, "original response")
	write("unrelated", strings.Repeat("x", 20))
	require.NoError(t, os.Symlink("unrelated", dir+"/"+linked))

	var out bytes.Buffer
	name, err := collectChromeDownload(t.Context(), root, guid, "export.txt", &out, 20)
	require.NoError(t, err)
	require.Equal(t, "export.txt", name)
	require.Equal(t, "original response", out.String())
	out.Reset()
	_, err = collectChromeDownload(t.Context(), root, guid, "export.txt", &out, 10)
	require.ErrorIs(t, err, ErrDownloadLimit)
	_, err = collectChromeDownload(t.Context(), root, linked, "export.txt", &out, 20)
	require.Error(t, err)
	require.Empty(t, out.String())
}

func TestButtonDownloadTracksOnlyTheInitiatingFrame(t *testing.T) {
	const own = "35db3609-c211-4bf0-9816-4be952896d61"
	const other = "75db3609-c211-4bf0-9816-4be952896d61"
	const origin = "https://panel.example"
	begin := func(guid, frame string) downloadMessage {
		body, err := json.Marshal(params{"guid": guid, "frameId": frame, "url": origin + "/export", "suggestedFilename": "export.txt"})
		require.NoError(t, err)
		return downloadMessage{Method: "Browser.downloadWillBegin", Params: body}
	}
	progress := func(guid string, bytes int64) downloadMessage {
		body, err := json.Marshal(params{"guid": guid, "state": "completed", "receivedBytes": bytes, "totalBytes": bytes})
		require.NoError(t, err)
		return downloadMessage{Method: "Browser.downloadProgress", Params: body}
	}
	var frames downloadFrameTree
	frames.Frame.ID = "our-page"
	for _, tc := range []struct {
		name      string
		limit     int64
		wantError error
	}{
		{name: "complete", limit: 30},
		{name: "oversize", limit: 10, wantError: ErrDownloadLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chrome := chromeDevTools{events: []downloadMessage{
				begin(other, "another-page"), begin(own, "our-page"), progress(other, 1000), progress(own, 20),
			}}
			var pending string
			var updates []DownloadProgress
			name, err := chrome.receive(t.Context(), origin, frames, tc.limit, func(p DownloadProgress) {
				updates = append(updates, p)
			}, &pending)
			require.Equal(t, own, pending)
			if tc.wantError != nil {
				require.ErrorIs(t, err, tc.wantError)
				require.Equal(t, []DownloadProgress{{State: "receiving"}}, updates)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "export.txt", name)
			require.Equal(t, []DownloadProgress{{State: "receiving"}, {State: "receiving", Received: 20, Total: 20}}, updates)
		})
	}
}

func TestTakingDownloadTabCancelsOnlyItsTransfer(t *testing.T) {
	provider := newPinchTab(func() (string, string) { return "http://127.0.0.1:8081", testToken }, "")
	require.NoError(t, provider.ready(t.Context()))
	download, cancel := context.WithCancel(t.Context())
	defer cancel()

	const instance = "instance"
	job := &ptSession{instance: instance, owner: "agent", generation: "job-page",
		state: State{State: "agent", Generation: "job-page"}}
	other := &ptSession{instance: instance, owner: "agent", generation: "other-page"}
	provider.sessions["chat-job"] = job
	provider.sessions["chat-other"] = other
	provider.downloads[instance] = activeDownload{session: job, cancel: cancel}
	defer stopIdleTimer(job)

	_, err := provider.Control(t.Context(), "chat-other", Control{Action: "take", Generation: "other-page"})
	require.Error(t, err)
	require.NoError(t, download.Err())

	state, err := provider.Control(t.Context(), "chat-job", Control{Action: "take", Generation: "job-page"})
	require.NoError(t, err)
	require.Equal(t, "human", state.State)
	require.NotEqual(t, "job-page", state.Generation)
	require.ErrorIs(t, download.Err(), context.Canceled)
}
