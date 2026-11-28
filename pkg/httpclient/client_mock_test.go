package httpclient

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

func TestMockClient_Send(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())

	t.Run("mock response", func(t *testing.T) {
		mockClient := NewMockClient()
		mockResp := &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("mocked response")),
		}
		mockClient.MockResponse(http.MethodGet, "http://example.com/test", mockResp)

		resp, err := mockClient.Send(ctx, http.MethodGet, "http://example.com/test", nil, nil, false, false)
		assert.NoError(t, err)
		assert.Equal(t, http.StatusOK, resp.StatusCode)

		body, _ := io.ReadAll(resp.Body)
		assert.Equal(t, "mocked response", string(body))
	})

	t.Run("mock error", func(t *testing.T) {
		mockClient := NewMockClient()
		mockErr := errors.New("mocked error")
		mockClient.MockError(http.MethodPost, "http://example.com/error", mockErr)

		resp, err := mockClient.Send(ctx, http.MethodPost, "http://example.com/error", nil, nil, false, false)
		assert.Nil(t, resp)
		assert.Equal(t, mockErr, err)
	})

	t.Run("default response", func(t *testing.T) {
		mockClient := NewMockClient()

		resp, err := mockClient.Send(ctx, http.MethodGet, "http://example.com/unmocked", nil, nil, false, false)
		assert.NoError(t, err)
		assert.Equal(t, http.StatusNotFound, resp.StatusCode)

		body, _ := io.ReadAll(resp.Body)
		assert.Equal(t, "not found", string(body))
	})

	t.Run("captured request details", func(t *testing.T) {
		mockClient := NewMockClient()
		headers := http.Header{"X-Test": []string{"true"}}
		bodyStr := "request body"

		_, _ = mockClient.Send(ctx, http.MethodPut, "http://example.com/capture", strings.NewReader(bodyStr), headers, false, false)

		assert.Len(t, mockClient.SendRequests, 1)
		req := mockClient.SendRequests[0]

		assert.Equal(t, http.MethodPut, req.Method)
		assert.Equal(t, "http://example.com/capture", req.URL.String())
		assert.Equal(t, "true", req.Header.Get("X-Test"))

		body, _ := io.ReadAll(req.Body)
		assert.Equal(t, bodyStr, string(body))
	})

	t.Run("thread safety and multiple calls", func(t *testing.T) {
		mockClient := NewMockClient()
		mockResp := &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("concurrent")),
		}
		mockClient.MockResponse(http.MethodGet, "http://example.com/concurrent", mockResp)
		var wg sync.WaitGroup
		numRoutines := 10

		wg.Add(numRoutines)
		for range numRoutines {
			go func() {
				defer wg.Done()
				resp, err := mockClient.Send(ctx, http.MethodGet, "http://example.com/concurrent", nil, nil, false, false)
				assert.NoError(t, err)
				if resp != nil {
					body, _ := io.ReadAll(resp.Body)
					assert.Equal(t, "concurrent", string(body))
				}
			}()
		}
		wg.Wait()

		assert.Len(t, mockClient.SendRequests, numRoutines)
	})
}
