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
	for i, instance := range []string{"default", "second"} {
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
		request(ts.URL+"/settings?lang="+languages[i], http.StatusOK)
		urls = append(urls, ts.URL)
	}

	target, _ := url.Parse(urls[0])
	names := map[string]bool{}
	for _, cookie := range jar.Cookies(target) {
		names[cookie.Name] = true
	}
	require.Len(t, names, 6, "each instance should have access, refresh and language cookies")
	for _, name := range []string{"access_token", "refresh_token", "agent_lang"} {
		require.True(t, names[name])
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
	request(urls[1]+"/logout", http.StatusSeeOther)
	request(urls[1]+"/api/v1/users", http.StatusUnauthorized)
	request(urls[0]+"/api/v1/users", http.StatusOK)
}
