package browser

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNativeLookup(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /tabs/tab/find":
			io.WriteString(w, `{"matches":[{"ref":"e8","role":"button","name":"Save","value":"secret"},{"ref":"bad","name":"secret"},{"ref":"e9","role":"StaticText","name":"secret"}]}`)
		case "GET /tabs/tab/text":
			io.WriteString(w, `{"text":"`+strings.Repeat("ب", 9000)+`","url":"secret"}`)
		default:
			t.Error(r.URL)
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	api := ptAPI{base: server.URL, http: server.Client()}
	got, err := api.locate(t.Context(), &ptSession{active: "tab"}, "store document")
	if err != nil || !strings.Contains(got, "[e8] button Save") || strings.Contains(got, "secret") {
		t.Fatal(got, err)
	}
	got, err = api.readText(t.Context(), "tab", Action{Mode: "article"})
	if err != nil || !strings.Contains(got, "ب") || strings.Contains(got, "secret") || len([]rune(got)) > 8300 {
		t.Fatal(len(got), err)
	}
}

func TestNativeNavigationStopsWritesAndShowsDestination(t *testing.T) {
	actions := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tabs/tab/box":
			io.WriteString(w, `{"box":{"x":10,"y":20,"width":30,"height":40}}`)
		case "/tabs/tab/wait":
			io.WriteString(w, `{"waited":true}`)
		case "/tabs/tab/action":
			actions++
			w.WriteHeader(409)
			io.WriteString(w, `{"code":"navigation_changed"}`)
		case "/instances/inst/tabs":
			io.WriteString(w, `[{"id":"tab","url":"https://example.org/results"}]`)
		case "/tabs/tab/snapshot":
			io.WriteString(w, `{"title":"Results","nodes":[{"role":"heading","name":"Results"}]}`)
		default:
			t.Error(r.URL)
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	p := newPinchTab(func() (string, string) { return server.URL, testToken }, "")
	s := &ptSession{owner: "agent", instance: "inst", active: "tab", tabs: []string{"tab"}}
	if err := p.ready(t.Context()); err != nil {
		t.Fatal(err)
	}
	p.sessions["chat"] = s
	defer func() {
		if s.timer != nil {
			s.timer.Stop()
		}
	}()
	result, err := p.Execute(t.Context(), "chat", "", Action{Action: "click", Ref: "e2"})
	if err != nil || !strings.Contains(result.Text, "Results") || !strings.Contains(result.Text, "verify") || actions != 1 {
		t.Fatal(result.Text, err, actions)
	}
}

func TestFindKeepsFragmentedParagraph(t *testing.T) {
	page := "PRAGMA wal_autocheckpoint;\nPRAGMA wal_autocheckpoint =\nN\n;\nThis setting\ncontrols the\ncheckpoint\ninterval.\nZero disables checkpoints."
	if got := findContext(page, "wal_autocheckpoint"); !strings.Contains(got, "Zero disables") {
		t.Error(got)
	}
}

func TestNativeSectionAndAudit(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tabs/tab/snapshot":
			if !strings.Contains(r.URL.Query().Get("selector"), ":target") {
				t.Error("expected native target scope")
			}
			io.WriteString(w, `{"title":"Index","nodes":[{"role":"heading","name":"Travel"},{"role":"link","ref":"e8","name":"Airport"}]}`)
		case "/tabs/tab/a11y/audit":
			io.WriteString(w, `{"score":90,"findings":[{"rule":"missing-alt","severity":"minor","count":1,"samples":["secret"]}]}`)
		default:
			t.Error(r.URL)
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	api := ptAPI{base: server.URL, http: server.Client()}
	got, err := api.audit(t.Context(), "tab")
	if err != nil || !strings.Contains(got, "missing-alt") || strings.Contains(got, "secret") {
		t.Fatal(got, err)
	}
	p := &pinchTab{api: api}
	s := &ptSession{active: "tab", anchor: true}
	got, err = p.observe(t.Context(), "chat", s, Action{Action: "click"})
	if err != nil || !strings.Contains(got, "[e8] link Airport") || !s.links["e8"] {
		t.Fatal(got, err)
	}
}

