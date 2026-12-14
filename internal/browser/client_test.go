package browser

import (
	"context"

	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

const testToken = "synthetic-pinchtab-test-access-token"

func TestPublicViewerLinkRequiresHTTPS(t *testing.T) {
	c, err := NewClient("http://browser:9867", testToken, "http://panel.example")
	require.NoError(t, err)
	require.Equal(t, "/browser?session_id=chat-one", c.ViewerURL("chat-one"))
}

func TestViewerLinksForLoopbackAndBindAddresses(t *testing.T) {
	for _, origin := range []string{"http://localhost:9876", "http://[::1]:8085", "https://panel.example"} {
		c, err := NewClient("http://worker", testToken, origin)
		require.NoError(t, err)
		require.Equal(t, origin+"/browser?session_id=chat-one", c.ViewerURL("chat-one"))
	}
	for _, origin := range []string{"https://0.0.0.0:8085", "https://[::]:8085", "http://localhost.example", "https://panel.example/subpath"} {
		c, err := NewClient("http://worker", testToken, origin)
		require.NoError(t, err)
		require.Equal(t, "/browser?session_id=chat-one", c.ViewerURL("chat-one"))
	}
}

func TestClientNeverRelaysWorkerSecretsOrRedirects(t *testing.T) {
	var redirected bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { redirected = true }))
	defer target.Close()
	for _, code := range []int{302, 401, 409, 502} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Location", target.URL)
				w.WriteHeader(code)
				fmt.Fprint(w, testToken)
			}))
			defer ts.Close()
			c, err := NewClient(ts.URL, testToken, "")
			require.NoError(t, err)
			_, err = c.ListSessions(t.Context())
			require.Error(t, err)
			require.NotContains(t, err.Error(), testToken)
			require.False(t, redirected)
		})
	}
	for _, raw := range []string{"file:///tmp/x", "http://someone:password@localhost", "http://localhost/path?secret=1"} {
		_, err := NewClient(raw, testToken, "")
		require.Error(t, err)
		require.NotContains(t, err.Error(), "password")
	}
	_, err := NewClient("http://worker", "", "")
	require.Error(t, err)
	c, err := NewClient("http://worker", testToken, "http://127.0.0.1:8085")
	require.NoError(t, err)
	require.Equal(t, "http://127.0.0.1:8085/browser?session_id=session", c.ViewerURL("session"))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = c.State(ctx, "session")
	require.ErrorIs(t, err, context.Canceled)
}

func TestUnsupportedPrivateTabDoesNotSendURL(t *testing.T) {
	var requests atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1) }))
	defer ts.Close()
	c, err := NewClient(ts.URL, testToken, "")
	require.NoError(t, err)
	_, err = c.Action(t.Context(), "chat-example", Action{Action: "new_tab", URL: "https://site.test", Private: true})
	require.Error(t, err)
	require.Zero(t, requests.Load())
}
