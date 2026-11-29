package tools

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

type searchResponseTransport struct {
	response *http.Response
}

func (t searchResponseTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return t.response, nil
}

func TestWebSearchReportsUnsuccessfulResponses(t *testing.T) {
	tool := NewWebSearchTool()
	tool.httpClient.Transport = searchResponseTransport{response: &http.Response{
		StatusCode: http.StatusServiceUnavailable,
		Body:       io.NopCloser(strings.NewReader("Search is temporarily unavailable")),
	}}

	_, err := tool.Execute(t.Context(), json.RawMessage(`{"query":"rain forecast"}`))

	require.ErrorContains(t, err, "503")
}

func TestWebSearchRejectsOversizedResponses(t *testing.T) {
	tool := NewWebSearchTool()
	tool.httpClient.Transport = searchResponseTransport{response: &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(strings.Repeat(" ", 512*1024+1))),
	}}

	_, err := tool.Execute(t.Context(), json.RawMessage(`{"query":"tea varieties"}`))

	require.ErrorContains(t, err, "size limit")
}