func TestNativeWaitCannotResumeAfterTakeover(t *testing.T) {
	start, finish := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/tabs/tab/wait" || r.Method != "POST" {
			t.Error(r.URL)
			w.WriteHeader(400)
			return
		}
		close(start)
		<-finish
		io.WriteString(w, `{"waited":true}`)
	}))
	defer server.Close()
	p := newPinchTab(func() (string, string) { return server.URL, testToken }, "")
	if err := p.ready(t.Context()); err != nil {
		t.Fatal(err)
	}
	s := &ptSession{owner: "agent", active: "tab", generation: "g"}
	p.sessions["chat"] = s
	done := make(chan error, 1)
	go func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		_, err := p.observe(t.Context(), "chat", s, Action{Action: "wait_for", Selector: "#ready"})
		done <- err
	}()
	<-start
	p.mu.Lock()
	s.transfer("human")
	p.mu.Unlock()
	close(finish)
	if e, ok := (<-done).(*Error); !ok || e.Status != 409 {
		t.Fatal(e)
	}
}
func TestNativeInspectorAndExport(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tabs/tab/visible":
			io.WriteString(w, `{"visible":true,"onScreen":false,"value":"secret"}`)
		case "/tabs/tab/count":
			if r.URL.Query().Get("selector") != "a[href*=a]&tabId=other" || r.URL.Query().Has("tabId") {
				t.Error("scope injection")
			}
			io.WriteString(w, `{"count":0}`)
		case "/tabs/tab/network":
			io.WriteString(w, `{"broken":[{"resourceType":"Image","statusCode":404,"url":"https://cdn.test/secret?key=secret","error":"net::ERR_CONNECTION_REFUSED"}]}`)
		case "/tabs/tab/pdf":
			io.WriteString(w, "<html>not a PDF</html>")
		case "/tabs/tab/action":
			w.WriteHeader(500)
			io.WriteString(w, `{"code":"action_failed","details":{"doNotRetry":true,"value":"secret"}}`)
		default:
			t.Error(r.URL)
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	a := ptAPI{base: server.URL, http: server.Client()}
	got, err := a.inspect(t.Context(), "tab", Action{Text: "visible", Ref: "e2"})
	if err != nil || got != "visible=true onScreen=false" {
		t.Error(got, err)
	}
	got, err = a.inspect(t.Context(), "tab", Action{Text: "count", Selector: "a[href*=a]&tabId=other"})
	if err != nil || got != "count=0" {
		t.Error(got, err)
	}
	got, err = a.network(t.Context(), "tab")
	if err != nil || !strings.Contains(got, "cdn.test") || !strings.Contains(got, "ERR_CONNECTION_REFUSED") || !strings.Contains(got, "404") || strings.Contains(got, "secret") {
		t.Error(got, err)
	}
	if _, err = a.capture(t.Context(), "tab", Action{Action: "pdf"}); err == nil {
		t.Fatal("expected invalid PDF error")
	}
	if err = a.command(t.Context(), "tab", params{"kind": "click", "ref": "e1"}); err == nil || !strings.Contains(err.Error(), "do not retry") || strings.Contains(err.Error(), "secret") {
		t.Error(err)
	}
}

func TestNativeMobileViewportVerified(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/tabs/tab/emulation/viewport" {
			t.Error(r.URL)
		}
		io.WriteString(w, `{"status":"applied","width":1280,"height":800,"mobile":false}`)
	}))
	defer server.Close()
	a := ptAPI{base: server.URL, http: server.Client()}
	if a.configureTab(t.Context(), "tab", Action{Action: "set_environment", Viewport: "mobile"}) == nil {
		t.Error("wrong viewport acknowledged")
	}
}

func TestNativeDownloadRequiresCurrentSameOriginLink(t *testing.T) {
	for _, link := range []string{"https://other.example/file", "https://user:pass@docs.example/file", "/signed?token=secret", "#fragment", "javascript:void(0)", "/report.pdf"} {
		t.Run(link, func(t *testing.T) {
			downloads := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/tabs/tab/attr":
					io.WriteString(w, `{"value":"`+link+`"}`)
				case "/tabs/tab/download":
					downloads++
					if r.URL.Query().Get("url") != "https://docs.example/report.pdf" {
						t.Error("wrong target")
					}
					io.WriteString(w, "%PDF-1.6")
				default:
					t.Error(r.URL)
					w.WriteHeader(400)
				}
			}))
			defer server.Close()
			api := ptAPI{base: server.URL, http: server.Client()}
			s := &ptSession{active: "tab", linkBase: "https://docs.example/start", links: map[string]bool{"e4": true}}
			if _, err := api.download(t.Context(), s, Action{Ref: "e9"}); err == nil {
				t.Fatal("unobserved ref")
			}
			data, err := api.download(t.Context(), s, Action{Ref: "e4"})
			if link == "/report.pdf" {
				if err != nil || string(data.Data) != "%PDF-1.6" || data.Filename != "report.pdf" || downloads != 1 {
					t.Fatal(err, downloads)
				}
			} else if err == nil || downloads != 0 {
				t.Fatal("unexpected download")
			}
		})
	}
}

