package browser

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
	"time"
)

var errButtonDownloadUnavailable = errors.New("button downloads require a local managed PinchTab with downloads enabled and its profiles directory accessible")

type DownloadProgress struct {
	State    string `json:"state"`
	Received int64  `json:"received_bytes"`
	Total    int64  `json:"total_bytes,omitempty"`
}

type activeDownload struct {
	session *ptSession
	cancel  context.CancelFunc
}

func (p *pinchTab) downloadInProgress(instance string) bool {
	_, active := p.downloads[instance]
	return active
}

func downloadStatus(status *DownloadProgress) string {
	if status == nil {
		return "No button download in this browser session."
	}
	return fmt.Sprintf("Browser download: %s (%d bytes received).", status.State, status.Received)
}

func (p *pinchTab) writeButtonDownload(ctx context.Context, id string, s *ptSession, ref string, dst io.Writer, limit int64) (name string, err error) {
	target, ok := s.last.targets[ref]
	if !refID.MatchString(ref) || !ok || s.lastGen != s.generation ||
		target.role != "button" || target.disabled || target.end > s.last.shownBytes {
		return "", errors.New("read the page and use the current ref of the visible download button or direct file link")
	}
	if !validPage(s.state.Origin) {
		return "", errButtonDownloadUnavailable
	}
	origin, api, tab := s.state.Origin, p.api, s.active
	point := api.targetPoint(ctx, tab, Action{Action: "click", Ref: ref})
	if point == nil {
		return "", errors.New("the download control is no longer visible; read the page before continuing")
	}
	setup, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	endpoint, spoolDir, effectiveLimit, err := p.api.downloadSocket(setup, s.instance, limit)
	if err != nil {
		return "", err
	}
	chrome, err := openChromeSocket(setup, endpoint)
	if err != nil {
		return "", err
	}
	defer chrome.conn.Close()
	deadline, _ := setup.Deadline()
	_ = chrome.conn.SetReadDeadline(deadline)
	_ = chrome.conn.SetWriteDeadline(deadline)
	contextID, frames, err := chrome.tab(s.active)
	if err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(spoolDir, "lili-chrome-download-")
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(tmp)) }()
	profileInfo, err := os.Stat(spoolDir)
	if err != nil {
		return "", err
	}
	owner := profileInfo.Sys().(*syscall.Stat_t)
	if int(owner.Uid) != os.Geteuid() {
		// In host mode Lili can run as root while Chrome uses a dedicated account.
		if os.Geteuid() != 0 {
			return "", errButtonDownloadUnavailable
		}
		if err := os.Chown(tmp, int(owner.Uid), int(owner.Gid)); err != nil {
			return "", err
		}
	}
	root, err := os.OpenRoot(tmp)
	if err != nil {
		return "", err
	}
	defer root.Close()

	behavior := params{"behavior": "allowAndName", "downloadPath": tmp, "eventsEnabled": true}
	reset := params{"behavior": "default", "eventsEnabled": false}
	if contextID != "" {
		behavior["browserContextId"], reset["browserContextId"] = contextID, contextID
	}
	var pending string
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		deadline, _ := cleanup.Deadline()
		_ = chrome.conn.SetReadDeadline(deadline)
		_ = chrome.conn.SetWriteDeadline(deadline)
		if pending != "" && err != nil {
			chrome.cancelDownload(deadline, contextID, pending)
		}
		resetErr := chrome.command("Browser.setDownloadBehavior", "", reset, nil)
		_ = chrome.conn.Close()
		if resetErr != nil {
			// A timed-out read can invalidate the original socket.
			restoreDownloadPolicy(endpoint, contextID, pending, reset, err != nil)
		}
	}()
	if err := chrome.command("Browser.setDownloadBehavior", "", behavior, nil); err != nil {
		return "", err
	}
	cancel()
	ctx, stopDownload := context.WithCancel(ctx)
	defer stopDownload()
	p.downloads[s.instance] = activeDownload{session: s, cancel: stopDownload}
	s.state.Download = &DownloadProgress{State: "waiting"}
	defer func() {
		delete(p.downloads, s.instance)
		done := *s.state.Download
		done.State = "complete"
		if err != nil {
			done.State = "failed"
		}
		s.state.Download = &done
	}()
	if s.targets == nil {
		s.targets = make(map[string]*Point)
	}
	s.targets[tab], s.state.Target = point, point
	err = p.unlockedRead(ctx, id, s, func() error {
		// Coordinates use PinchTab's single native click path. The ref-based
		// path can retry the click if Chrome is slow to acknowledge it.
		clickCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		clickErr := api.command(clickCtx, tab, params{"kind": "click", "x": point.X, "y": point.Y})
		cancel()
		if errors.Is(clickErr, errDialogOpen) {
			return clickErr
		}
		stop := context.AfterFunc(ctx, func() { _ = chrome.conn.Close() })
		defer stop()
		filename, receiveErr := chrome.receive(ctx, origin, frames, effectiveLimit, func(status DownloadProgress) {
			p.mu.Lock()
			if p.sessions[id] == s && status.Received > s.state.Download.Received {
				p.touch(id, s)
			}
			s.state.Download = &status
			p.mu.Unlock()
		}, &pending)
		if receiveErr == nil {
			name, receiveErr = collectChromeDownload(ctx, root, pending, filename, dst, effectiveLimit)
		}
		if errors.Is(receiveErr, ErrDownloadLimit) && effectiveLimit < limit {
			return fmt.Errorf("download exceeds the PinchTab limit of %d bytes", effectiveLimit)
		}
		return receiveErr
	})
	return name, err
}

func restoreDownloadPolicy(endpoint, contextID, pending string, reset params, failed bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	chrome, err := openChromeSocket(ctx, endpoint)
	if err != nil {
		return
	}
	defer chrome.conn.Close()
	deadline, _ := ctx.Deadline()
	_ = chrome.conn.SetReadDeadline(deadline)
	_ = chrome.conn.SetWriteDeadline(deadline)
	if failed && pending != "" {
		args := params{"guid": pending}
		if contextID != "" {
			args["browserContextId"] = contextID
		}
		_ = chrome.command("Browser.cancelDownload", "", args, nil)
	}
	_ = chrome.command("Browser.setDownloadBehavior", "", reset, nil)
}
