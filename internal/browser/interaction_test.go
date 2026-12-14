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

func TestBrowserDeltaAndReset(t *testing.T) {
	common := strings.Repeat("Unchanged line\n", 15)
	before := common + "[e1] button Old\n"
	after := common + "[e2] button New\n"
	require.Equal(t, after, pageDelta("", after))
	require.Equal(t, "Page unchanged.", pageDelta(after, after))
	d := pageDelta(before, after)
	require.Contains(t, d, "[e2] button New")
	require.NotContains(t, d, "Unchanged line")
	require.Contains(t, d, "[e1]")
}
func TestBrowserBatchValidation(t *testing.T) {
	for _, s := range []string{"click e1\nclick e2", "fill e3 x\nopen https://example.org", "fill e1 x\nclick invalid", "click e1\nfill e2 foo", "check e1\n", "fill e1 x\npress e2 Delete"} {
		_, err := parseSteps(s)
		require.Error(t, err, s)
	}
	steps, err := parseSteps("fill e1 First name\ncheck e2\nclick e3")
	require.NoError(t, err)
	require.Len(t, steps, 3)
	require.Equal(t, "First name", steps[0].Text)
}
func TestWaitConditions(t *testing.T) {
	page := ptPage{text: "Order complete", url: "https://site.test/orders/23"}
	for _, query := range []string{"url:/orders/", "changed"} {
		require.True(t, waitMatches(query, page, "Loading"))
	}
	for _, query := range []string{"pending", "gone:complete", "url:/cart", "changed", "gone:", "url:"} {
		require.False(t, waitMatches(query, page, page.text))
	}
}

func TestBatchOnlyAllowsExpectedChanges(t *testing.T) {
	for _, altered := range []bool{false, true} {
		t.Run(fmt.Sprint(altered), func(t *testing.T) {
			var checked, clicked atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/snapshot") {
					name := "Save"
					if checked.Load() && altered {
						name = "Remove"
					}
					fmt.Fprintf(w, `{"url":"https://example.test","nodes":[{"ref":"e1","role":"checkbox","name":"Weekly","checked":"%t"},{"ref":"e2","role":"button","name":"%s"}]}`, checked.Load(), name)
					return
				}
				if strings.HasSuffix(r.URL.Path, "/action") {
					var a params
					json.NewDecoder(r.Body).Decode(&a)
					if a["kind"] == "check" {
						checked.Store(true)
					} else {
						clicked.Store(true)
					}
				}
				fmt.Fprint(w, "{}")
			}))
			defer srv.Close()
			p := newPinchTab(func() (string, string) { return srv.URL, testToken }, "")
			ctx := WithObservationTurn(t.Context())
			require.NoError(t, p.ready(ctx))
			s := &ptSession{owner: "agent", active: "tab1", generation: "g"}
			p.sessions["chat"] = s
			p.mu.Lock()
			defer p.mu.Unlock()
			_, err := p.observe(ctx, "chat", s, Action{Action: "read"})
			require.NoError(t, err)
			err = p.batch(ctx, "chat", s, "check e1\nclick e2")
			if altered {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, !altered, clicked.Load())
		})
	}
}

func TestWaitForControlIgnoresPlaceholderAndDisabledButtons(t *testing.T) {
	page := ptPage{text: "Preparing preview", targets: map[string]ptTarget{"e1": {role: "button", name: "Preview", disabled: true}}}
	require.False(t, waitMatches("button:Preview", page, ""))
	page.targets["e1"] = ptTarget{role: "button", name: "Preview"}
	require.True(t, waitMatches("button:Preview", page, ""))
	require.False(t, waitMatches("link:Preview", page, ""))
	page.targets["e2"] = ptTarget{role: "link", name: "Details"}
	require.True(t, waitMatches("link:Details", page, ""))
}

