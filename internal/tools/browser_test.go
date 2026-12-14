package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/onionj/lili-agent/internal/browser"
	"github.com/onionj/lili-agent/internal/browser/browsertest"
	"github.com/onionj/lili-agent/internal/channel"
	"github.com/onionj/lili-agent/internal/scheduler"
	"github.com/stretchr/testify/require"
)

type browserNotice struct {
	d   channel.Destination
	msg string
}
type browserNotices chan browserNotice

func (notes browserNotices) Send(_ context.Context, d channel.Destination, msg string) error {
	notes <- browserNotice{d, msg}
	return nil
}
func TestBrowserWaitsForExplicitReturnAndRoutesToSameTopic(t *testing.T) {
	const id = "tg:-123:topic:9"
	var resumed atomic.Bool
	notices := make(browserNotices, 3)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		state := browser.State{State: "human", Generation: "human-1", BrowserID: "my-browser"}
		if r.URL.Path == "/state" {
			require.Equal(t, id, r.URL.Query().Get("session"))
			if resumed.Load() {
				state.State = "agent"
				state.Generation = "agent-2"
			}
			json.NewEncoder(w).Encode(state)
			return
		}
		var act struct{ Session, Action string }
		require.NoError(t, json.NewDecoder(r.Body).Decode(&act))
		require.Equal(t, id, act.Session)
		if act.Action == "open" {
			state.State = "agent"
			state.Generation = "agent-1"
		}
		json.NewEncoder(w).Encode(browser.ActionResult{State: state, Created: act.Action == "open", Text: "Example result"})
	}))
	defer ts.Close()
	client, err := browsertest.NewClient(ts.URL, "12345678901234567890123456789012", "https://lili.example")
	require.NoError(t, err)
	tool := NewBrowserTool(client, notices, func() string { return "fa" }, t.TempDir())
	tool.pollInterval = time.Millisecond * 10
	dest := channel.Destination{Channel: "telegram", Chat: "-123", Topic: "9"}
	ctx := WithBrowserAccess(channel.WithDestination(scheduler.WithSession(t.Context(), id), dest))
	out, err := tool.Execute(ctx, json.RawMessage(`{"action":"open","url":"https://site.test"}`))
	require.NoError(t, err)
	require.Contains(t, out, "Example result")
	first := <-notices
	require.Equal(t, dest, first.d)
	require.Contains(t, first.msg, "https://lili.example/browser?session_id=tg%3A-123%3Atopic%3A9")
	result := make(chan error, 1)
	go func() { _, err := tool.Execute(ctx, json.RawMessage(`{"action":"handoff"}`)); result <- err }()
	request := <-notices
	require.Equal(t, dest, request.d)
	require.Contains(t, request.msg, "کنترل")
	require.Contains(t, request.msg, "منتظر نمون")
	select {
	case <-result:
		t.Fatal("handoff returned before resume")
	case <-time.After(35 * time.Millisecond):
	}
	resumed.Store(true)
	select {
	case err := <-result:
		require.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("did not resume")
	}
}
func TestBrowserToolRequiresInteractiveSessionAndFixedActions(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer server.Close()
	client, err := browsertest.NewClient(server.URL, "12345678901234567890123456789012", "")
	require.NoError(t, err)
	tool := NewBrowserTool(client, nil, func() string { return "en" }, t.TempDir())
	session := scheduler.WithSession(t.Context(), "chat-example")
	for _, ctx := range []context.Context{session, WithBrowserAccess(t.Context()), scheduler.WithRunContext(WithBrowserAccess(session), scheduler.RunContext{JobID: "job"})} {
		_, err := tool.Execute(ctx, json.RawMessage(`{"action":"read"}`))
		require.Error(t, err)
	}
	for _, args := range []string{`{"action":"read","session":"another"}`, `{"action":"take"}`, `{"action":"eval","text":"x"}`, `{"action":"open","url":"file:///test"}`, `{"action":"fill","text":"secret"}`} {
		_, err := tool.Execute(WithBrowserAccess(session), json.RawMessage(args))
		require.Error(t, err)
	}
	require.Zero(t, calls.Load())
}

