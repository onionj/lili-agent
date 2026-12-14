package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/browser/browsertest"

	"github.com/onionj/lili-agent/internal/database"
	"github.com/onionj/lili-agent/internal/services"
	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/stretchr/testify/require"
)

func TestViewerLoginReturnAllowsOnlyBrowserDestination(t *testing.T) {
	require.Equal(t, "/browser?session_id=tg%3A-123%3Atopic%3A2", viewerReturn("tg:-123:topic:2"))
	for _, invalid := range []string{"", "//example.test", "abc&next=x", "a\nb", "_lili_job:hidden", "not.valid", strings.Repeat("x", 201)} {
		require.Equal(t, "/", viewerReturn(invalid))
	}
}

func TestBrowserEndpointsRejectUnauthenticatedOrCrossOriginRequests(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		path, method, origin, roles string
		want                        int
	}{
		{"/browser/state?session_id=one", "GET", "", "", 403},
		{"/settings/browser/storage", "POST", "https://elsewhere.test", "admin", 403},
		{"/settings/browser/storage", "POST", "", "viewer", 403},
		{"/settings/browser/profiles", "POST", "https://elsewhere.test", "admin", 403},
		{"/settings/browser/profiles", "POST", "", "viewer", 403},
		{"/settings/browser/profile-chats", "GET", "", "viewer", 403},
		{"/browser/frame?session_id=one", "GET", "https://elsewhere.test", "admin", 403},
		{"/browser/control?session_id=one", "POST", "https://elsewhere.test", "admin", 403},
		{"/browser/input?session_id=one", "POST", "null", "admin", 403},
		{"/browser/control?session_id=one", "POST", "", "admin", 403},
		{"/browser?session_id=one", "GET", "", "viewer", 403},
	} {
		r := gin.New()
		r.Use(func(c *gin.Context) { c.Set("web_roles", []string{tc.roles}) })
		(&WebHandler{}).RegisterRoutes(r)
		request := httptest.NewRequest(tc.method, tc.path, nil)
		if tc.origin != "" {
			request.Header.Set("Origin", tc.origin)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, request)
		require.Equal(t, tc.want, w.Code, tc.path)
		require.Contains(t, w.Header().Get("Cache-Control"), "no-store")
	}
}

