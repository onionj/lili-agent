package embedding

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/onionj/lili-agent/pkg/llm"
)

// Client speaks the OpenAI-compatible embeddings API. Keys belong to one configured endpoint.
type Client struct{ BaseURL, Model, Key string }

func (c Client) Validate() error {
	if !ValidBaseURL(c.BaseURL) || strings.TrimSpace(c.Model) == "" {
		return errors.New("set an HTTP(S) embedding base URL and model")
	}
	return nil
}

func ValidBaseURL(base string) bool {
	u, err := url.Parse(base)
	return err == nil && u.Hostname() != "" && (u.Scheme == "http" || u.Scheme == "https") && u.User == nil && !u.ForceQuery && u.RawQuery == "" && !strings.Contains(base, "#")
}

var httpClient = &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// UsageObserver records a decoded provider response. A nil count means usage was omitted.
type UsageObserver func(context.Context, string, *int64)

// Probe validates one synthetic input using the same response checks as indexing.
func (c Client) Probe(ctx context.Context, observe UsageObserver) (int, error) {
	vectors, err := c.embed(ctx, []string{"connection test"}, observe)
	if err != nil {
		return 0, err
	}
	return len(vectors[0]), nil
}

func (c Client) embed(ctx context.Context, input []string, observe UsageObserver) ([][]float32, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	body, err := json.Marshal(map[string]any{"model": c.Model, "input": input, "encoding_format": "float"})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.BaseURL, "/")+"/embeddings", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.Key != "" {
		req.Header.Set("Authorization", "Bearer "+c.Key)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, HTTPStatusError{Status: resp.StatusCode, RetryAfter: llm.ParseRetryAfter(resp.Header.Get("Retry-After"))}
	}
	var parsed struct {
		Model string
		Usage struct {
			Prompt *int64 `json:"prompt_tokens"`
			Total  *int64 `json:"total_tokens"`
		}
		Data []struct {
			Index     *int
			Embedding []float32
		}
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&parsed); err != nil {
		return nil, err
	}
	if observe != nil {
		tokens := parsed.Usage.Total
		if tokens == nil {
			tokens = parsed.Usage.Prompt
		}
		if tokens != nil && *tokens < 0 {
			tokens = nil
		}
		model := parsed.Model
		if model == "" {
			model = c.Model
		}
		observe(ctx, model, tokens)
	}
	if len(parsed.Data) != len(input) {
		return nil, errors.New("embedding count mismatch")
	}
	out := make([][]float32, len(input))
	for _, r := range parsed.Data {
		if r.Index == nil || *r.Index < 0 || *r.Index >= len(out) || out[*r.Index] != nil || len(r.Embedding) == 0 || len(r.Embedding) != len(parsed.Data[0].Embedding) {
			return nil, errors.New("invalid embedding batch")
		}
		var norm float64
		for _, v := range r.Embedding {
			norm += float64(v) * float64(v)
		}
		if norm == 0 || math.IsInf(norm, 0) || math.IsNaN(norm) {
			return nil, errors.New("invalid embedding norm")
		}
		norm = math.Sqrt(norm)
		for i, v := range r.Embedding {
			r.Embedding[i] = float32(float64(v) / norm)
		}
		out[*r.Index] = r.Embedding
	}
	return out, nil
}

type HTTPStatusError struct {
	Status     int
	RetryAfter time.Duration
}

func (e HTTPStatusError) Error() string {
	return fmt.Sprintf("embedding service returned HTTP %d", e.Status)
}
func safeFailure(err error) string {
	var status HTTPStatusError
	if errors.As(err, &status) {
		return status.Error()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "embedding request timed out"
	}
	return "check the embedding endpoint, model, and vector database"
}
