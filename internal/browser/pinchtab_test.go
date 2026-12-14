package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPinchTabTemporaryBrowsingDoesNotCreateSavedProfile(t *testing.T) {
	var stopped atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/instances/start":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["profileName"] != nil || body["profileId"] != nil {
				t.Errorf("temporary browser requested a named profile: %v", body)
			}
			fmt.Fprint(w, `{"id":"inst_fake","status":"running"}`)
		case "/instances/inst_fake/tabs/open":
			fmt.Fprint(w, `{"tabId":"tab_public"}`)
		case "/instances/inst_fake/tabs":
			fmt.Fprint(w, `[{"id":"tab_public","url":"https://example.org"}]`)
		case "/tabs/tab_public/snapshot":
			fmt.Fprint(w, `{"nodes":[]}`)
		case "/instances/inst_fake/stop":
			stopped.Store(true)
			fmt.Fprint(w, "{}")
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	p := newPinchTab(func() (string, string) { return srv.URL, testToken }, t.TempDir())
	ctx := t.Context()
	action := Action{Action: "open", URL: "https://example.org", Temporary: true}
	_, err := p.Execute(ctx, "chat-public", "", action)
	require.NoError(t, err)
	require.Empty(t, p.catalog.Names)
	_, err = p.Execute(ctx, "chat-public", "", Action{Action: "close"})
	require.NoError(t, err)
	require.True(t, stopped.Load())
	require.Empty(t, p.sessions)
}

func TestPinchTabSessionIsolation(t *testing.T) {
	var actions, opens int
	var navigated atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/profiles":
			if r.Method == "POST" {
				fmt.Fprint(w, `{"id":"prof_demo"}`)
				return
			}
			fmt.Fprint(w, "[]")
		case "/instances":
			fmt.Fprint(w, "[]")
		case "/instances/start":
			fmt.Fprint(w, `{"id":"inst_fake","status":"running"}`)
		case "/instances/inst_fake/tabs/open":
			opens++
			fmt.Fprintf(w, `{"tabId":"tab_%d","title":"Fixture","url":"https://example.org"}`, opens)
		case "/instances/inst_fake/tabs":
			path := ""
			if navigated.Load() {
				path = "/next"
			}
			fmt.Fprintf(w, `[{"id":"tab_1","url":"https://example.org%s"},{"id":"tab_2","url":"https://private.example"}]`, path)
		case "/tabs/tab_1/snapshot":
			fmt.Fprint(w, `{"nodes":[{"ref":"e2","role":"textbox","name":"City","depth":1},{"role":"StaticText","depth":2,"name":"secret"},{"ref":"e1","role":"button","name":"Send","value":"secret"}]}`)
		case "/tabs/tab_2/snapshot":
			fmt.Fprint(w, `{"nodes":[]}`)
		case "/tabs/tab_1/action":
			var v map[string]any
			json.NewDecoder(r.Body).Decode(&v)
			if v["kind"] != "click" {
				t.Errorf("unexpected action %v", v)
			}
			actions++
			fmt.Fprint(w, `{"success":true}`)
		case "/tabs/tab_2/close", "/tabs/tab_1/close", "/instances/inst_fake/stop":
			fmt.Fprint(w, "{}")
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	c, err := NewClient(srv.URL, testToken, "")
	require.NoError(t, err)
	ctx := context.Background()
	a := Action{Action: "open", URL: "https://example.org"}
	out, err := c.Action(ctx, "chat-a", a)
	require.NoError(t, err)
	require.Contains(t, out.Text, "Send")
	require.NotContains(t, out.Text, "secret")
	job := JobPrefix + "11111111-1111-4111-8111-111111111111:22222222-2222-4222-8222-222222222222"
	_, err = c.ScheduledAction(ctx, job, "chat-a", a)
	require.NoError(t, err)
	s, err := c.State(ctx, "chat-a")
	require.NoError(t, err)
	require.Len(t, s.Tabs, 1)
	require.False(t, strings.Contains(s.Origin, "private"))
	_, err = c.Action(ctx, "chat-a", Action{Action: "switch_tab", Tab: "tab_2"})
	require.Error(t, err)
	h, err := c.Control(ctx, "chat-a", Control{Action: "take", Generation: s.Generation})
	require.NoError(t, err)
	_, err = c.Action(ctx, "chat-a", Action{Action: "click", Ref: "e1"})
	require.Error(t, err)
	_, err = c.Input(ctx, "chat-a", Input{Action: "click", Generation: s.Generation})
	require.Error(t, err)
	c.Provider.(*pinchTab).sessions["chat-a"].viewport = viewerViewport{generation: h.Generation, width: 100, height: 100}
	_, err = c.Input(ctx, "chat-a", Input{Action: "click", Generation: h.Generation, FrameW: 200, FrameH: 200})
	require.NoError(t, err)
	require.Equal(t, 1, actions)
	navigated.Store(true)
	next, err := c.State(ctx, "chat-a")
	require.NoError(t, err)
	require.NotEqual(t, h.Generation, next.Generation)
	require.Equal(t, next.Generation, next.AddressGeneration)
	_, err = c.Input(ctx, "chat-a", Input{Action: "click", Generation: h.Generation})
	require.Error(t, err)
	require.NoError(t, c.Shutdown(ctx))
}

