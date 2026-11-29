package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/onionj/lili-agent/internal/scheduler"
)

// WebSearchTool performs web searches without requiring an API key
type WebSearchTool struct {
	httpClient *http.Client
}

func NewWebSearchTool() *WebSearchTool {
	return &WebSearchTool{
		httpClient: &http.Client{Timeout: 15 * time.Second},
	}
}

func (t *WebSearchTool) Name() string {
	return "web_search"
}

func (t *WebSearchTool) Description() string {
	return "Searches the web for up-to-date information, documentation, news, or general factual answers."
}

func (t *WebSearchTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"query": map[string]any{
				"type":        "string",
				"description": "The search query string",
			},
			"limit": map[string]any{
				"type":        "integer",
				"description": "Maximum number of results to return (default: 5)",
			},
		},
		"required": []string{"query"},
	}
}

type searchArgs struct {
	Query string `json:"query"`
	Limit int    `json:"limit"`
}

type SearchResultItem struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet"`
}

func (t *WebSearchTool) Execute(ctx context.Context, rawArgs json.RawMessage) (any, error) {
	var args searchArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}

	query := strings.TrimSpace(args.Query)
	if query == "" {
		return nil, errors.New("search query cannot be empty")
	}

	limit := args.Limit
	if limit <= 0 || limit > 10 {
		limit = 5
	}

	// Use DuckDuckGo HTML endpoint
	searchURL := fmt.Sprintf("https://html.duckduckgo.com/html/?q=%s", url.QueryEscape(query))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, searchURL, nil)
	if err != nil {
		return nil, err
	}

	req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36")

	resp, err := t.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("search request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("search returned HTTP %d", resp.StatusCode)
	}
	const maxSearchBytes = 512 << 10
	bodyBytes, err := io.ReadAll(io.LimitReader(progressReader{ctx, resp.Body}, maxSearchBytes+1))
	if err != nil {
		return nil, err
	}
	if len(bodyBytes) > maxSearchBytes {
		return nil, errors.New("search response exceeds the size limit")
	}

	htmlContent := string(bodyBytes)
	results := parseDuckDuckGoHTML(htmlContent, limit)

	if len(results) == 0 {
		return map[string]any{
			"query":   query,
			"results": []SearchResultItem{},
			"message": "No direct search results found.",
		}, nil
	}

	return map[string]any{
		"query":   query,
		"count":   len(results),
		"results": results,
	}, nil
}

func parseDuckDuckGoHTML(html string, limit int) []SearchResultItem {
	var results []SearchResultItem

	// Simple regex parsing for DDG HTML results
	resultRegex := regexp.MustCompile(`(?s)<a class="result__url"[^>]*href="([^"]+)"[^>]*>.*?<a class="result__snippet"[^>]*>(.*?)</a>`)
	matches := resultRegex.FindAllStringSubmatch(html, limit*2)

	// Fallback to title/snippet extraction
	titleRegex := regexp.MustCompile(`(?s)<a class="result__snippet[^"]*"[^>]*href="([^"]+)"[^>]*>(.*?)</a>`)
	if len(matches) == 0 {
		matches = titleRegex.FindAllStringSubmatch(html, limit)
	}

	cleanHTML := func(s string) string {
		tagRegex := regexp.MustCompile(`<[^>]*>`)
		s = tagRegex.ReplaceAllString(s, "")
		s = strings.ReplaceAll(s, "&amp;", "&")
		s = strings.ReplaceAll(s, "&lt;", "<")
		s = strings.ReplaceAll(s, "&gt;", ">")
		s = strings.ReplaceAll(s, "&quot;", "\"")
		s = strings.ReplaceAll(s, "&#39;", "'")
		return strings.TrimSpace(s)
	}

	for _, m := range matches {
		if len(m) >= 3 {
			link := m[1]
			// Unescape DDG redirect url
			if strings.Contains(link, "uddg=") {
				if u, err := url.Parse(link); err == nil {
					if target := u.Query().Get("uddg"); target != "" {
						link = target
					}
				}
			}
			snippet := cleanHTML(m[2])
			if snippet != "" {
				results = append(results, SearchResultItem{
					Title:   snippet,
					URL:     link,
					Snippet: snippet,
				})
			}
		}
		if len(results) >= limit {
			break
		}
	}

	return results
}

// ── WebFetchTool ────────────────────────────────────────────────────────────

type WebFetchTool struct {
	httpClient *http.Client
}

func NewWebFetchTool() *WebFetchTool {
	return &WebFetchTool{
		httpClient: &http.Client{Timeout: 20 * time.Second},
	}
}

func (t *WebFetchTool) Name() string {
	return "fetch_web_page"
}

func (t *WebFetchTool) Description() string {
	return "Fetches and extracts clean readable text and content from a given web URL."
}

func (t *WebFetchTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"url": map[string]any{
				"type":        "string",
				"description": "The URL of the webpage to fetch",
			},
		},
		"required": []string{"url"},
	}
}

func (t *WebFetchTool) Execute(ctx context.Context, rawArgs json.RawMessage) (any, error) {
	var args struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}

	rawURL := strings.TrimSpace(args.URL)
	if !strings.HasPrefix(rawURL, "http://") && !strings.HasPrefix(rawURL, "https://") {
		return nil, errors.New("url must start with http:// or https://")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; LiliAgent/1.0)")

	resp, err := t.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch URL: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP error %d", resp.StatusCode)
	}

	bodyBytes, err := io.ReadAll(io.LimitReader(progressReader{ctx, resp.Body}, 512*1024)) // 512KB max
	if err != nil {
		return nil, err
	}

	content := string(bodyBytes)
	cleanText := extractReadableText(content)

	// Smart truncate to 4000 characters preserving both header and tail
	cleanText = SmartTruncate(cleanText, 4000)

	return map[string]any{
		"url":         rawURL,
		"status_code": resp.StatusCode,
		"content":     cleanText,
	}, nil
}

func extractReadableText(html string) string {
	// Strip script and style blocks
	reScript := regexp.MustCompile(`(?is)<script.*?</script>`)
	html = reScript.ReplaceAllString(html, "")

	reStyle := regexp.MustCompile(`(?is)<style.*?</style>`)
	html = reStyle.ReplaceAllString(html, "")

	// Replace common block elements with newlines
	reBlock := regexp.MustCompile(`(?i)</?(p|div|br|h[1-6]|li|tr)[^>]*>`)
	html = reBlock.ReplaceAllString(html, "\n")

	// Strip remaining HTML tags
	reTags := regexp.MustCompile(`<[^>]*>`)
	text := reTags.ReplaceAllString(html, " ")

	// Normalize spaces
	reSpaces := regexp.MustCompile(`[ \t]+`)
	text = reSpaces.ReplaceAllString(text, " ")

	reNewlines := regexp.MustCompile(`\n{3,}`)
	text = reNewlines.ReplaceAllString(text, "\n\n")

	return strings.TrimSpace(text)
}

type progressReader struct {
	ctx context.Context
	io.Reader
}

func (r progressReader) Read(buffer []byte) (int, error) {
	n, err := r.Reader.Read(buffer)
	if n > 0 {
		scheduler.ReportProgress(r.ctx)
	}
	return n, err
}