func TestBrowserObservationsAndWaitTakeover(t *testing.T) {
	var count atomic.Int32
	poll := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		select {
		case poll <- struct{}{}:
		default:
		}
		fmt.Fprint(w, `{"title":"Test","nodes":[{"ref":"e1","role":"button","name":"Waiting"}]}`)
	}))
	defer srv.Close()
	p := newPinchTab(func() (string, string) { return srv.URL, testToken }, "")
	ctx := WithObservationTurn(t.Context())
	require.NoError(t, p.ready(ctx))
	s := &ptSession{owner: "agent", active: "tab", generation: "g"}
	p.sessions["chat"] = s
	observe := func(ctx context.Context, a Action) (string, error) {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.observe(ctx, "chat", s, a)
	}
	full, err := observe(ctx, Action{Action: "read"})
	require.NoError(t, err)
	require.Contains(t, full, "button Waiting")
	unchanged, err := observe(ctx, Action{Action: "scroll"})
	require.NoError(t, err)
	require.Equal(t, "Page unchanged.", unchanged)
	reread, err := observe(ctx, Action{Action: "read"})
	require.NoError(t, err)
	require.Equal(t, full, reread)
	next, err := observe(WithObservationTurn(ctx), Action{Action: "scroll"})
	require.NoError(t, err)
	require.Equal(t, full, next)
	<-poll
	done := make(chan error, 1)
	go func() { _, err := observe(ctx, Action{Action: "wait_for", Text: "button:Finish"}); done <- err }()
	<-poll
	p.mu.Lock()
	s.transfer("human")
	p.mu.Unlock()
	require.Error(t, <-done)
	require.EqualValues(t, 5, count.Load())
}

func TestWaitSendsTextToBrowserOutsideModelExcerpt(t *testing.T) {
	for query, key := range map[string]string{"Processing": "text", "gone:Processing": "notText"} {
		req := waitRequest(Action{Action: "wait_for", Text: query})
		require.Equal(t, "Processing", req[key])
	}
}
func TestAgentScreenshotRetriesInvalidFrameOnce(t *testing.T) {
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		fmt.Fprint(w, "bad frame")
	}))
	defer srv.Close()
	a := ptAPI{base: srv.URL, http: srv.Client()}
	_, err := a.capture(t.Context(), "tab_demo", Action{})
	require.Error(t, err)
	require.EqualValues(t, 2, count.Load())
}

func TestRealPageNavigation(t *testing.T) {
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/action") {
			w.WriteHeader(404)
			fmt.Fprint(w, `{"code":"ref_not_found","detail":"private"}`)
			return
		}
		if count.Add(1) == 1 {
			fmt.Fprint(w, `{"nodes":[]}`)
			return
		}
		fmt.Fprint(w, `{"url":"https://docs.example.org/tutorial?token=private#private","title":"Docs","nodes":[{"role":"heading","name":"Start"}]}`)
	}))
	defer srv.Close()
	p := newPinchTab(func() (string, string) { return srv.URL, testToken }, "")
	ctx := WithObservationTurn(t.Context())
	require.NoError(t, p.ready(ctx))
	s := &ptSession{owner: "agent", active: "tab", generation: "g"}
	p.sessions["chat"] = s
	p.mu.Lock()
	defer p.mu.Unlock()
	out, err := p.observe(ctx, "chat", s, Action{Action: "click"})
	require.NoError(t, err)
	require.Contains(t, out, "https://docs.example.org/tutorial")
	require.NotContains(t, out, "private")
	err = p.api.command(ctx, "tab", params{"ref": "e1"})
	require.ErrorContains(t, err, "read")
	require.NotContains(t, err.Error(), "private")
}

func TestFindPageContext(t *testing.T) {
	text := strings.Repeat("نامرتبط\n", 3000) + "308 Permanent Redirect\nclients MUST NOT change method\n" + strings.Repeat("x\n", 3000) + "[e9] link References\n"
	out := findContext(text, "308 permanent|references")
	require.Contains(t, out, "MUST NOT")
	require.Contains(t, out, "[e9]")
	require.Less(t, len([]rune(out)), 3000)
}