func TestRunCodeLeavesBrowserWorkerSecretsOutOfScriptEnvironment(t *testing.T) {
	t.Setenv("LILI_BROWSER_TOKEN", "synthetic-must-not-leak")
	t.Setenv("PINCHTAB_TOKEN", "synthetic-encryption-key")
	runner := NewCodeRunnerTool(t.TempDir(), time.Second)
	out, err := runner.Execute(t.Context(), json.RawMessage(`{"language":"bash","code":"if test -n \"$LILI_BROWSER_TOKEN$PINCHTAB_TOKEN\"; then echo exposed; else echo private; fi"}`))
	require.NoError(t, err)
	require.Contains(t, out.(CodeExecutionResult).Stdout, "private")
}

func TestBrowserWaitStopsOnCancellationExpiryAndReplacement(t *testing.T) {
	initial := browser.State{BrowserID: "original", State: "human", Generation: "old"}
	for _, next := range []browser.State{
		{State: "absent"},
		{State: "agent", BrowserID: "replacement", Generation: "new"},
		{State: "human", BrowserID: "original", Generation: "old"},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { json.NewEncoder(w).Encode(next) }))
		client, err := browsertest.NewClient(server.URL, "12345678901234567890123456789012", "")
		require.NoError(t, err)
		tool := NewBrowserTool(client, nil, func() string { return "en" }, t.TempDir())
		tool.pollInterval = time.Millisecond
		ctx, cancel := context.WithTimeout(t.Context(), 70*time.Millisecond)
		_, err = tool.waitForUser(ctx, "chat", initial)
		if next.State == "human" {
			require.ErrorIs(t, err, context.DeadlineExceeded)
		} else {
			require.ErrorContains(t, err, "expired")
		}
		cancel()
		server.Close()
	}
}

func TestScheduledBrowserIsTemporaryAndUsesOnlySourceChatProfile(t *testing.T) {
	type sentAction struct {
		Session, Action string
		Profile         string `json:"profile_session"`
	}
	var received []sentAction
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var sent sentAction
		require.NoError(t, json.NewDecoder(r.Body).Decode(&sent))
		received = append(received, sent)
		json.NewEncoder(w).Encode(browser.ActionResult{State: browser.State{BrowserID: "ephemeral", State: "agent", Generation: "1"}, Created: sent.Action == "open", Text: "Workshop"})
	}))
	defer server.Close()
	client, err := browsertest.NewClient(server.URL, "12345678901234567890123456789012", "")
	require.NoError(t, err)
	notices := make(browserNotices, 3)
	tool := NewBrowserTool(client, notices, func() string { return "en" }, t.TempDir())
	const source = "tg:-123:topic:77"
	base := scheduler.WithRunContext(channel.WithDestination(t.Context(), channel.Destination{Channel: "telegram", Chat: "-123", Topic: "77"}), scheduler.RunContext{JobID: "job-1", AllowBrowserProfile: true})
	for i := 0; i < 2; i++ {
		ctx, cleanup := tool.ScheduledContext(base, source)
		_, err = tool.Execute(scheduler.WithSession(ctx, "another"), json.RawMessage(`{"action":"open","url":"https://events.test"}`))
		require.Error(t, err)
		ctx = scheduler.WithSession(ctx, source)
		_, err = tool.Execute(ctx, json.RawMessage(`{"action":"open","url":"https://events.test","profile_session":"someone-else"}`))
		require.Error(t, err)
		_, err = tool.Execute(ctx, json.RawMessage(`{"action":"open","url":"https://events.test"}`))
		require.NoError(t, err)
		_, err = tool.Execute(ctx, json.RawMessage(`{"action":"read"}`))
		require.NoError(t, err)
		info, err := tool.Execute(ctx, json.RawMessage(`{"action":"handoff"}`))
		require.NoError(t, err)
		require.Contains(t, info, "originating chat")
		cleanup()
	}
	require.Empty(t, notices)
	require.Len(t, received, 6)
	for i := 0; i < 6; i += 3 {
		require.Equal(t, source, received[i].Profile)
		require.True(t, strings.HasPrefix(received[i].Session, browser.JobPrefix+"job-1:"))
		require.Equal(t, "", received[i+1].Profile)
		require.Equal(t, "close", received[i+2].Action)
		require.Equal(t, received[i].Session, received[i+2].Session)
	}
	require.NotEqual(t, received[0].Session, received[3].Session)
	require.False(t, browser.ValidChatSession(received[0].Session))
}

