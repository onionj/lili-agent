// Package browsertest maps provider calls to HTTP fixtures for channel and panel tests.
// It is never registered in Lili.
package browsertest

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"

	b "github.com/onionj/lili-agent/internal/browser"
)

type fixture struct {
	b.Provider
	server string
}

func NewClient(endpoint, token, public string) (*b.Client, error) {
	return b.NewProviderClient(public, func() (string, string) { return endpoint, token }, fixture{server: endpoint}), nil
}
func (f fixture) Supports(string) bool { return true }
func (f fixture) call(ctx context.Context, path string, arg, out any) error {
	body, _ := json.Marshal(arg)
	method := "POST"
	if arg == nil {
		method = "GET"
		body = nil
	}
	req, err := http.NewRequestWithContext(ctx, method, f.server+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		return &b.Error{Status: res.StatusCode, Message: "fixture error"}
	}
	if out == nil || res.StatusCode == 204 {
		return nil
	}
	if data, ok := out.(*[]byte); ok {
		*data, err = io.ReadAll(res.Body)
		return err
	}
	return json.NewDecoder(res.Body).Decode(out)
}
func (f fixture) State(ctx context.Context, id string) (s b.State, err error) {
	err = f.call(ctx, "/state?session="+url.QueryEscape(id), nil, &s)
	return
}
func (f fixture) Execute(ctx context.Context, id, source string, a b.Action) (s b.ActionResult, err error) {
	err = f.call(ctx, "/action", struct {
		Session string `json:"session"`
		Source  string `json:"profile_session,omitempty"`
		b.Action
	}{id, source, a}, &s)
	return
}
func (f fixture) Control(ctx context.Context, id string, a b.Control) (s b.State, err error) {
	err = f.call(ctx, "/control", struct {
		Session string `json:"session"`
		b.Control
	}{id, a}, &s)
	return
}
func (f fixture) Input(ctx context.Context, id string, a b.Input) (bool, error) {
	return false, f.call(ctx, "/input", struct {
		Session string `json:"session"`
		b.Input
	}{id, a}, nil)
}
func (f fixture) Frame(ctx context.Context, id, gen string) (s []byte, err error) {
	err = f.call(ctx, "/frame?session="+url.QueryEscape(id)+"&generation="+gen, nil, &s)
	return
}
func (f fixture) Capture(ctx context.Context, id string, act b.Action) (s b.Capture, err error) {
	err = f.call(ctx, "/screenshot?session="+url.QueryEscape(id), nil, &s.Data)
	return
}
func (f fixture) Upload(ctx context.Context, id, ref, name string, data []byte) error {
	return f.call(ctx, "/upload", map[string]any{"session": id, "ref": ref, "name": name, "data": data}, nil)
}
func (f fixture) Terminate(ctx context.Context, id string) error {
	return f.call(ctx, "/terminate", map[string]string{"browser_id": id}, nil)
}
func (f fixture) ClearStorage(ctx context.Context, action, id, site string) error {
	return f.call(ctx, "/clear-storage", map[string]string{"session": id, "site": site}, nil)
}
func (f fixture) ListSessions(ctx context.Context) (s b.Inventory, err error) {
	err = f.call(ctx, "/sessions", nil, &s)
	return
}