func TestViewerForwardsOnlyTheSelectedSessionAndGeneration(t *testing.T) {
	var calls int
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch r.URL.Path {
		case "/frame":
			require.Equal(t, "tg:-42:topic:3", r.URL.Query().Get("session"))
			require.Equal(t, "g1", r.URL.Query().Get("generation"))
			w.Header().Set("Content-Type", "image/jpeg")
			w.Write([]byte{0xff, 0xd8, 0xff, 0xd9})
		case "/control":
			var payload struct{ Action, Session, Generation, Tab, URL string }
			require.NoError(t, json.NewDecoder(r.Body).Decode(&payload))
			require.Equal(t, "tg:-42:topic:3", payload.Session)
			switch payload.Action {
			case "switch_tab", "close_tab":
				require.Equal(t, "g1", payload.Generation)
				require.Equal(t, "tab-2", payload.Tab)
			case "navigate":
				require.Equal(t, "g1", payload.Generation)
				require.Equal(t, "https://example.test/next", payload.URL)
			case "save_login", "new_tab":
				require.Equal(t, "g1", payload.Generation)
			case "forget_login":
				require.Empty(t, payload.Generation)
			default:
				t.Errorf("unexpected control action")
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"state":"absent"}`))
		case "/input":
			var payload map[string]any
			require.NoError(t, json.NewDecoder(r.Body).Decode(&payload))
			require.Equal(t, "tg:-42:topic:3", payload["session"])
			require.Equal(t, "g1", payload["generation"])
			require.Equal(t, "text", payload["action"])
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected worker action")
		}
	}))
	defer worker.Close()
	client, err := browsertest.NewClient(worker.URL, strings.Repeat("x", 32), "")
	require.NoError(t, err)
	h := &WebHandler{}
	h.SetBrowser(client)
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("web_roles", []string{"admin"}) })
	h.RegisterRoutes(r)
	render := func(method, path, body, media string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if method == "POST" {
			req.Header.Set("Origin", "http://example.com")
			req.Header.Set("Content-Type", media)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	suffix := "?session_id=tg%3A-42%3Atopic%3A3"
	page := render("GET", "/browser"+suffix, "", "")
	require.Equal(t, http.StatusOK, page.Code)
	require.Contains(t, page.Body.String(), "browser-viewer.js")
	require.Contains(t, page.Body.String(), "tg:-42:topic:3")
	require.NotContains(t, page.Body.String(), strings.Repeat("x", 32))
	require.NotContains(t, page.Body.String(), worker.URL)
	require.Equal(t, "DENY", page.Header().Get("X-Frame-Options"))
	embed := render("GET", "/browser/embed"+suffix, "", "")
	require.Equal(t, http.StatusOK, embed.Code)
	require.Equal(t, "SAMEORIGIN", embed.Header().Get("X-Frame-Options"))
	require.Contains(t, embed.Header().Get("Content-Security-Policy"), "frame-ancestors 'self'")
	frame := render("GET", "/browser/frame"+suffix+"&generation=g1", "", "")
	require.Equal(t, http.StatusOK, frame.Code)
	require.Equal(t, "image/jpeg", frame.Header().Get("Content-Type"))
	for _, tc := range []struct {
		path, data, media string
		status            int
	}{
		{"/input", `{"session":"different","action":"text","generation":"g1","text":"x"}`, "application/json", 400},
		{"/input", `{"generation":"g1","text":"x"}{}`, "application/json", 400},
		{"/input", `{"action":"text","text":"x"}`, "application/json", 400},
		{"/input", `{"generation":"g1","action":"text","text":"x"}`, "text/plain", 415},
		{"/control", `{"generation":"g1","action":"bad"}`, "application/json", 400},
		{"/control", `{"action":"switch_tab","generation":"g1","tab":"tab-2"}`, "application/json", 200},
		{"/control", `{"action":"switch_tab","generation":"g1"}`, "application/json", 400},
		{"/control", `{"action":"switch_tab","tab":"tab-2"}`, "application/json", 400},
		{"/control", `{"action":"close_tab","generation":"g1","tab":"tab-2"}`, "application/json", 200},
		{"/control", `{"action":"close_tab","generation":"g1"}`, "application/json", 400},
		{"/control", `{"action":"new_tab","generation":"g1"}`, "application/json", 200},
		{"/control", `{"action":"navigate","generation":"g1","url":"https://example.test/next"}`, "application/json", 200},
		{"/control", `{"action":"navigate","generation":"g1"}`, "application/json", 400},
		{"/control", `{"action":"save_login"}`, "application/json", 400},
		{"/control", `{"action":"save_login","generation":"g1"}`, "application/json", 200},
		{"/control", `{"action":"forget_login"}`, "application/json", 200},
		{"/input", `{"generation":"g1","action":"text","text":"x"}`, "application/json", 204},
	} {
		got := render("POST", "/browser"+tc.path+suffix, tc.data, tc.media)
		require.Equal(t, tc.status, got.Code, tc)
	}
	require.Equal(t, 8, calls)
}

func TestViewerTelegramLinkReturnsToTopicAfterPanelLogin(t *testing.T) {
	ctx := t.Context()
	env := &envs.Env{InitialAdminUser: "testadmin", InitialAdminPass: "test-only-credential", JWTSecret: strings.Repeat("x", 32), MaxLoginSessions: 3}
	db, err := database.New(ctx, filepath.Join(t.TempDir(), "viewer.db"))
	require.NoError(t, err)
	defer db.SQL.Close()
	log := logger.NewDefault()
	_, err = database.NewMigrationManager(db.SQL, log).RunMigrations(ctx, env)
	require.NoError(t, err)
	cache := database.NewCacheManager()
	captcha := services.NewCaptchaService(cache, log, false)
	h := NewWebHandler(nil, nil, nil, nil, env, log)
	h.SetAuth(services.NewAuthService(db.Users, db.Roles, cache, captcha, log, env), captcha, db.Users, db.Roles, cache)
	client, err := browsertest.NewClient("http://127.0.0.1:1", strings.Repeat("x", 32), "")
	require.NoError(t, err)
	h.SetBrowser(client)
	router := gin.New()
	h.RegisterRoutes(router)
	run := func(req *http.Request) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	path := "/browser?session_id=tg%3A-42%3Atopic%3A7"
	login := "/login?browser_session=tg%3A-42%3Atopic%3A7"
	external := httptest.NewRequest("GET", path, nil)
	external.Header.Set("Sec-Fetch-Site", "cross-site")
	gate := run(external)
	require.Equal(t, 200, gate.Code)
	require.Contains(t, gate.Body.String(), "browser-entry.js")
	require.Contains(t, gate.Body.String(), login)
	require.Empty(t, gate.Result().Cookies())
	redirect := run(httptest.NewRequest("GET", path, nil))
	require.Equal(t, 303, redirect.Code)
	require.Equal(t, login, redirect.Header().Get("Location"))
	page := run(httptest.NewRequest("GET", login, nil))
	require.Contains(t, page.Body.String(), `action="`+login+`"`)
	submit := func(password string) *httptest.ResponseRecorder {
		form := url.Values{"username": {env.InitialAdminUser}, "password": {password}}
		request := httptest.NewRequest("POST", login, strings.NewReader(form.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return run(request)
	}
	wrong := submit("wrong")
	require.Equal(t, 401, wrong.Code)
	require.Contains(t, wrong.Body.String(), `action="`+login+`"`)
	success := submit(env.InitialAdminPass)
	require.Equal(t, 303, success.Code)
	require.Equal(t, path, success.Header().Get("Location"))
	for _, dest := range []string{login, path} {
		req := httptest.NewRequest("GET", dest, nil)
		for _, cookie := range success.Result().Cookies() {
			req.AddCookie(cookie)
		}
		resp := run(req)
		if dest == login {
			require.Equal(t, path, resp.Header().Get("Location"))
			continue
		}
		require.Equal(t, 200, resp.Code)
		require.Contains(t, resp.Body.String(), "browser-viewer.js")
	}
	require.Equal(t, 401, run(httptest.NewRequest("GET", "/browser/frame?session_id=topic", nil)).Code)
}
