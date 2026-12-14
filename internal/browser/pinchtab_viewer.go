package browser

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/jpeg"
	"io"
	"math"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/net/websocket"
)

func (p *pinchTab) authorized(ctx context.Context, id, gen string) (*ptSession, error) {
	if err := p.ready(ctx); err != nil {
		return nil, err
	}
	s := p.sessions[id]
	if s == nil || s.generation != gen {
		return nil, failure(409)
	}
	return s, nil
}

func (p *pinchTab) Input(ctx context.Context, id string, in Input) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	s, err := p.authorized(ctx, id, in.Generation)
	if err != nil || s.owner != "human" || p.downloadInProgress(s.instance) {
		return false, failure(409)
	}
	if len(in.Text) > 8192 || len(in.Key) > 64 {
		return false, failure(400)
	}
	v := params{}
	switch in.Action {
	case "click", "double_click", "move", "scroll", "drag":
		x, y, ok := s.viewport.point(in.Generation, in.X, in.Y, in.FrameW, in.FrameH)
		if !ok {
			return false, failure(409)
		}
		v["x"], v["y"] = x, y
	}
	p.touch(id, s)
	switch in.Action {
	case "back", "forward", "reload":
		return false, p.api.pageAction(ctx, s.active, Action{Action: in.Action})
	case "click":
		v["kind"] = "click"
	case "double_click":
		v["kind"] = "dblclick"
	case "move":
		v["kind"] = "mouse-move"
	case "scroll":
		dx, dy := scrollPixels(in.DeltaX), scrollPixels(in.DeltaY)
		if dx == 0 && dy == 0 {
			return false, nil
		}
		return false, p.api.scrollViewer(ctx, s.instance, s.active, v["x"].(float64), v["y"].(float64), dx, dy)
	case "drag":
		if in.ToX == nil || in.ToY == nil {
			return false, failure(400)
		}
		v["kind"] = "drag"
		x, y, ok := s.viewport.point(in.Generation, *in.ToX, *in.ToY, in.FrameW, in.FrameH)
		if !ok {
			return false, failure(409)
		}
		v["toX"], v["toY"] = x, y
	case "key":
		keys := strings.Split(in.Key, "+")
		mods := 0
		for _, modifier := range keys[:len(keys)-1] {
			mods |= map[string]int{"Control": 2, "Meta": 4, "Shift": 8}[modifier]
		}
		key := keys[len(keys)-1]
		if in.Key == "+" {
			key = "+"
		}
		v = params{"kind": "press", "key": key, "modifiers": mods}
	case "text":
		v = params{"kind": "keyboard-inserttext", "text": in.Text}
	default:
		return false, failure(400)
	}
	err = p.api.command(ctx, s.active, v)
	if errors.Is(err, errNavigation) {
		return false, nil
	}
	return in.Action == "click" && err == nil, err
}

func scrollPixels(delta float64) int {
	return int(math.Round(max(-1500, min(1500, delta))))
}

func (a ptAPI) scrollViewer(ctx context.Context, instance, tab string, x, y float64, dx, dy int) error {
	// PinchTab's wheel fallback scrolls the top-level window. A native
	// Chrome gesture also works in scrollable elements under the pointer.
	native, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if endpoint, _, _, err := a.localChrome(native, instance); err == nil {
		if chrome, err := openChromeSocket(native, endpoint); err == nil {
			defer chrome.conn.Close()
			deadline, _ := native.Deadline()
			_ = chrome.conn.SetReadDeadline(deadline)
			_ = chrome.conn.SetWriteDeadline(deadline)
			if session, err := chrome.attach(tab); err == nil {
				// Don't replay a gesture after dispatch with an uncertain result.
				return chrome.command("Input.synthesizeScrollGesture", session, params{
					"x": x, "y": y, "xDistance": -dx, "yDistance": -dy, "gestureSourceType": "mouse", "speed": 12000,
				}, nil)
			}
		}
	}
	return a.command(ctx, tab, params{"kind": "mouse-wheel", "x": x, "y": y, "deltaX": dx, "deltaY": dy})
}

// PinchTab applies its own scaling to some actions. Send CSS pixels for all
// actions so click, movement, wheel and drag share the same transformation.
type viewerViewport struct {
	generation    string
	width, height float64
}

func (v viewerViewport) point(gen string, x, y, frameW, frameH float64) (float64, float64, bool) {
	if gen != v.generation || frameW <= 0 || frameH <= 0 || x < 0 || y < 0 || x >= frameW || y >= frameH {
		return 0, 0, false
	}
	return x * v.width / frameW, y * v.height / frameH, true
}

