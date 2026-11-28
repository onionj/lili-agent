package httpclient

import (
	"bytes"
	"io"
	"net/http"
	"sync"

	"github.com/gin-gonic/gin"
)

// MockClient is a mock implementation of the ClientI for testing purposes.
type MockClient struct {
	mu           sync.Mutex
	mockedResp   map[string]*http.Response
	mockedBodies map[string][]byte
	mockedErr    map[string]error
	SendRequests []*http.Request
}

var _ ClientI = (*MockClient)(nil)

// NewMockClient initializes a new mock client.
func NewMockClient() *MockClient {
	return &MockClient{
		mockedResp:   make(map[string]*http.Response),
		mockedBodies: make(map[string][]byte),
		mockedErr:    make(map[string]error),
	}
}

// Send captures the request and returns a mocked response if one is set.
func (m *MockClient) Send(c *gin.Context, method, url string, body io.Reader, header http.Header, log bool, insecure bool) (*http.Response, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	// Store the request for inspection
	req, _ := http.NewRequest(method, url, body)
	if req != nil {
		req.Header = header
		m.SendRequests = append(m.SendRequests, req)
	}

	key := method + ":" + url
	if err, found := m.mockedErr[key]; found {
		return nil, err
	}
	if resp, found := m.mockedResp[key]; found {
		// Create a new response for each call to ensure the body can be read multiple times.
		newResp := &http.Response{
			StatusCode: resp.StatusCode,
			Header:     resp.Header,
		}
		if bodyBytes, ok := m.mockedBodies[key]; ok {
			newResp.Body = io.NopCloser(bytes.NewBuffer(bodyBytes))
		}
		return newResp, nil
	}

	// Default response if no mock is set
	return &http.Response{
		StatusCode: http.StatusNotFound,
		Body:       io.NopCloser(bytes.NewBufferString("not found")),
	}, nil
}

// MockResponse sets a mock HTTP response for a given method and URL.
func (m *MockClient) MockResponse(method, url string, resp *http.Response) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := method + ":" + url

	if resp.Body != nil {
		bodyBytes, _ := io.ReadAll(resp.Body)
		m.mockedBodies[key] = bodyBytes
		resp.Body.Close()
	}

	// The original body is consumed and closed, so we set it to nil.
	resp.Body = nil
	m.mockedResp[key] = resp
}

// MockError sets a mock error for a given method and URL.
func (m *MockClient) MockError(method, url string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := method + ":" + url
	m.mockedErr[key] = err
}