func TestNativePairRejectsMixedEpochs(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("requirePair") != "true" || r.URL.Query().Get("output") != "inline" {
			t.Error(r.URL)
		}
		io.WriteString(w, `{"pairing":{"navigated":true},"snapshot":{"nodes":[{"ref":"e1","name":"wrong page"}]}}`)
	}))
	defer server.Close()
	api := ptAPI{base: server.URL, http: server.Client()}
	got, err := api.pair(t.Context(), "tab", "")
	if e, ok := err.(*Error); !ok || e.Status != 409 || got.Description != "" {
		t.Fatal(got, err)
	}
}

func TestNativeAnchorExcerpt(t *testing.T) {
	for _, tc := range []struct {
		fragment string
		match    bool
	}{{"pragma_wal_autocheckpoint", true}, {"access_token=secret", false}, {"not-found", false}} {
		text := sectionText("Introduction\nPRAGMA wal_autocheckpoint=N\nZero turns it off.", tc.fragment)
		if (text != "") != tc.match || strings.Contains(text, "secret") || tc.match && !strings.Contains(text, "Zero") {
			t.Error(text)
		}
	}
}

func TestNativeLocateDistinguishesJumpAndDocument(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tabs/tab/find":
			io.WriteString(w, `{"matches":[{"ref":"e1","role":"link","name":"Guide"},{"ref":"e2","role":"link","name":"Guide"}]}`)
		case "/tabs/tab/attr":
			if r.URL.Query().Get("ref") == "e1" {
				io.WriteString(w, `{"value":"#start"}`)
			} else {
				io.WriteString(w, `{"value":"/guide?token=secret"}`)
			}
		default:
			t.Error(r.URL)
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	api := ptAPI{base: server.URL, http: server.Client()}
	s := &ptSession{active: "tab", state: State{Origin: "https://site.test", Pathname: "/doc"}}
	got, err := api.locate(t.Context(), s, "Guide")
	if err != nil || !strings.Contains(got, "same page") || !strings.Contains(got, "https://site.test/guide") || strings.Contains(got, "secret") || !s.links["e2"] {
		t.Fatal(got, err)
	}
}

func TestFindWordOrderFallback(t *testing.T) {
	text := "[e6] link wal_autocheckpoint pragma\nبررسی دسترسی کاربر"
	got := findContext(text, "PRAGMA wal_autocheckpoint|کاربر دسترسی")
	if !strings.Contains(got, "[e6]") || !strings.Contains(got, "بررسی") || !strings.Contains(got, "any order") {
		t.Fatal(got)
	}
	if strings.Contains(findContext(text+"\nPRAGMA wal_autocheckpoint", "PRAGMA wal_autocheckpoint"), "any order") {
		t.Fatal("prefer literal hits")
	}
}

func TestFindUsesNativeTextOnceForSplitPhrases(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/tabs/tab/text" || r.URL.Query().Get("mode") != "raw" {
			t.Error(r.URL)
		}
		calls++
		io.WriteString(w, `{"url":"https://docs.test/","text":"named tuple showing hits, misses"}`)
	}))
	defer server.Close()
	api := ptAPI{base: server.URL, http: server.Client()}
	page := ptPage{url: "https://docs.test/", fullText: "[e3] link Guide\nhits\n,\n[e7] emphasis\nmisses"}
	got := api.findPage(t.Context(), "tab", page, "Guide|hits, misses|named tuple")
	if calls != 1 || !strings.Contains(got, "[e3] link Guide") || strings.Contains(got, "No match") {
		t.Fatal(calls, got)
	}
	page.url = "https://elsewhere.test/"
	if got := api.findPage(t.Context(), "tab", page, "named tuple"); !strings.Contains(got, "No match") {
		t.Fatal(got)
	}
}

func TestDownloadNames(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"note.txt", "Hello", "note.txt"}, {"invoice.pdf.exe", "Hello", ""}, {"wrong.jpg", "oops", ""}, {"photo.jpg", "\xff\xd8\xffx", "photo.jpg"}, {"%2Fetc%2Fpasswd.txt", "abc", ""}, {"x.html", "<script>", ""}, {"x.txt", "<html>", ""}, {"x.pdf", "%PDF-1.6", "x.pdf"},
	} {
		if got := downloadName("https://example.org/files/"+tc.name, []byte(tc.body)); got != tc.want {
			t.Errorf("%s: %q", tc.name, got)
		}
	}
}

