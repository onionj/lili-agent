package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/onionj/lili-agent/internal/middleware"
	"github.com/onionj/lili-agent/internal/types"
	"github.com/onionj/lili-agent/pkg/ratelimit"
	"github.com/onionj/lili-agent/test/testutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAuthErrorEnvelopes(t *testing.T) {
	ts, db, err := testutil.SetupTestServer()
	require.NoError(t, err)
	defer ts.Close()
	defer db.Close(context.Background())
	require.NoError(t, testutil.ResetDBAndRunMigrations(db))

	adminUser, err := testutil.CreateTestUser(db, "env_admin", "adminpass123", []string{"admin"})
	require.NoError(t, err)

	client := &http.Client{}
	do := func(t *testing.T, req *http.Request, wantStatus int, wantCode types.MessageCode) {
		resp, err := client.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, wantStatus, resp.StatusCode)

		var envelope types.APIResponse[any]
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&envelope))
		assert.Equal(t, int(wantCode), envelope.Code)
		assert.NotEmpty(t, envelope.Msg)
	}

	t.Run("NoAuthHeader", func(t *testing.T) {
		req, _ := http.NewRequest("GET", ts.URL+"/api/v1/users", nil)
		do(t, req, http.StatusUnauthorized, types.CodeNotAuthorized)
	})

	t.Run("WrongPassword", func(t *testing.T) {
		_, code, err := testutil.Login(ts.URL, "env_admin", "wrongpass")
		require.NoError(t, err)
		assert.Equal(t, http.StatusUnauthorized, code)
		req, _ := http.NewRequest("GET", ts.URL+"/api/v1/users", nil)
		testutil.Authorize(req, ts.URL, "env_admin", "wrongpass")
		do(t, req, http.StatusUnauthorized, types.CodeNotAuthorized)
	})

	t.Run("InactiveUserLockedOut", func(t *testing.T) {
		adminUser.IsActive = false
		require.NoError(t, db.Users.Update(context.Background(), adminUser))
		defer func() {
			adminUser.IsActive = true
			require.NoError(t, db.Users.Update(context.Background(), adminUser))
		}()

		_, code, err := testutil.Login(ts.URL, "env_admin", "adminpass123")
		require.NoError(t, err)
		assert.Equal(t, http.StatusForbidden, code, "an inactive user must not get a session")
	})
}

func TestRateLimitedWithEnvelope(t *testing.T) {
	cache := testutil.SetupTestCache()
	defer cache.Close()
	router := gin.New()
	router.Use(middleware.SetupRateLimit(testutil.NewTestLogger(), cache, "", map[string][]ratelimit.Limit{
		"GET:/limited": {{Count: 1, Period: time.Minute, KeyPrefix: "test"}},
	}))
	router.GET("/limited", func(c *gin.Context) {
		c.Status(http.StatusNoContent)
	})

	allowed := httptest.NewRecorder()
	router.ServeHTTP(allowed, httptest.NewRequest(http.MethodGet, "/limited", nil))
	require.Equal(t, http.StatusNoContent, allowed.Code)

	blocked := httptest.NewRecorder()
	router.ServeHTTP(blocked, httptest.NewRequest(http.MethodGet, "/limited", nil))
	require.Equal(t, http.StatusTooManyRequests, blocked.Code)
	var envelope types.APIResponse[any]
	require.NoError(t, json.NewDecoder(blocked.Body).Decode(&envelope))
	assert.Equal(t, int(types.CodeTooManyRequests), envelope.Code)
	assert.NotEmpty(t, envelope.Msg)
}
