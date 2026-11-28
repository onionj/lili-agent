package httpclient

import (
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/onionj/lili-agent/pkg/logger"
)

// Static compile-time check to ensure Client implements the ClientI interface.
var _ ClientI = (*Client)(nil)

// Client handles HTTP requests with structured logging.
type Client struct {
	httpClient         *http.Client
	httpClientInsecure *http.Client
	logger             *logger.Logger
}

// NewClient creates a new HTTP client.
func NewClient(httpClient *http.Client, logger *logger.Logger) (*Client, error) {
	if httpClient == nil {
		return nil, errors.New("NewClient: httpClient must not be nil")
	}
	if logger == nil {
		return nil, errors.New("NewClient: logger must not be nil")
	}

	// Create an insecure client by cloning the transport
	var insecureTransport *http.Transport
	if httpClient.Transport != nil {
		if t, ok := httpClient.Transport.(*http.Transport); ok {
			insecureTransport = t.Clone()
		} else {
			insecureTransport = &http.Transport{}
		}
	} else {
		insecureTransport = &http.Transport{}
	}

	// Disable TLS verification
	if insecureTransport.TLSClientConfig == nil {
		insecureTransport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	} else {
		insecureTransport.TLSClientConfig.InsecureSkipVerify = true
	}

	httpInsecure := &http.Client{
		Timeout:   httpClient.Timeout,
		Transport: insecureTransport,
	}

	return &Client{
		httpClient:         httpClient,
		httpClientInsecure: httpInsecure,
		logger:             logger,
	}, nil
}

// Send performs an HTTP request and optionally logs it with the structured logger.
func (c *Client) Send(ctx *gin.Context, method, url string, body io.Reader, headers http.Header, shouldLog bool, insecure bool) (*http.Response, error) {
	if method == "" || url == "" {
		return nil, errors.New("method and url are required")
	}

	startTime := time.Now()
	var client *http.Client
	if insecure {
		client = c.httpClientInsecure
	} else {
		client = c.httpClient
	}

	req, err := http.NewRequest(method, url, body)
	if err != nil {
		return nil, err
	}

	if headers != nil {
		req.Header = headers.Clone()
	}

	resp, err := client.Do(req)
	duration := time.Since(startTime)

	if shouldLog && c.logger != nil {
		statusCode := 0
		if resp != nil {
			statusCode = resp.StatusCode
		}
		c.logger.Info("HTTP request sent", map[string]any{
			"method":      method,
			"url":         url,
			"status_code": statusCode,
			"duration_ms": duration.Milliseconds(),
			"insecure":    insecure,
			"error":       err,
		})
	}

	return resp, err
}