func TestBrowserSessionsRequireInteractiveOperatorAndExactBrowser(t *testing.T) {
	const id = "421bcffc-349d-41b6-9a9d-b7fd54faabdd"
	var paths []string
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		switch r.URL.Path {
		case "/sessions":
			require.Equal(t, http.MethodGet, r.Method)
			_, _ = w.Write([]byte(`{"capacity":2,"sessions":[],"profiles":[{"id":"shared","sessions":["chat-other"]}],"storage":[{"session":"@shared"},{"session":"chat-example"}]}`))
		case "/clear-storage":
			var body map[string]any
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			require.Equal(t, map[string]any{"session": "chat-example", "site": "shop.test"}, body)
		case "/terminate":
			var body map[string]string
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			require.Equal(t, map[string]string{"browser_id": id}, body)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer worker.Close()
	c, err := browsertest.NewClient(worker.URL, strings.Repeat("x", 32), "")
	require.NoError(t, err)
	tool := BrowserSessionsTool{Client: c}
	allowed := WithBrowserAccess(scheduler.WithSession(t.Context(), "chat-example"))
	for _, ctx := range []context.Context{t.Context(), scheduler.WithRunContext(allowed, scheduler.RunContext{JobID: "job"})} {
		_, err = tool.Execute(ctx, json.RawMessage(`{"action":"list"}`))
		require.Error(t, err)
	}
	for _, s := range []string{`{"action":"terminate"}`, `{"action":"terminate","browser_id":"chat-example"}`, `{"action":"list","session":"other"}`} {
		_, err = tool.Execute(allowed, json.RawMessage(s))
		require.Error(t, err)
	}
	out, err := tool.Execute(allowed, json.RawMessage(`{"action":"list"}`))
	require.NoError(t, err)
	require.Equal(t, 2, out.(browser.Inventory).Capacity)
	require.Empty(t, out.(browser.Inventory).Profiles)
	require.Equal(t, []browser.StoredSession{{Session: "chat-example"}}, out.(browser.Inventory).Storage)
	_, err = tool.Execute(allowed, json.RawMessage(`{"action":"terminate","browser_id":"`+id+`"}`))
	require.NoError(t, err)
	_, err = tool.Execute(allowed, json.RawMessage(`{"action":"clear_site","session":"chat-example","site":"shop.test"}`))
	require.NoError(t, err)
	require.Equal(t, []string{"/sessions", "/terminate", "/clear-storage"}, paths)
}

func TestBrowserReturnDoesNotRequireManualSnapshot(t *testing.T) {
	const origin = "https://publisher.test"
	for _, tc := range []struct {
		name, savedOrigin string
		enabled, saved    bool
	}{
		{"matching", origin, true, true},
		{"one time", "", true, false},
		{"different site", "https://other.test", true, true},
		{"unavailable", "", false, false},
		{"unreadable", "", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(browser.State{BrowserID: "browser", Generation: "after", State: "agent", Origin: origin, CanSaveLogin: tc.enabled, LoginSaved: tc.saved, SavedOrigin: tc.savedOrigin})
			}))
			defer server.Close()
			client, err := browsertest.NewClient(server.URL, strings.Repeat("x", 32), "")
			require.NoError(t, err)
			tool := NewBrowserTool(client, nil, func() string { return "en" }, t.TempDir())
			tool.pollInterval = time.Millisecond
			reply, err := tool.waitForUser(t.Context(), "chat-example", browser.State{BrowserID: "browser", Generation: "before"})
			require.NoError(t, err)
			require.Contains(t, reply, "verify the account")
			require.NotContains(t, reply, "snapshot")
			require.NotContains(t, reply, "other.test")
		})
	}
}

