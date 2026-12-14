package browser

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

type downloadMessage struct {
	ID             int
	Method         string
	Params, Result json.RawMessage
	Error          *struct{ Code int }
}

type chromeDevTools struct {
	conn   *websocket.Conn
	nextID int
	events []downloadMessage
}

func openChromeSocket(ctx context.Context, endpoint string) (*chromeDevTools, error) {
	dial := websocket.Dialer{HandshakeTimeout: 4 * time.Second}
	conn, res, err := dial.DialContext(ctx, endpoint, nil)
	if err != nil {
		if res != nil {
			res.Body.Close()
		}
		return nil, errLocalChromeUnavailable
	}
	conn.SetReadLimit(1 << 20)
	return &chromeDevTools{conn: conn}, nil
}

func (c *chromeDevTools) command(method, session string, args params, out any) error {
	c.nextID++
	if err := c.conn.WriteJSON(struct {
		ID      int    `json:"id"`
		Method  string `json:"method"`
		Session string `json:"sessionId,omitempty"`
		Args    params `json:"params"`
	}{c.nextID, method, session, args}); err != nil {
		return err
	}
	for {
		var m downloadMessage
		if err := c.conn.ReadJSON(&m); err != nil {
			return err
		}
		if m.ID == c.nextID {
			if m.Error != nil {
				return errors.New("Chrome rejected the browser operation")
			}
			if out != nil {
				return json.Unmarshal(m.Result, out)
			}
			return nil
		}
		if strings.HasPrefix(m.Method, "Browser.download") && len(c.events) < 128 {
			c.events = append(c.events, m)
		}
	}
}

func (c *chromeDevTools) event(deadline time.Time) (downloadMessage, error) {
	if len(c.events) > 0 {
		m := c.events[0]
		c.events = c.events[1:]
		return m, nil
	}
	_ = c.conn.SetReadDeadline(deadline)
	var m downloadMessage
	err := c.conn.ReadJSON(&m)
	return m, err
}

type downloadFrameTree struct {
	Frame       struct{ ID string }
	ChildFrames []downloadFrameTree
}

func (f downloadFrameTree) contains(id string) bool {
	if id != "" && f.Frame.ID == id {
		return true
	}
	for _, child := range f.ChildFrames {
		if child.contains(id) {
			return true
		}
	}
	return false
}

func (c *chromeDevTools) attach(tab string) (string, error) {
	var target struct{ SessionID string }
	err := c.command("Target.attachToTarget", "", params{"targetId": tab, "flatten": true}, &target)
	return target.SessionID, err
}

func (c *chromeDevTools) tab(tab string) (string, downloadFrameTree, error) {
	var target struct {
		TargetInfo struct{ Type, BrowserContextID string }
	}
	var frames struct{ FrameTree downloadFrameTree }
	if err := c.command("Target.getTargetInfo", "", params{"targetId": tab}, &target); err != nil {
		return "", frames.FrameTree, err
	}
	if target.TargetInfo.Type != "page" {
		return "", frames.FrameTree, errLocalChromeUnavailable
	}
	session, err := c.attach(tab)
	if err != nil {
		return "", frames.FrameTree, err
	}
	err = c.command("Page.getFrameTree", session, params{}, &frames)
	return target.TargetInfo.BrowserContextID, frames.FrameTree, err
}

func validDownloadGUID(guid string) bool {
	id, err := uuid.Parse(guid)
	return err == nil && id.String() == guid
}

func sameButtonDownloadOrigin(origin, raw string) bool {
	u, err := url.Parse(strings.TrimPrefix(raw, "blob:"))
	return err == nil && u.User == nil && u.Hostname() != "" &&
		(u.Scheme == "https" || u.Scheme == "http") && strings.EqualFold(u.Scheme+"://"+u.Host, origin)
}

func collectChromeDownload(ctx context.Context, root *os.Root, guid, filename string, dst io.Writer, limit int64) (string, error) {
	info, err := root.Lstat(guid)
	if err != nil || !info.Mode().IsRegular() {
		return "", errors.New("Chrome did not make the completed download available")
	}
	if info.Size() > limit {
		return "", ErrDownloadLimit
	}
	f, err := root.Open(guid)
	if err != nil {
		return "", err
	}
	defer f.Close()
	r := bufio.NewReader(f)
	prefix, _ := r.Peek(512)
	name := downloadFilename(filename, prefix)
	n, err := io.Copy(dst, io.LimitReader(downloadContextReader{ctx, r}, limit))
	if err != nil {
		return "", err
	}
	if n == limit {
		if _, err := r.ReadByte(); err != io.EOF {
			if err == nil {
				return "", ErrDownloadLimit
			}
			return "", err
		}
	}
	return name, ctx.Err()
}

type downloadContextReader struct {
	ctx context.Context
	io.Reader
}

func (r downloadContextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

func (c *chromeDevTools) receive(ctx context.Context, origin string, frames downloadFrameTree, limit int64, progress func(DownloadProgress), pending *string) (filename string, err error) {
	deadline := time.Now().Add(15 * time.Second)
	for {
		if err = ctx.Err(); err != nil {
			return "", err
		}
		m, err := c.event(deadline)
		if err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			if *pending != "" {
				return "", errors.New("browser download stopped reporting progress")
			}
			return "", errors.New("no download started in this tab after the click; check the page before trying again")
		}
		var e struct {
			GUID, FrameID, URL, SuggestedFilename, State string
			ReceivedBytes, TotalBytes                    int64
		}
		switch m.Method {
		case "Browser.downloadWillBegin":
			if json.Unmarshal(m.Params, &e) != nil || !validDownloadGUID(e.GUID) || !frames.contains(e.FrameID) {
				continue
			}
			if *pending != "" {
				return "", errors.New("the download control started multiple files; use a control for one file")
			}
			*pending = e.GUID
			if !sameButtonDownloadOrigin(origin, e.URL) {
				return "", errors.New("the browser download came from a different origin")
			}
			filename = e.SuggestedFilename
			deadline = time.Now().Add(45 * time.Second)
			progress(DownloadProgress{State: "receiving"})
		case "Browser.downloadProgress":
			if *pending == "" || json.Unmarshal(m.Params, &e) != nil || e.GUID != *pending {
				continue
			}
			if e.ReceivedBytes > limit || e.TotalBytes > limit {
				return "", ErrDownloadLimit
			}
			progress(DownloadProgress{State: "receiving", Received: e.ReceivedBytes, Total: e.TotalBytes})
			switch e.State {
			case "completed":
				return filename, nil
			case "canceled":
				return "", errors.New("Chrome canceled the download")
			}
			deadline = time.Now().Add(45 * time.Second)
		}
	}
}

func (c *chromeDevTools) cancelDownload(deadline time.Time, contextID, guid string) {
	args := params{"guid": guid}
	if contextID != "" {
		args["browserContextId"] = contextID
	}
	if err := c.command("Browser.cancelDownload", "", args, nil); err != nil {
		return
	}
	for {
		m, err := c.event(deadline)
		if err != nil {
			return
		}
		var status struct{ GUID, State string }
		if m.Method == "Browser.downloadProgress" && json.Unmarshal(m.Params, &status) == nil &&
			status.GUID == guid && (status.State == "canceled" || status.State == "completed") {
			return
		}
	}
}