func TestBrowserHoverAndEnter(t *testing.T) {
	steps, err := parseSteps("fill e7 Book train\nenter e7")
	require.NoError(t, err)
	require.Equal(t, "Enter", steps[1].Key)
	for _, s := range []string{"enter e7\nclick e1", "fill e7 Book\nenter e2", "fill e7 Book\nenter e7 extra"} {
		_, err = parseSteps(s)
		require.Error(t, err)
	}
	var req params
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&req)
		fmt.Fprint(w, `{"success":true}`)
	}))
	defer srv.Close()
	a := ptAPI{base: srv.URL, http: srv.Client()}
	require.NoError(t, a.pageAction(t.Context(), "tab", Action{Action: "hover", Text: "Book train"}))
	require.Equal(t, "text:Book train", req["selector"])
}
func TestBrowserProviderErrors(t *testing.T) {
	for _, c := range []struct {
		code   string
		status int
		want   string
	}{{"dialog_blocked", 409, "handle_dialog"}, {"action_failed", 500, "target"}, {"navigation_changed", 409, "navigation"}, {"ref_not_found", 404, "stale"}} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(c.status)
			fmt.Fprintf(w, `{"code":"%s","detail":"private"}`, c.code)
		}))
		a := ptAPI{base: srv.URL, http: srv.Client()}
		err := a.command(t.Context(), "tab", params{"ref": "e1"})
		require.ErrorContains(t, err, c.want)
		require.NotContains(t, err.Error(), "private")
		srv.Close()
	}
}

func TestInspectLinkOnlyReturnsPublicDestination(t *testing.T) {
	for _, c := range []struct{ href, want string }{
		{"../guide?token=private#private", "https://docs.example.org/guide"},
		{"#section-3.1", "https://docs.example.org/doc/start#section-3.1"},
		{"javascript:alert(1)", ""}, {"https://user:pw@example.org/", ""}, {"//example.org/file?secret=x", "https://example.org/file"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("name") != "href" || r.URL.Query().Get("ref") != "e12" {
				t.Error("wrong attribute request")
			}
			json.NewEncoder(w).Encode(params{"value": c.href})
		}))
		a := ptAPI{base: srv.URL, http: srv.Client()}
		dest, err := a.linkDestination(t.Context(), "tab", "e12", "https://docs.example.org/doc/start?private=yes")
		if c.want == "" {
			require.Error(t, err)
		} else {
			require.NoError(t, err)
		}
		require.Equal(t, c.want, dest)
		srv.Close()
	}
}

func TestFindBeyondLargeSnapshot(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"nodes":[{"role":"textbox","value":"`, strings.Repeat("x", 4<<20), `"},{"role":"StaticText","depth":1,"name":"private"},{"role":"StaticText","name":"section-4"}]}`)
	}))
	defer srv.Close()
	a := ptAPI{base: srv.URL, http: srv.Client()}
	page, err := a.scopedDocument(t.Context(), "tab", "", true, Action{})
	require.NoError(t, err)
	require.Contains(t, page.fullText, "section-4")
	require.NotContains(t, page.fullText, "private")
}

func TestLinkNavigationWaitsForSPA(t *testing.T) {
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if count.Add(1) <= 2 {
			fmt.Fprint(w, `{"url":"https://example.org","title":"Home","nodes":[{"role":"link","ref":"e1","name":"Help"}]}`)
			return
		}
		fmt.Fprint(w, `{"url":"https://example.org/help","title":"FAQ","nodes":[{"role":"heading","name":"Questions"}]}`)
	}))
	defer srv.Close()
	p := newPinchTab(func() (string, string) { return srv.URL, testToken }, "")
	ctx := WithObservationTurn(t.Context())
	require.NoError(t, p.ready(ctx))
	s := &ptSession{owner: "agent", active: "tab", generation: "g"}
	p.sessions["chat"] = s
	p.mu.Lock()
	defer p.mu.Unlock()
	_, err := p.observe(ctx, "chat", s, Action{Action: "read"})
	require.NoError(t, err)
	result, err := p.observe(ctx, "chat", s, Action{Action: "click", Ref: "e1"})
	require.NoError(t, err)
	require.Contains(t, result, "Questions")
	require.EqualValues(t, 3, count.Load())
}

func TestFindSharesBudgetAcrossTerms(t *testing.T) {
	var body strings.Builder
	for _, term := range []string{"اول", "دوم", "سوم", "آخر"} {
		for range 5 {
			body.WriteString(term + " " + strings.Repeat("ب", 600) + "\n" + strings.Repeat(strings.Repeat("در اطراف", 45)+"\n", 8))
		}
	}
	out := findContext(body.String(), "اول|دوم|سوم|آخر")
	require.Contains(t, out, "آخر")
	require.LessOrEqual(t, len([]rune(out)), 6000)
}
