package tools

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/onionj/lili-agent/internal/browser"
	"github.com/onionj/lili-agent/internal/scheduler"
)

type scheduledBrowserKey struct{}
type scheduledBrowser struct {
	source, runtime string
	profileAllowed  bool
	opened          atomic.Bool
}

// Each run owns its pages and references. Authorized runs use the source chat’s normal profile.
func (t *BrowserTool) ScheduledContext(ctx context.Context, source string) (context.Context, func()) {
	run := scheduler.RunContextFrom(ctx)
	if !browser.ValidChatSession(source) || !browser.ValidChatSession(run.JobID) || len(run.JobID) > 80 {
		return ctx, func() {}
	}
	b := &scheduledBrowser{source: source, runtime: browser.JobPrefix + run.JobID + ":" + uuid.NewString(), profileAllowed: run.AllowBrowserProfile}
	ctx, cancel := context.WithCancelCause(browser.WithScheduledView(ctx, source, run.JobName))
	untrack := t.client.TrackScheduledRun(b.runtime, cancel)
	return context.WithValue(ctx, scheduledBrowserKey{}, b), func() {
		defer cancel(nil)
		defer untrack()
		if !b.opened.Load() {
			return
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		_, _ = t.client.Action(cleanup, b.runtime, browser.Action{Action: "close"})
	}
}

func (t *BrowserTool) scheduledAction(ctx context.Context, source string, raw json.RawMessage) (any, error) {
	run, _ := ctx.Value(scheduledBrowserKey{}).(*scheduledBrowser)
	if run == nil || run.source != source {
		return nil, errors.New("browser access requires an authorized scheduled run")
	}
	act, err := parseBrowserAction(raw)
	if err != nil {
		return nil, err
	}
	if act.Action == "download" {
		return t.browserArtifact(ctx, run.runtime, act)
	}
	switch act.Action {
	case "pdf", "look", "upload", "upload_folder", "screenshot", "record_start", "record_stop", "resume":
		return nil, errors.New("this action requires an interactive chat")
	}
	if act.Action == "request_payment" {
		return nil, errors.New("ask the user to review checkout in an interactive chat")
	}
	if act.Action == "handoff" {
		if !run.profileAllowed {
			return "This schedule has anonymous browser access. Tell the user to recreate it from an authorized chat if it needs a saved sign-in.", nil
		}
		return "This scheduled run needs attention. Tell the user to open the website in the originating chat, take control, sign in in a normal tab. Then run the schedule again.", nil
	}
	profile := ""
	if act.Action == "open" || act.Action == "new_tab" {
		run.opened.Store(true)
		if run.profileAllowed {
			profile = source
		}
	}
	result, err := t.client.ScheduledAction(ctx, run.runtime, profile, act)
	if err != nil {
		return nil, err
	}
	if act.Action == "close" {
		run.opened.Store(false)
		return "Browser closed.", nil
	}
	return result.Text, nil
}
