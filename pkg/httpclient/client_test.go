package httpclient

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/onionj/lili-agent/pkg/logger"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupTestClient(handler http.Handler) (*Client, *httptest.Server) {
	server := httptest.NewServer(handler)
	httpClient := &http.Client{}
	testLogger := logger.NewDefault()

	client, _ := NewClient(httpClient, testLogger)
	return client, server
}

func TestClient_Send(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("success - standard request", func(t *testing.T) {
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		})

		client, server := setupTestClient(handler)
		defer server.Close()

		ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
		resp, err := client.Send(ctx, http.MethodGet, server.URL, nil, nil, false, false)

		require.NoError(t, err)
		assert.NotNil(t, resp)
		assert.Equal(t, http.StatusOK, resp.StatusCode)

		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		assert.Equal(t, `{"status":"ok"}`, string(body))
		_ = resp.Body.Close()
	})

	t.Run("success - with headers and body", func(t *testing.T) {
		var receivedHeader string
		var receivedBody string

		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			receivedHeader = r.Header.Get("X-Custom-Header")
			bodyBytes, _ := io.ReadAll(r.Body)
			receivedBody = string(bodyBytes)
			w.WriteHeader(http.StatusCreated)
		})

		client, server := setupTestClient(handler)
		defer server.Close()

		headers := make(http.Header)
		headers.Set("X-Custom-Header", "test-val")
		reqBody := strings.NewReader("payload-data")

		ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
		resp, err := client.Send(ctx, http.MethodPost, server.URL, reqBody, headers, true, false)

		require.NoError(t, err)
		assert.Equal(t, http.StatusCreated, resp.StatusCode)
		assert.Equal(t, "test-val", receivedHeader)
		assert.Equal(t, "payload-data", receivedBody)
		_ = resp.Body.Close()
	})

	t.Run("failure - missing method or url", func(t *testing.T) {
		client, server := setupTestClient(http.NotFoundHandler())
		defer server.Close()

		ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
		_, err := client.Send(ctx, "", server.URL, nil, nil, false, false)
		assert.Error(t, err)

		_, err = client.Send(ctx, http.MethodGet, "", nil, nil, false, false)
		assert.Error(t, err)
	})
}
