package release

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReleaseComparison(t *testing.T) {
	for _, test := range []struct {
		version, latest string
		modified        bool
		status          string
	}{
		{"v0.0.9", "v0.0.20", false, "update"}, {"v0.0.20", "v0.0.20", false, "current"},
		{"v1.0.0-rc.1", "v1.0.0", false, "update"}, {"v1.0.1", "v1.0.0", false, "ahead"},
		{"dev", "v1.0.0", false, "development"}, {"v1.0.0", "v1.0.0", true, "development"},
		{"v1.0.0", "", false, "unavailable"},
	} {
		require.Equal(t, test.status, (Build{Version: test.version, Modified: test.modified}).Status(test.latest))
	}
}

func TestLatestReleaseCoalescesAndCachesChecks(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		code             int
	}{
		{"stable", `{"tag_name":"v1.2.3"}`, "v1.2.3", 200},
		{"prerelease", `{"tag_name":"v1.2.4-beta.1","prerelease":true}`, "", 200},
		{"draft", `{"tag_name":"v1.2.4","draft":true}`, "", 200},
		{"invalid", "invalid", "", 200}, {"rate limited", "", "", 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.WriteHeader(tc.code)
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			c := NewChecker()
			c.endpoint = server.URL
			var wg sync.WaitGroup
			results := make(chan string, 8)
			for range cap(results) {
				wg.Go(func() { results <- c.Latest() })
			}
			wg.Wait()
			close(results)
			for tag := range results {
				require.Equal(t, tc.want, tag)
			}
			require.EqualValues(t, 1, calls.Load())
		})
	}
}
