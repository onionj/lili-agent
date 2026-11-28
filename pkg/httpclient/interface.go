package httpclient

import (
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
)

// ClientI is the interface for an HTTP client.
type ClientI interface {
	Send(c *gin.Context, method string, url string, body io.Reader, header http.Header, log bool, insecure bool) (*http.Response, error)
}
