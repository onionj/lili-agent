package server

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/pkg/logger"
)

func TestMultipartChatUploadsUseHandlerLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	s := &Server{router: gin.New(), env: &envs.Env{}, logger: logger.NewDefault()}
	s.setupMiddleware(true)
	readBody := func(c *gin.Context) {
		if _, err := io.Copy(io.Discard, c.Request.Body); err != nil {
			var sizeError *http.MaxBytesError
			if errors.As(err, &sizeError) {
				c.Status(http.StatusRequestEntityTooLarge)
				return
			}
			c.Status(http.StatusBadRequest)
			return
		}
		c.Status(http.StatusNoContent)
	}
	s.router.POST("/chat/send", readBody)
	s.router.POST("/other", readBody)
	for _, item := range []struct {
		path, contentType string
		want              int
	}{
		{"/chat/send", "multipart/form-data; boundary=fixture", http.StatusNoContent},
		{"/chat/send", "application/x-www-form-urlencoded", http.StatusRequestEntityTooLarge},
		{"/other", "multipart/form-data; boundary=fixture", http.StatusRequestEntityTooLarge},
	} {
		req := httptest.NewRequest(http.MethodPost, item.path, bytes.NewReader(make([]byte, 128<<10)))
		req.Header.Set("Content-Type", item.contentType)
		resp := httptest.NewRecorder()
		s.router.ServeHTTP(resp, req)
		if resp.Code != item.want {
			t.Errorf("%s %s: got %d, want %d", item.path, item.contentType, resp.Code, item.want)
		}
	}
}