func TestTakingScheduledTabCancelsOnlyItsRun(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(browser.State{State: "human", BrowserID: "demo", Generation: "after"})
	}))
	defer server.Close()
	client, err := browsertest.NewClient(server.URL, strings.Repeat("x", 32), "")
	require.NoError(t, err)
	tool := NewBrowserTool(client, nil, func() string { return "en" }, t.TempDir())
	base := scheduler.WithRunContext(t.Context(), scheduler.RunContext{JobID: "d040a673-5be4-4fd8-ada4-143c23924ba6", AllowBrowserProfile: true})
	first, cleanup := tool.ScheduledContext(base, "chat-test")
	defer cleanup()
	second, cleanup := tool.ScheduledContext(base, "chat-test")
	defer cleanup()
	handle := first.Value(scheduledBrowserKey{}).(*scheduledBrowser).runtime
	require.True(t, browser.ValidViewerSession(handle))
	_, err = client.Control(t.Context(), handle, browser.Control{Action: "take", Generation: "before"})
	require.NoError(t, err)
	require.ErrorContains(t, context.Cause(first), "took its browser tab")
	require.NoError(t, second.Err())
}

func TestManualTakeoverDoesNotBlockModel(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/state" {
			json.NewEncoder(w).Encode(browser.State{State: "human", BrowserID: "live", Generation: "g"})
			return
		}
		w.WriteHeader(409)
		w.Write([]byte(`{"code":"human_control"}`))
	}))
	defer server.Close()
	client, err := browsertest.NewClient(server.URL, strings.Repeat("x", 32), "")
	require.NoError(t, err)
	tool := NewBrowserTool(client, nil, func() string { return "en" }, t.TempDir())
	ctx, cancel := context.WithTimeout(WithBrowserAccess(scheduler.WithSession(t.Context(), "chat-example")), 300*time.Millisecond)
	defer cancel()
	for _, action := range []string{"read", "handoff", "click"} {
		out, err := tool.Execute(ctx, json.RawMessage(`{"action":"`+action+`","ref":"r1"}`))
		require.NoError(t, err)
		require.Contains(t, out, "user controls")
	}
}

func TestBrowserWaitHasDeadlineWithoutTakingControl(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodGet, r.Method)
		<-r.Context().Done()
	}))
	defer server.Close()
	client, err := browsertest.NewClient(server.URL, strings.Repeat("x", 32), "")
	require.NoError(t, err)
	tool := NewBrowserTool(client, nil, func() string { return "en" }, t.TempDir())
	require.Equal(t, 5*time.Minute, tool.handoffTimeout)
	tool.handoffTimeout = 100 * time.Millisecond
	tool.pollInterval = time.Millisecond
	out, err := tool.waitForUser(t.Context(), "chat-example", browser.State{BrowserID: "id", State: "human"})
	require.NoError(t, err)
	require.Contains(t, out, "still controls")
	require.NotContains(t, out, "returned control")
}