func TestDialogBlocksClickWithoutReplay(t *testing.T) {
	actions := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/tabs/tab/box" {
			w.WriteHeader(http.StatusConflict)
			return
		}
		if r.URL.Path != "/tabs/tab/action" {
			t.Errorf("unexpected request during modal: %s", r.URL.Path)
		}
		actions++
		w.WriteHeader(http.StatusConflict)
		io.WriteString(w, `{"code":"dialog_blocked","details":{"doNotRetry":true,"dialogMessage":"private"}}`)
	}))
	defer server.Close()
	p := newPinchTab(func() (string, string) { return server.URL, testToken }, "")
	if err := p.ready(t.Context()); err != nil {
		t.Fatal(err)
	}
	s := &ptSession{owner: "agent", instance: "inst", active: "tab", tabs: []string{"tab"}}
	p.sessions["chat"] = s
	defer func() {
		if s.timer != nil {
			s.timer.Stop()
		}
	}()
	res, err := p.Execute(t.Context(), "chat", "", Action{Action: "click", Ref: "e2"})
	if err != nil || actions != 1 || !strings.Contains(res.Text, "handle_dialog") || strings.Contains(res.Text, "private") {
		t.Fatal(res.Text, err, actions)
	}
}

func TestNativeCustomViewport(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/tabs/tab/emulation/viewport" {
			t.Error(r.URL)
		}
		var body params
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["width"] != 1024.0 || body["height"] != 600.0 || body["mobile"] != false {
			t.Errorf("wrong viewport payload: %v", body)
		}
		io.WriteString(w, `{"status":"applied","width":1024,"height":600,"mobile":false}`)
	}))
	defer server.Close()
	a := ptAPI{base: server.URL, http: server.Client()}
	if err := a.configureTab(t.Context(), "tab", Action{Action: "set_environment", Width: 1024, Height: 600}); err != nil {
		t.Fatal(err)
	}
	if err := a.configureTab(t.Context(), "tab", Action{Action: "set_environment", Viewport: "mobile", Width: 1024, Height: 600}); err == nil {
		t.Fatal("mixed preset and dimensions accepted")
	}
}

func TestDownloadKnownExportURLStaysOnActiveOrigin(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/tabs/tab/download" || r.URL.Query().Get("url") != "https://docs.example/export" || r.URL.Query().Get("raw") != "true" {
			t.Errorf("Unexpected request: %s", r.URL)
		}
		io.WriteString(w, "backup fixture")
	}))
	defer server.Close()
	a := ptAPI{base: server.URL, http: server.Client()}
	s := &ptSession{active: "tab", state: State{Origin: "https://docs.example", Pathname: "/settings"}}
	for _, raw := range []string{"https://other.example/export", "https://docs.example:8443/export", "https://docs.example/export?key=x", "https://docs.example/export#secret", "http://docs.example/export", "https://user:pass@docs.example/export", "https://docs.example/settings", "blob:https://docs.example/export"} {
		if _, err := a.download(t.Context(), s, Action{URL: raw}); err == nil {
			t.Errorf("accepted unsupported URL: %q", raw)
		}
	}
	got, err := a.download(t.Context(), s, Action{URL: "https://docs.example/export"})
	if err != nil || string(got.Data) != "backup fixture" || calls != 1 {
		t.Fatal(err, calls)
	}
}

func TestBrowserDownloadStreamsLargerFilesAndCapsUnknownLength(t *testing.T) {
	const size = 9 << 20
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		block := make([]byte, 32<<10)
		w.(http.Flusher).Flush() // Force a response without Content-Length.
		for written := 0; written < size; written += len(block) {
			if _, err := w.Write(block); err != nil {
				return
			}
		}
	}))
	defer server.Close()
	a := ptAPI{base: server.URL, http: server.Client()}
	var sink downloadCounter
	if _, err := a.writeDownloadURL(t.Context(), "tab", "https://example.org/export", &sink, MaxDownloadBytes); err != nil || sink != size {
		t.Fatalf("larger download: wrote %d bytes, error %v", sink, err)
	}
	sink = 0
	if _, err := a.writeDownloadURL(t.Context(), "tab", "https://example.org/export", &sink, size-1); err != ErrDownloadLimit || sink != size-1 {
		t.Fatalf("oversized download: wrote %d bytes, error %v", sink, err)
	}
}

type downloadCounter int

func (c *downloadCounter) Write(p []byte) (int, error) {
	*c += downloadCounter(len(p))
	return len(p), nil
}
