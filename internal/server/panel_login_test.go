package server

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/database"
	"github.com/onionj/lili-agent/internal/types"
	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/stretchr/testify/require"
)

func TestPanelLoginWithAndWithoutCaptcha(t *testing.T) {
	for _, tc := range []struct {
		name    string
		captcha bool
		tls     bool
	}{
		{"HTTP with CAPTCHA", true, false},
		{"HTTP without CAPTCHA", false, false},
		{"HTTPS with CAPTCHA", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			data := t.TempDir()
			env := &envs.Env{
				DataDir:          data,
				WorkspaceDir:     filepath.Join(data, "workspace"),
				InitialAdminUser: "test-admin",
				InitialAdminPass: "test-only-admin-password",
				JWTSecret:        "test-only-signing-key-at-least-32-bytes",
				CaptchaEnabled:   tc.captcha,
			}
			db, err := database.New(ctx, filepath.Join(data, "lili.db"))
			require.NoError(t, err)
			defer db.Close(ctx)
			log := logger.NewDefault()
			_, err = database.NewMigrationManager(db.SQL, log).RunMigrations(ctx, env)
			require.NoError(t, err)
			cache := database.NewCacheManager()
			defer cache.Close()
			s, err := New(env, db, cache, log, true)
			require.NoError(t, err)
			ts := httptest.NewUnstartedServer(s.GetRouter())
			if tc.tls {
				ts.StartTLS()
			} else {
				ts.Start()
			}
			defer ts.Close()
			client := ts.Client()
			client.Jar, err = cookiejar.New(nil)
			require.NoError(t, err)
			client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

			resp, err := client.Get(ts.URL + "/login")
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, resp.StatusCode)
			require.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
			body := readPanelBody(t, resp)
			require.Contains(t, body, "<style>")
			require.NotContains(t, body, `rel="stylesheet"`)
			require.Contains(t, body, `href="/static/favicon.svg"`)
			resp, err = client.Get(ts.URL + "/static/favicon.svg")
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, resp.StatusCode)
			require.Contains(t, readPanelBody(t, resp), "<svg")

			form := url.Values{"username": {env.InitialAdminUser}, "password": {env.InitialAdminPass}}
			if tc.captcha {
				require.Contains(t, body, "data:image/png;base64,")
				challengeID := regexp.MustCompile(`name="captcha_id" value="([^"]+)"`)
				first := challengeID.FindStringSubmatch(body)
				require.Len(t, first, 2)
				form.Set("captcha_id", first[1])
				form.Set("captcha_answer", "not a code")
				resp, err = client.PostForm(ts.URL+"/login", form)
				require.NoError(t, err)
				require.Equal(t, http.StatusUnprocessableEntity, resp.StatusCode)
				require.Empty(t, resp.Cookies())
				body = readPanelBody(t, resp)
				require.Contains(t, body, "incorrect or expired")
				second := challengeID.FindStringSubmatch(body)
				require.Len(t, second, 2)
				require.NotEqual(t, first[1], second[1])
				answer, err := cache.Get(ctx, fmt.Sprintf(string(types.CacheKeyCaptcha), second[1]))
				require.NoError(t, err)
				form.Set("captcha_id", second[1])
				form.Set("captcha_answer", answer)
			} else {
				require.NotContains(t, body, "captcha_answer")
			}

			resp, err = client.PostForm(ts.URL+"/login", form)
			require.NoError(t, err)
			defer resp.Body.Close()
			require.Equal(t, http.StatusSeeOther, resp.StatusCode)
			require.Equal(t, "/", resp.Header.Get("Location"))
			require.Len(t, resp.Cookies(), 2)
			for _, cookie := range resp.Cookies() {
				require.Equal(t, tc.tls, cookie.Secure)
				require.True(t, cookie.HttpOnly)
				require.Equal(t, http.SameSiteStrictMode, cookie.SameSite)
			}
			resp, err = client.Get(ts.URL + "/settings")
			require.NoError(t, err)
			defer resp.Body.Close()
			require.Equal(t, http.StatusOK, resp.StatusCode)
		})
	}
}