func checkJPEG(data []byte) error {
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width > 4096 || cfg.Height > 4096 {
		return failure(502)
	}
	return nil
}
func (a ptAPI) frame(ctx context.Context, tab, scale string) ([]byte, error) {
	return a.captureImage(ctx, tab, scale, Action{})
}
func (a ptAPI) captureImage(ctx context.Context, tab, scale string, act Action) ([]byte, error) {
	path := "/tabs/" + tab + "/screenshot?raw=true&format=jpeg&quality=72&scale=" + scale
	if act.Selector != "" {
		path += "&selector=" + url.QueryEscape(act.Selector)
	} else if act.Mode == "full" {
		path += "&beyondViewport=true"
	} else if act.Mode == "annotated" {
		var result struct{ Base64 []byte }
		if err := a.call(ctx, "/tabs/"+tab+"/screenshot?format=jpeg&quality=65&annotate=true", nil, &result); err != nil {
			return nil, err
		}
		if len(result.Base64) > 2<<20 || checkJPEG(result.Base64) != nil {
			return nil, fmt.Errorf("annotated capture invalid or too large; try a smaller viewport or a cropped screenshot")
		}
		return result.Base64, nil
	}
	b, err := a.send(ctx, "GET", path, nil, 2<<20)
	if err != nil {
		return nil, err
	}
	if err = checkJPEG(b); err != nil {
		return nil, err
	}
	return b, nil
}
func (p *pinchTab) Frame(ctx context.Context, id, gen string) ([]byte, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	s, err := p.authorized(ctx, id, gen)
	if err != nil {
		return nil, err
	}
	if s.viewport.generation == gen {
		data, err := p.api.frame(ctx, s.active, "1")
		var upstream *Error
		if ctx.Err() == nil && errors.As(err, &upstream) && upstream.Status == 502 {
			return p.api.frame(ctx, s.active, "0.33")
		}
		return data, err
	}

	// Capture publishes a reference cache on PinchTab. Retain the full tree
	// while the model owns the tab so the viewer doesn't drop its references.
	path := "/tabs/" + s.active + "/capture?output=inline&format=jpeg&quality=72&withBounds=false&requirePair=true&wait=none"
	if s.owner == "human" {
		path += "&filter=interactive&depth=1"
	} else {
		path += "&filter=all"
	}
	for _, scale := range []string{"1", "0.33"} {
		var result struct {
			Image struct {
				Base64   []byte
				Viewport struct{ W, H float64 }
			}
		}
		if err := p.api.call(ctx, path+"&scale="+scale, nil, &result); err != nil {
			var upstream *Error
			if scale == "1" && ctx.Err() == nil && errors.As(err, &upstream) && upstream.Status == 502 {
				continue
			}
			return nil, err
		}
		image := result.Image
		if len(image.Base64) > 2<<20 || checkJPEG(image.Base64) != nil || image.Viewport.W <= 0 || image.Viewport.H <= 0 {
			continue
		}
		s.viewport = viewerViewport{generation: gen, width: image.Viewport.W, height: image.Viewport.H}
		return image.Base64, nil
	}
	return nil, failure(502)
}

// Retry a failed capture once at lower resolution, only for agent requests.
func (a ptAPI) capture(ctx context.Context, tab string, act Action) ([]byte, error) {
	if act.Action == "pdf" {
		b, err := a.send(ctx, "GET", "/tabs/"+tab+"/pdf?raw=true", nil, 8<<20)
		if err != nil {
			return nil, err
		}
		if !bytes.HasPrefix(b, []byte("%PDF-")) {
			return nil, failure(502)
		}
		return b, nil
	}
	b, err := a.captureImage(ctx, tab, "1", act)
	if e, ok := err.(*Error); !ok || e.Status != 502 || ctx.Err() != nil || act.Mode == "annotated" {
		return b, err
	}
	return a.captureImage(ctx, tab, "0.5", act)
}

func (p *pinchTab) Capture(ctx context.Context, id string, act Action) (Capture, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.ready(ctx); err != nil {
		return Capture{}, err
	}
	s := p.sessions[id]
	if s == nil || s.owner != "agent" {
		return Capture{}, failure(409)
	}
	p.touch(id, s)
	if act.Action == "download" {
		if err := p.syncTabs(ctx, id, s); err != nil {
			return Capture{}, err
		}
		return p.api.download(ctx, s, act)
	}
	if act.Action == "look" && act.Mode == "" {
		result, err := p.api.pair(ctx, s.active, act.Selector)
		if err == nil {
			s.last = ptPage{}
			s.links = nil
			return result, nil
		}
		// Only fall back for unsupported or oversized paired responses.
		if e, ok := err.(*Error); !ok || (e.Status != 404 && e.Status != 502) {
			return Capture{}, err
		}
	}
	data, err := p.api.capture(ctx, s.active, act)
	return Capture{Data: data}, err
}
func (p *pinchTab) Upload(ctx context.Context, id, target, name string, data []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.ready(ctx); err != nil {
		return err
	}
	s := p.sessions[id]
	if s == nil || s.owner != "agent" {
		return failure(409)
	}
	if target == "" || len(target) > 512 || len(data) == 0 || len(data) > MaxUploadBytes || filepath.Base(name) != name {
		return failure(400)
	}
	p.touch(id, s)
	isRef := refID.MatchString(target)
	if !isRef {
		if strings.ContainsAny(target, "()\\") {
			return errors.New("use a simple CSS selector for the file input")
		}
		target = "input[type=file]:is(" + target + ")"
		count, err := p.api.inspect(ctx, s.active, Action{Selector: target, Text: "count"})
		if err != nil {
			return err
		}
		if count != "count=1" {
			return errors.New("upload selector must identify exactly one file input in the active page")
		}
	}
	err := p.api.call(ctx, "/tabs/"+s.active+"/upload", params{"selector": target, "fileNames": []string{name}, "files": [][]byte{data}}, nil)
	if isMissing(err) {
		return errors.New("file input was not found; read the page and use an exact CSS selector for the file input")
	}
	return err
}