func TestFollowupStopsHandoffAndReceivesControlChangesOnce(t *testing.T) {
	var returned atomic.Bool
	notices := make(browserNotices, 1)
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		state := browser.State{BrowserID: "browser-one", Generation: "1", State: "human"}
		switch r.URL.Path {
		case "/action":
			json.NewEncoder(w).Encode(browser.ActionResult{State: state})
			return
		case "/control":
			returned.Store(true)
		case "/state":
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
		if returned.Load() {
			state.State = "agent"
			state.Generation = "2"
		}
		json.NewEncoder(w).Encode(state)
	}))
	defer worker.Close()
	client, err := browsertest.NewClient(worker.URL, strings.Repeat("x", 32), "")
	require.NoError(t, err)
	tool := NewBrowserTool(client, notices, func() string { return "en" }, t.TempDir())
	reg := NewRegistry()
	reg.Register(tool)
	const chat = "chat-one"
	ctx := WithBrowserAccess(scheduler.WithSession(channel.WithDestination(t.Context(), channel.Destination{Channel: "telegram"}), chat))
	active, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := tool.Execute(active, json.RawMessage(`{"action":"handoff"}`))
		done <- err
	}()
	select {
	case <-notices:
	case <-time.After(time.Second):
		t.Fatal("handoff did not start")
	}
	// Interrupt as a follow-up would, without sending a command to the worker.
	cancel()
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(time.Second):
		t.Fatal("follow-up did not stop the wait")
	}
	require.False(t, returned.Load())
	require.Equal(t, browser.HumanControlNotice, reg.BrowserControlNotice(ctx, chat))
	_, err = client.Control(ctx, chat, browser.Control{Action: "resume", Generation: "1"})
	require.NoError(t, err)
	require.Empty(t, reg.BrowserControlNotice(t.Context(), chat))
	require.Empty(t, reg.BrowserControlNotice(ctx, "chat-two"))
	require.Equal(t, browser.ReturnedControlNotice, reg.BrowserControlNotice(ctx, chat))
	require.Empty(t, reg.BrowserControlNotice(ctx, chat))
}

func TestBrowserSchemaOnlyAdvertisesProviderCapabilities(t *testing.T) {
	client, err := browser.NewClient("http://127.0.0.1:9867", strings.Repeat("x", 32), "")
	require.NoError(t, err)
	props := NewBrowserTool(client, nil, nil, "").Parameters()["properties"].(map[string]any)
	for _, field := range []string{"script", "private", "color_scheme", "reduced_motion"} {
		require.NotContains(t, props, field)
	}
	actions := props["action"].(map[string]any)["enum"].([]string)
	require.Contains(t, actions, "open")
	require.Contains(t, actions, "handoff")
	require.Contains(t, actions, "upload_folder")
	for _, action := range actions {
		if action == "upload_folder" {
			// The tool prepares the local folder for the provider's upload capability.
			action = "upload"
		}
		require.True(t, client.Supports(action), action)
	}
}

func TestBrowserPageNavigationKeysNeedNoElement(t *testing.T) {
	for _, key := range []string{"End", "Home", "PageDown", "PageUp"} {
		_, err := parseBrowserAction(json.RawMessage(`{"action":"press","key":"` + key + `"}`))
		require.NoError(t, err)
	}
	_, err := parseBrowserAction(json.RawMessage(`{"action":"press","key":"Enter"}`))
	require.Error(t, err)
}

func TestBrowserDocumentActions(t *testing.T) {
	for _, raw := range []string{`{"action":"find","text":"budget|limit"}`, `{"action":"hover","text":"Invoices"}`, `{"action":"hover","ref":"e1"}`, `{"action":"href","ref":"e5"}`} {
		_, err := parseBrowserAction(json.RawMessage(raw))
		require.NoError(t, err)
	}
	for _, raw := range []string{`{"action":"find","text":"  "}`, `{"action":"hover"}`, `{"action":"href","text":"password"}`, `{"action":"href","ref":"e1","attribute":"value"}`} {
		_, err := parseBrowserAction(json.RawMessage(raw))
		require.Error(t, err)
	}
}

func TestNativeBrowserActions(t *testing.T) {
	act, err := parseBrowserAction(json.RawMessage(`{"action":"inspect","selector":"h1","text":"text"}`))
	require.NoError(t, err)
	require.Equal(t, "read", act.Action)
	require.Empty(t, act.Text)
	require.Equal(t, "h1", act.Selector)
	for _, raw := range []string{`{"action":"inspect","ref":"e1","text":"visible"}`, `{"action":"inspect","selector":"li","text":"count"}`, `{"action":"wait_for","selector":"#cart","text":"hidden"}`, `{"action":"click","ref":"e1","mode":"interactive"}`, `{"action":"frame","text":"main"}`, `{"action":"pdf"}`, `{"action":"network"}`, `{"action":"locate","text":"search box"}`} {
		_, err := parseBrowserAction(json.RawMessage(raw))
		require.NoError(t, err, raw)
	}
	for _, raw := range []string{`{"action":"inspect","ref":"e1","text":"value"}`, `{"action":"frame"}`, `{"action":"click","selector":"find:pay"}`, `{"action":"wait_for","selector":"input","private":true}`, `{"action":"fill","selector":"input","ref":"e1"}`, `{"action":"inspect","text":"count"}`} {
		_, err := parseBrowserAction(json.RawMessage(raw))
		require.Error(t, err, raw)
	}
}

