package integration

import (
	"context"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"

	"github.com/onionj/lili-agent/test/testutil"
	"github.com/stretchr/testify/require"
)

func TestDashboardsOnSharedHostKeepSeparateCookies(t *testing.T) {
	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	client := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	request := func(target string, want int) string {
		t.Helper()
		resp, err := client.Get(target)
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, want, resp.StatusCode)
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return string(body)
	}
	t.Setenv("HOST_URL", "http://localhost")
	var urls []string
	languages := []string{"fa", "en"}
	for i, instance := range []string{"default", "default"} {
		t.Setenv("LILI_INSTANCE_NAME", instance)
		ts, db, err := testutil.SetupTestServer()
		require.NoError(t, err)
		t.Cleanup(ts.Close)
		t.Cleanup(func() { _ = db.Close(context.Background()) })
		require.NoError(t, testutil.ResetDBAndRunMigrations(db))
		_, err = testutil.CreateTestUser(db, "operator", "test-password", []string{"admin"})
		require.NoError(t, err)
		cookies, code, err := testutil.Login(ts.URL, "operator", "test-password")
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, code)
		target, err := url.Parse(ts.URL)
		require.NoError(t, err)
		jar.SetCookies(target, cookies)
		saved, err := client.PostForm(ts.URL+"/settings/save", url.Values{"default_language": {languages[i]}, "router_base_url": {"https://example.org/v1"}, "router_api_key": {"fixture"}})
		require.NoError(t, err)
		saved.Body.Close()
		require.Equal(t, http.StatusOK, saved.StatusCode)
		urls = append(urls, ts.URL)
	}

	target, _ := url.Parse(urls[0])
	names := map[string]bool{}
	for _, cookie := range jar.Cookies(target) {
		names[cookie.Name] = true
	}
	require.Len(t, names, 4, "each instance should have separate authentication cookies")
	for _, base := range urls {
		target, err := url.Parse(base)
		require.NoError(t, err)
		for _, name := range []string{"access_token", "refresh_token"} {
			require.True(t, names[name+"_port_"+target.Port()])
		}
	}
	for _, cookie := range jar.Cookies(target) {
		if strings.HasPrefix(cookie.Name, "access_token_") {
			jar.SetCookies(target, []*http.Cookie{{Name: cookie.Name, Path: "/", MaxAge: -1}})
		}
	}
	for i, base := range urls {
		request(base+"/api/v1/users", http.StatusOK)
		require.Contains(t, request(base+"/settings", http.StatusOK), `<html lang="`+languages[i]+`"`)
	}
	resp, err := client.PostForm(urls[0]+"/settings/account", url.Values{
		"username": {"operator"}, "current_password": {"test-password"},
		"new_password": {"changed-on-first-panel"}, "confirm_password": {"changed-on-first-panel"},
	})
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusSeeOther, resp.StatusCode)
	request(urls[0]+"/api/v1/users", http.StatusUnauthorized)
	request(urls[1]+"/api/v1/users", http.StatusOK)
	cookies, code, err := testutil.Login(urls[0], "operator", "changed-on-first-panel")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, code)
	jar.SetCookies(target, cookies)
	request(urls[1]+"/logout", http.StatusSeeOther)
	request(urls[1]+"/api/v1/users", http.StatusUnauthorized)
	request(urls[0]+"/api/v1/users", http.StatusOK)
}
