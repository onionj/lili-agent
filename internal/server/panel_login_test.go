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
			s, err := New(env, db, cache, log, nil, true)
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