func readPanelBody(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return string(body)
}

func TestIndependentPanelLogins(t *testing.T) {
	ctx := t.Context()
	data := t.TempDir()
	cfg := &envs.Env{DataDir: data, WorkspaceDir: filepath.Join(data, "workspace"), InitialAdminUser: "test-user", InitialAdminPass: "local-test-password", JWTSecret: "local-only-test-signing-key", MaxLoginSessions: 2}
	db, err := database.New(ctx, filepath.Join(data, "lili.db"))
	require.NoError(t, err)
	defer db.Close(ctx)
	log := logger.NewDefault()
	_, err = database.NewMigrationManager(db.SQL, log).RunMigrations(ctx, cfg)
	require.NoError(t, err)
	router := func() http.Handler {
		cache := database.NewCacheManager()
		t.Cleanup(func() { _ = cache.Close() })
		s, err := New(cfg, db, cache, log, true)
		require.NoError(t, err)
		return s.GetRouter()
	}
	handler := router()
	login := func() []*http.Cookie {
		form := url.Values{"username": {cfg.InitialAdminUser}, "password": {cfg.InitialAdminPass}}
		r := httptest.NewRequest("POST", "/login", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		require.Equal(t, 303, w.Code)
		return w.Result().Cookies()
	}
	get := func(path string, cookies []*http.Cookie, code int) []*http.Cookie {
		r := httptest.NewRequest("GET", path, nil)
		for _, c := range cookies {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		require.Equal(t, code, w.Code)
		return w.Result().Cookies()
	}
	a, b := login(), login()
	t.Run("returning via an external chat link preserves Strict cookies", func(t *testing.T) {
		for _, path := range []string{"/", "/chat", "/chat?session_id=chat-sample&next=https://outside.invalid"} {
			r := httptest.NewRequest(http.MethodGet, path, nil)
			r.Header.Set("Sec-Fetch-Site", "cross-site")
			r.Header.Set("Sec-Fetch-Dest", "document")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			require.Equal(t, http.StatusOK, w.Code)
			require.Contains(t, w.Body.String(), "browser-entry.js")
			require.Contains(t, w.Body.String(), `href="`+strings.Split(path, "&")[0]+`"`)
			require.NotContains(t, w.Body.String(), "outside.invalid")
			require.Empty(t, w.Result().Cookies())
			require.Contains(t, w.Header().Get("Cache-Control"), "no-store")
		}
		// The second, same-origin request still requires a valid login.
		require.Empty(t, get("/chat", nil, http.StatusSeeOther))
		require.Empty(t, get("/settings", nil, http.StatusSeeOther))
	})
	get("/settings", a, 200)
	get("/api/v1/users/own", b, 200)
	handler = router() // cold cache, same database
	get("/settings", a, 200)
	c := login()
	get("/settings", a, 303)
	get("/api/v1/users/own", a, 401)
	var refresh []*http.Cookie
	for _, cookie := range b {
		if cookie.Name == "refresh_token" {
			refresh = append(refresh, cookie)
		}
	}
	require.Len(t, refresh, 1)
	renewed := get("/settings", refresh, 200)
	require.Len(t, renewed, 2)
	duplicate := get("/settings", refresh, 200)
	require.Equal(t, renewed, duplicate)
	get("/logout", renewed, 303)
	get("/settings", refresh, 303)
	get("/settings", renewed, 303)
	get("/settings", c, 200)
	user, err := db.Users.GetByUsername(ctx, cfg.InitialAdminUser)
	require.NoError(t, err)
	user.IsActive = false
	require.NoError(t, db.Users.Update(ctx, user))
	user.IsActive = true
	require.NoError(t, db.Users.Update(ctx, user))
	get("/settings", c, 303)

	user.Roles = []string{}
	require.NoError(t, db.Users.Update(ctx, user))
	form := url.Values{"username": {cfg.InitialAdminUser}, "password": {cfg.InitialAdminPass}}
	for _, path := range []string{"/login", "/api/v1/auth/login"} {
		r := httptest.NewRequest("POST", path, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if path != "/login" {
			r = httptest.NewRequest("POST", path, strings.NewReader(fmt.Sprintf(`{"username":%q,"password":%q,"captchaId":"unused","captchaAnswer":"unused"}`, cfg.InitialAdminUser, cfg.InitialAdminPass)))
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if path == "/login" {
			require.Equal(t, http.StatusUnauthorized, w.Code)
			require.Empty(t, w.Result().Cookies())
		} else {
			require.Equal(t, http.StatusOK, w.Code)
			require.NotEmpty(t, w.Result().Cookies())
			for _, target := range []string{"/chat", "/settings", "/memories", "/schedules", "/prompt", "/backup", "/browser?session_id=web-default"} {
				get(target, w.Result().Cookies(), http.StatusForbidden)
			}
		}
	}
}

func TestChangePanelCredentials(t *testing.T) {
	ctx := t.Context()
	data := t.TempDir()
	cfg := &envs.Env{DataDir: data, WorkspaceDir: filepath.Join(data, "workspace"), InitialAdminUser: "test-user", InitialAdminPass: "local-test-password", JWTSecret: "local-only-test-signing-key"}
	db, err := database.New(ctx, filepath.Join(data, "lili.db"))
	require.NoError(t, err)
	defer db.Close(ctx)
	log := logger.NewDefault()
	_, err = database.NewMigrationManager(db.SQL, log).RunMigrations(ctx, cfg)
	require.NoError(t, err)
	cache := database.NewCacheManager()
	defer cache.Close()
	server, err := New(cfg, db, cache, log, true)
	require.NoError(t, err)
	call := func(method, path string, form url.Values, cookies []*http.Cookie, status int) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for _, cookie := range cookies {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		server.GetRouter().ServeHTTP(w, r)
		require.Equal(t, status, w.Code)
		return w
	}
	login := func(name, pass string, status int) []*http.Cookie {
		return call("POST", "/login", url.Values{"username": {name}, "password": {pass}}, nil, status).Result().Cookies()
	}
	const page = "/settings/account"
	first := login(cfg.InitialAdminUser, cfg.InitialAdminPass, 303)
	other := login(cfg.InitialAdminUser, cfg.InitialAdminPass, 303)
	require.Contains(t, call("GET", page, nil, first, 200).Body.String(), cfg.InitialAdminUser)
	form := url.Values{"username": {"renamed"}, "current_password": {"wrong"}}
	require.Contains(t, call("POST", page, form, nil, 401).Body.String(), "Your changes were not saved")
	call("POST", page, form, first, 403)
	form.Set("current_password", cfg.InitialAdminPass)
	occupied, err := db.Users.GetByUsername(ctx, cfg.InitialAdminUser)
	require.NoError(t, err)
	occupied.ID = ""
	occupied.Username = "occupied-name"
	require.NoError(t, db.Users.Create(ctx, occupied))
	form.Set("username", occupied.Username)
	call("POST", page, form, first, 409)
	call("GET", page, nil, other, 200)
	form.Set("username", "renamed")
	require.Equal(t, "/login", call("POST", page, form, first, 303).Header().Get("Location"))
	call("GET", page, nil, other, 303)
	login(cfg.InitialAdminUser, cfg.InitialAdminPass, 401)
	first = login("renamed", cfg.InitialAdminPass, 303)
	form.Set("new_password", "۱۲۳۴۵۶۷")
	form.Set("confirm_password", "۱۲۳۴۵۶۷")
	call("POST", page, form, first, 422)
	form.Set("new_password", "۱۲۳۴۵۶۷۸")
	call("POST", page, form, first, 422)
	form.Set("confirm_password", "۱۲۳۴۵۶۷۸")
	call("POST", page, form, first, 303)
	call("GET", page, nil, first, 303)
	login("renamed", cfg.InitialAdminPass, 401)
	login("renamed", "۱۲۳۴۵۶۷۸", 303)
}