func TestProviderDisconnectStopsSharedInstanceOnce(t *testing.T) {
	stops := make(chan string, 3)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stops <- r.URL.Path
		fmt.Fprint(w, "{}")
	}))
	defer srv.Close()
	endpoint := srv.URL
	p := newPinchTab(func() (string, string) { return endpoint, testToken }, "")
	ctx := t.Context()
	require.NoError(t, p.ready(ctx))
	for _, id := range []string{"chat-a", "chat-b"} {
		s := &ptSession{instance: "inst_shared"}
		p.sessions[id] = s
		p.touch(id, s)
	}
	endpoint = ""
	require.Error(t, p.ready(ctx))
	require.Empty(t, p.sessions)
	require.Len(t, stops, 1)
	require.Equal(t, "/instances/inst_shared/stop", <-stops)
}

func TestSnapshotKeepsActionableReferencesWithoutRepeatedLabels(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"title":"Orders","nodes":[
 {"role":"RootWebArea","name":"Orders","depth":0},
 {"ref":"e1","role":"main","depth":1},
 {"ref":"e2","role":"button","name":"Next","depth":2},
 {"ref":"e3","role":"StaticText","name":"Next","depth":3},
 {"role":"StaticText","name":"Next invoice due tomorrow","depth":2},
 {"ref":"e4","role":"button","name":"Next","depth":2},
 {"ref":"e5","role":"StaticText","name":"Next","depth":3}
 ]}`)
	}))
	defer srv.Close()
	a := ptAPI{base: srv.URL, http: srv.Client()}
	page, err := a.snapshot(t.Context(), "tab_demo", "")
	out := page.text
	require.NoError(t, err)
	require.NotContains(t, out, "[e1]")
	require.Equal(t, 1, strings.Count(out, "Orders"))
	require.Equal(t, 3, strings.Count(out, "Next"))
	require.Contains(t, out, "[e2] button Next")
	require.Contains(t, out, "[e4] button Next")
}

func TestLinkClickUsesSingleDispatchAndWaitsForNavigation(t *testing.T) {
	var calls int
	var navigated bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tabs/tab_one/snapshot":
			fmt.Fprint(w, `{"nodes":[{"ref":"e1","role":"link","name":"Invoices"},{"ref":"e2","role":"button","name":"Save"}]}`)
		case "/instances/inst_one/tabs":
			path := ""
			if navigated {
				path = "/next"
			}
			fmt.Fprintf(w, `[{"id":"tab_one","url":"https://example.org%s"}]`, path)
		case "/tabs/tab_one/box":
			fmt.Fprint(w, `{"box":{"x":20,"y":40,"width":60,"height":80}}`)
		case "/tabs/tab_one/action":
			calls++
			var body params
			if json.NewDecoder(r.Body).Decode(&body) != nil {
				t.Error("bad action")
			}
			if body["ref"] == "e1" && (body["mode"] != "dom" || body["waitNav"] != true) {
				t.Errorf("link could be dispatched twice: %v", body)
			}
			if body["ref"] == "e2" && body["mode"] != nil {
				t.Error("ordinary button should keep pointer input")
			}
			fmt.Fprint(w, `{"success":true}`)
		case "/instances/inst_one/stop":
			fmt.Fprint(w, "{}")
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	p := newPinchTab(func() (string, string) { return srv.URL, testToken }, "")
	ctx := t.Context()
	require.NoError(t, p.ready(ctx))
	p.sessions["chat-demo"] = &ptSession{owner: "agent", instance: "inst_one", active: "tab_one", tabs: []string{"tab_one"}}
	defer p.Shutdown(ctx)
	for _, action := range []Action{{Action: "read"}, {Action: "click", Ref: "e1"}, {Action: "click", Ref: "e2"}} {
		_, err := p.Execute(ctx, "chat-demo", "", action)
		require.NoError(t, err)
	}
	require.Equal(t, 2, calls)
	state, err := p.State(ctx, "chat-demo")
	require.NoError(t, err)
	require.Equal(t, &Point{X: 50, Y: 80, Clicked: true}, state.Target)
	navigated = true
	next, err := p.State(ctx, "chat-demo")
	require.NoError(t, err)
	require.NotEqual(t, state.Generation, next.Generation)
	require.Equal(t, state.Target, next.Target)
}

func TestBrowserIdleOverrideAndScheduledViewsWithoutChatTab(t *testing.T) {
	client := NewRuntimeClient("", func() (string, string) { return "http://127.0.0.1:1", testToken })
	p := client.Provider.(*pinchTab)
	require.Equal(t, 15, p.idleMinutes)
	require.NoError(t, p.ready(t.Context()))
	job := &ptSession{id: "job-id", source: "chat-main", state: State{Origin: "https://example.org"}}
	p.sessions["job-demo"] = job
	p.touch("job-demo", job)
	defer stopIdleTimer(job)
	require.NotNil(t, job.timer)
	client.SetDefaultIdleMinutes(0)
	require.Nil(t, job.timer)
	state, err := p.State(t.Context(), "chat-main")
	require.NoError(t, err)
	require.Equal(t, "absent", state.State)
	require.Len(t, state.ScheduledViews, 1)
	minutes := 2
	require.NoError(t, client.SetSessionIdleMinutes(t.Context(), "job-id", &minutes))
	require.NotNil(t, job.timer)
	client.SetDefaultIdleMinutes(10)
	require.Equal(t, 2, *job.idleOverride)
	require.NoError(t, client.SetSessionIdleMinutes(t.Context(), "job-id", nil))
	require.Nil(t, job.idleOverride)
	require.NotNil(t, job.timer)
}

func TestPointerInputsUseCSSViewport(t *testing.T) {
	var sent []params
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body params
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		sent = append(sent, body)
		fmt.Fprint(w, `{"success":true}`)
	}))
	defer srv.Close()
	p := newPinchTab(func() (string, string) { return srv.URL, testToken }, "")
	require.NoError(t, p.ready(t.Context()))
	s := &ptSession{owner: "human", active: "tab", generation: "g", viewport: viewerViewport{generation: "g", width: 800, height: 450}}
	p.sessions["chat"] = s
	defer stopIdleTimer(s)
	for _, action := range []string{"click", "double_click", "move", "scroll", "drag"} {
		x, y := 1200.0, 720.0
		_, err := p.Input(t.Context(), "chat", Input{Action: action, Generation: "g", FrameW: 1600, FrameH: 900, X: 800, Y: 600, ToX: &x, ToY: &y, DeltaY: 30})
		require.NoError(t, err)
	}
	for i, kind := range []string{"click", "dblclick", "mouse-move", "mouse-wheel", "drag"} {
		require.Equal(t, kind, sent[i]["kind"])
		require.Equal(t, 400.0, sent[i]["x"])
		require.Equal(t, 300.0, sent[i]["y"])
		require.NotContains(t, sent[i], "frameW")
	}
	require.Equal(t, 600.0, sent[4]["toX"])
	require.Equal(t, 360.0, sent[4]["toY"])
	require.Equal(t, 30.0, sent[3]["deltaY"])
}

func TestManualBlankTabSurvivesInventoryAndNavigatesInPlace(t *testing.T) {
	var opened string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/instances/inst/tabs/open":
			var request struct{ URL string }
			require.NoError(t, json.NewDecoder(r.Body).Decode(&request))
			require.Equal(t, "https://example.org/next", request.URL)
			opened = request.URL
			fmt.Fprint(w, `{"tabId":"new_tab"}`)
		case "/instances/inst/tabs":
			items := []ptTab{{ID: "original", URL: "https://example.org"}}
			if opened != "" {
				items = append(items, ptTab{ID: "new_tab", URL: opened})
			}
			require.NoError(t, json.NewEncoder(w).Encode(items))
		default:
			t.Errorf("unexpected provider request %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	p := newPinchTab(func() (string, string) { return srv.URL, testToken }, "")
	require.NoError(t, p.ready(t.Context()))
	s := &ptSession{instance: "inst", owner: "human", generation: "owned", active: "original", tabs: []string{"original"}}
	const chat = "chat-blank"
	p.sessions[chat] = s
	defer stopIdleTimer(s)

	state, err := p.Control(t.Context(), chat, Control{Action: "new_tab", Generation: s.generation})
	require.NoError(t, err)
	require.True(t, state.Blank)
	require.Len(t, state.Tabs, 2)
	require.True(t, state.Tabs[1].Active)
	require.Empty(t, opened)

	state, err = p.State(t.Context(), chat)
	require.NoError(t, err)
	require.True(t, state.Blank)
	state, err = p.Control(t.Context(), chat, Control{Action: "navigate", URL: "https://example.org/next", Generation: state.Generation})
	require.NoError(t, err)
	require.False(t, state.Blank)
	require.Len(t, state.Tabs, 2)
	require.Equal(t, "new_tab", state.Tabs[1].ID)
	require.True(t, state.Tabs[1].Active)
	require.Equal(t, "/next", state.Pathname)
}