// The panel only receives bounded JPEG frames. PinchTab credentials and its
// privileged WebSocket never reach the viewer.
func (p *pinchTab) StreamFrames(ctx context.Context, id, gen string, emit func(ViewerUpdate) error) error {
	p.mu.Lock()
	s, err := p.authorized(ctx, id, gen)
	if err != nil {
		p.mu.Unlock()
		return err
	}
	a, tab, instance := p.api, s.active, s.instance
	p.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 22*time.Second)
	defer cancel()
	endpoint := "ws" + strings.TrimPrefix(a.base, "http") + "/instances/" + instance + "/proxy/screencast?fps=8&quality=65&maxWidth=1280&tabId=" + url.QueryEscape(tab)
	cfg, err := websocket.NewConfig(endpoint, a.base)
	if err != nil {
		return failure(502)
	}
	cfg.Header.Set("Authorization", "Bearer "+a.token)
	conn, err := cfg.DialContext(ctx)
	if err != nil {
		return failure(502)
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	var pointer *Point
	conn.MaxPayloadBytes = 2 << 20
	for {
		var b []byte
		if websocket.Message.Receive(conn, &b) != nil || checkJPEG(b) != nil {
			return failure(502)
		}
		p.mu.Lock()
		current, err := p.authorized(ctx, id, gen)
		var fresh *Point
		if err == nil && current.owner == "agent" {
			fresh = current.targets[current.active]
		}
		p.mu.Unlock()
		if err != nil {
			return err
		}
		if fresh != nil && fresh != pointer {
			if err = emit(ViewerUpdate{Pointer: fresh}); err != nil {
				return err
			}
		}
		pointer = fresh
		if err = emit(ViewerUpdate{JPEG: b}); err != nil {
			return err
		}
	}
}

// A paired capture avoids mixing a screenshot with controls from a subsequent navigation.
func (a ptAPI) pair(ctx context.Context, tab, selector string) (Capture, error) {
	result, err := a.pairAtScale(ctx, tab, selector, "1")
	if e, ok := err.(*Error); ok && e.Status == 502 && ctx.Err() == nil {
		return a.pairAtScale(ctx, tab, selector, "0.5")
	}
	return result, err
}
func (a ptAPI) pairAtScale(ctx context.Context, tab, selector, scale string) (Capture, error) {
	path := "/tabs/" + tab + "/capture?output=inline&format=jpeg&quality=72&filter=interactive&requirePair=true&withBounds=false&scale=" + scale
	if selector != "" {
		path += "&selector=" + url.QueryEscape(selector)
	}
	var body struct {
		Image    struct{ Base64 []byte }
		Snapshot ptSnapshot
		Pairing  struct{ Navigated bool }
	}
	if err := a.call(ctx, path, nil, &body); err != nil {
		return Capture{}, err
	}
	if body.Pairing.Navigated {
		return Capture{}, failure(409)
	}
	img := body.Image.Base64
	if len(img) > 2<<20 || checkJPEG(img) != nil {
		return Capture{}, failure(502)
	}
	page := renderSnapshot(body.Snapshot, "")
	desc := []rune(page.text)
	if len(desc) > 2300 {
		desc = append(desc[:2300], []rune("… [use read for more]")...)
	}
	return Capture{Data: img, Description: "\n" + string(desc)}, nil
}

func (p *pinchTab) writeDownload(ctx context.Context, id string, act Action, dst io.Writer, limit int64) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.ready(ctx); err != nil {
		return "", err
	}
	s := p.sessions[id]
	if s == nil || s.owner != "agent" || p.downloadInProgress(s.instance) {
		return "", failure(409)
	}
	p.touch(id, s)
	if err := p.syncTabs(ctx, id, s); err != nil {
		return "", err
	}
	if act.URL == "" && !s.links[act.Ref] {
		return p.writeButtonDownload(ctx, id, s, act.Ref, dst, limit)
	}
	api, tab := p.api, s.active
	dest, err := api.downloadURL(ctx, s, act)
	if err != nil {
		return "", err
	}
	var name string
	err = p.unlockedRead(ctx, id, s, func() error {
		var transferErr error
		name, transferErr = api.writeDownloadURL(ctx, tab, dest, dst, limit)
		return transferErr
	})
	return name, err
}