func TestBrowserSelectorKeyboard(t *testing.T) {
	_, err := parseBrowserAction(json.RawMessage(`{"action":"press","selector":"input.new-todo","key":"Enter"}`))
	require.NoError(t, err)
}

type downloadFixture struct {
	browser.Provider
	data browser.Capture
}

func (d *downloadFixture) Capture(context.Context, string, browser.Action) (browser.Capture, error) {
	return d.data, nil
}

func TestBrowserDownloadPreservesPreviousFile(t *testing.T) {
	dir := t.TempDir()
	provider := &downloadFixture{data: browser.Capture{Filename: "note.txt", Data: []byte("original")}}
	tool := BrowserTool{workspaceDir: dir, client: &browser.Client{Provider: provider}}
	action := browser.Action{Action: "download"}
	first, err := tool.browserArtifact(t.Context(), "chat", action)
	require.NoError(t, err)
	require.Equal(t, "downloads/note.txt", first)
	provider.data.Data = []byte("second")
	second, err := tool.browserArtifact(t.Context(), "chat", action)
	require.NoError(t, err)
	require.NotEqual(t, first, second)
	for name, want := range map[string]string{first: "original", second: "second"} {
		content, err := os.ReadFile(filepath.Join(dir, name))
		require.NoError(t, err)
		require.Equal(t, want, string(content))
	}
}

func TestScheduledDownloadUsesTheRunTabAndReturnsWorkspacePath(t *testing.T) {
	const source = "chat-source"
	var runSession string
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/action":
			var request struct {
				Session, Action string
				Profile         string `json:"profile_session"`
			}
			require.NoError(t, json.NewDecoder(r.Body).Decode(&request))
			switch request.Action {
			case "open":
				runSession = request.Session
				require.True(t, strings.HasPrefix(runSession, browser.JobPrefix+"job-download:"))
				require.Equal(t, source, request.Profile)
			case "close":
				require.Equal(t, runSession, request.Session)
			}
			require.NoError(t, json.NewEncoder(w).Encode(browser.ActionResult{}))
		case "/screenshot":
			require.NotEmpty(t, runSession)
			require.Equal(t, runSession, r.URL.Query().Get("session"))
			_, err := w.Write([]byte("scheduled download"))
			require.NoError(t, err)
		default:
			t.Errorf("unexpected browser route %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer worker.Close()
	client, err := browsertest.NewClient(worker.URL, strings.Repeat("x", 32), "")
	require.NoError(t, err)
	dir := t.TempDir()
	tool := NewBrowserTool(client, nil, nil, dir)
	base := scheduler.WithRunContext(scheduler.WithSession(t.Context(), source), scheduler.RunContext{
		JobID: "job-download", AllowBrowserProfile: true, EnabledToolsets: scheduler.Toolsets{"browser"},
	})
	ctx, cleanup := tool.ScheduledContext(base, source)
	defer cleanup()
	_, err = tool.Execute(ctx, json.RawMessage(`{"action":"open","url":"https://example.org/export"}`))
	require.NoError(t, err)
	result, err := tool.Execute(ctx, json.RawMessage(`{"action":"download","ref":"e1"}`))
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(result.(string), "downloads/"))
	saved, err := os.ReadFile(filepath.Join(dir, result.(string)))
	require.NoError(t, err)
	require.Equal(t, "scheduled download", string(saved))
}
