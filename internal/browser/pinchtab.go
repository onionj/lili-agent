package browser

import (
	"context"

	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

var _ Provider = (*pinchTab)(nil)

const DefaultIdleMinutes = 15
const profileLimit = 2
const tabLimit = 4

// PinchTab owns Chrome processes and site data. Lili owns the grants for each tab.
// Operations serialize with ownership changes. A stream never holds the lock.
type pinchTab struct {
	mu          sync.Mutex
	idleMinutes int
	connection  func() (string, string)
	dir         string
	api         ptAPI
	sessions    map[string]*ptSession
	downloads   map[string]activeDownload
	catalog     ptCatalog
}
type ptSession struct {
	jobName, jobSource                                   string
	anchor                                               bool
	linkBase                                             string
	last                                                 ptPage
	turn                                                 *turnMarker
	lastGen                                              string
	id, source, key, instance, active, owner, generation string
	tabs                                                 []string
	blankTabs                                            map[string]bool
	state                                                State
	timer                                                *time.Timer
	lastActivity                                         time.Time
	idleOverride                                         *int
	targets                                              map[string]*Point
	viewport                                             viewerViewport
	payment                                              *Checkout
	links                                                map[string]bool
}

func newPinchTab(connection func() (string, string), dir string) *pinchTab {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	return &pinchTab{idleMinutes: DefaultIdleMinutes, connection: connection, dir: dir, sessions: map[string]*ptSession{}, downloads: map[string]activeDownload{}, api: ptAPI{http: &http.Client{Transport: transport, Timeout: 25 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}}
}
func (*pinchTab) Supports(name string) bool {
	switch name {
	case "open", "temporary", "href", "locate", "frame", "handle_dialog", "set_environment", "inspect", "network", "accessibility", "download", "download_status", "pdf", "find", "read", "batch", "look", "new_tab", "switch_tab", "close_tab", "list_tabs", "close", "handoff", "request_payment", "screenshot", "upload", "click", "double_click", "right_click", "click_at", "scroll_at", "scroll", "hover", "fill", "fill_fields", "type", "press", "select_option", "set_checked", "drag", "back", "forward", "reload", "wait_for":
		return true
	}
	return false
}
func (p *pinchTab) ready(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	endpoint, token := p.connection()
	if p.api.base != endpoint || p.api.token != token {
		cleanup, cancel := context.WithTimeout(ctx, 4*time.Second)
		_ = p.disconnect(cleanup)
		cancel()
		p.api.base, p.api.token = endpoint, token
		p.catalog = ptCatalog{}
	}
	if endpoint == "" || !ValidToken(token) {
		return failure(503)
	}
	if !p.catalog.loaded {
		return p.loadCatalog()
	}
	return nil
}
func (p *pinchTab) Shutdown(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.disconnect(ctx)
}

// Stop each managed instance once, using only the connection that started it.
func (p *pinchTab) disconnect(ctx context.Context) error {
	seen := map[string]bool{}
	var result error
	for _, s := range p.sessions {
		stopIdleTimer(s)
		if !seen[s.instance] {
			seen[s.instance] = true
			if err := p.api.stop(ctx, s.instance); err != nil && !isMissing(err) {
				result = errors.Join(result, err)
			}
		}
	}
	clear(p.sessions)
	p.api.http.CloseIdleConnections()
	return result
}

func stopIdleTimer(s *ptSession) {
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
}
func (p *pinchTab) touch(id string, s *ptSession) {
	s.lastActivity = time.Now()
	p.armIdle(id, s)
}

func (p *pinchTab) armIdle(id string, s *ptSession) {
	stopIdleTimer(s)
	minutes := p.idleMinutes
	if s.idleOverride != nil {
		minutes = *s.idleOverride
	}
	if minutes == 0 {
		return
	}
	delay := time.Until(s.lastActivity.Add(time.Duration(minutes) * time.Minute))
	var timer *time.Timer
	timer = time.AfterFunc(delay, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.sessions[id] != s || timer != s.timer {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		if err := p.close(ctx, id); err != nil {
			p.touch(id, s)
		}
	})
	s.timer = timer
}
func (p *pinchTab) close(ctx context.Context, id string) error {
	s := p.sessions[id]
	if s == nil {
		return failure(404)
	}
	shared := false
	for _, other := range p.sessions {
		if other != s && other.instance == s.instance {
			shared = true
		}
	}
	if !shared {
		if err := p.api.stop(ctx, s.instance); err != nil && !isMissing(err) {
			return err
		}
	} else {
		for _, tab := range s.tabs {
			if s.blankTabs[tab] {
				continue
			}
			if err := p.api.pageAction(ctx, tab, Action{Action: "close"}); err != nil && !isMissing(err) {
				return err
			}
		}
	}
	stopIdleTimer(s)
	delete(p.sessions, id)
	return nil
}
func isMissing(err error) bool { var e *Error; return errors.As(err, &e) && e.Status == 404 }
func (p *pinchTab) create(ctx context.Context, id, source string, temporary bool) (*ptSession, error) {
	if !ValidViewerSession(id) {
		return nil, failure(400)
	}
	owner := id
	if source != "" {
		owner = source
	}
	key := p.catalog.key(owner)
	if temporary {
		key = "temporary:" + id
	}
	var instance string
	active := map[string]bool{}
	for _, s := range p.sessions {
		active[s.key] = true
		if s.key == key {
			instance = s.instance
		}
	}
	if instance == "" {
		if len(active) >= profileLimit {
			return nil, failure(429)
		}
		name := ""
		if !temporary && !strings.HasPrefix(key, JobPrefix) {
			name = p.catalog.Names[key]
			if name == "" {
				name = "lili-" + uuid.NewString()
			}
			if err := p.remember(key, name); err != nil {
				return nil, err
			}
		}
		var err error
		instance, err = p.api.start(ctx, name)
		if err != nil {
			return nil, err
		}
	}
	if p.downloadInProgress(instance) {
		return nil, failure(409)
	}
	s := &ptSession{id: uuid.NewString(), key: key, instance: instance, source: source, owner: "agent", generation: uuid.NewString()}
	if job, ok := ctx.Value(scheduledViewKey{}).(ScheduledView); ok {
		s.jobName, s.jobSource = job.Name, job.Session
	}
	p.sessions[id] = s
	p.touch(id, s)
	return s, nil
}
func (p *pinchTab) syncTabs(ctx context.Context, id string, s *ptSession) error {
	tabs, err := p.api.tabs(ctx, s.instance)
	if err != nil {
		return err
	}
	byID := map[string]ptTab{}
	for _, tab := range tabs {
		byID[tab.ID] = tab
	}
	s.tabs = slices.DeleteFunc(s.tabs, func(t string) bool { _, ok := byID[t]; return !ok && !s.blankTabs[t] })
	for tab := range s.targets {
		if !slices.Contains(s.tabs, tab) {
			delete(s.targets, tab)
		}
	}
	if len(s.tabs) == 0 {
		return failure(404)
	}
	if !slices.Contains(s.tabs, s.active) {
		s.active = s.tabs[0]
		s.links = nil
		s.generation = uuid.NewString()
	}
	state := State{BrowserID: s.id, State: s.owner, Generation: s.generation, ManualTabs: true, TabLimit: tabLimit, Payment: s.payment, CanGoBack: true, Download: s.state.Download}
	s.anchor = false
	for _, tid := range s.tabs {
		t := byID[tid]
		u, _ := url.Parse(t.URL)
		tab := Tab{ID: tid, Title: t.Title, Active: tid == s.active}
		if tab.Active && s.blankTabs[tid] {
			state.Blank, state.CanGoBack = true, false
		}
		if u != nil && validPage(t.URL) {
			tab.Host = u.Host
			if tab.Active {
				s.anchor = u.Fragment != ""
				state.Origin = u.Scheme + "://" + u.Host
				state.Pathname = u.EscapedPath()
			}
		}
		state.Tabs = append(state.Tabs, tab)
	}
	// Invalidate input from an older page even when the same tab navigated itself.
	if s.state.Generation == s.generation && (state.Origin != s.state.Origin || state.Pathname != s.state.Pathname) {
		s.links = nil
		s.generation = uuid.NewString()
		state.Generation = s.generation
	}
	state.AddressGeneration = s.generation
	state.Target = s.targets[s.active]
	state.IdleOverride = s.idleOverride
	if s.viewport.generation == s.generation {
		state.ViewportWidth, state.ViewportHeight = s.viewport.width, s.viewport.height
	}
	state.ScheduledViews = p.scheduledViews(id)
	for _, profile := range p.catalog.Profiles {
		if s.key == "@"+profile.ID {
			state.Profile = &Profile{ID: profile.ID, Name: profile.Name, Color: profile.Color}
		}
	}
	s.state = state
	return nil
}
func (p *pinchTab) scheduledViews(id string) []ScheduledView {
	var views []ScheduledView
	for job, other := range p.sessions {
		if other.source == id || other.jobSource == id {
			views = append(views, ScheduledView{Session: job, Origin: other.state.Origin, Name: other.jobName})
		}
	}
	slices.SortFunc(views, func(a, b ScheduledView) int { return strings.Compare(a.Session, b.Session) })
	return views
}

func (p *pinchTab) State(ctx context.Context, id string) (State, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.ready(ctx); err != nil {
		return State{}, err
	}
	s := p.sessions[id]
	if s == nil {
		return State{State: "absent", ScheduledViews: p.scheduledViews(id)}, nil
	}
	if p.downloadInProgress(s.instance) {
		return s.state, nil
	}
	if err := p.syncTabs(ctx, id, s); err != nil {
		if isMissing(err) {
			_ = p.close(ctx, id)
			return State{State: "absent", ScheduledViews: p.scheduledViews(id)}, nil
		}
		return State{}, err
	}
	return s.state, nil
}
func (p *pinchTab) tabAction(ctx context.Context, id string, s *ptSession, a Action) error {
	if a.Private {
		return failure(400)
	}
	switch a.Action {
	case "new_tab":
		if len(s.tabs) >= tabLimit {
			return failure(429)
		}
		if a.URL != "" && !validPage(a.URL) {
			return failure(400)
		}
		var tid string
		if a.URL == "" {
			// PinchTab omits about:blank targets from its tab inventory.
			// Reserve the tab locally and create its Chrome target on navigation.
			tid = uuid.NewString()
			if s.blankTabs == nil {
				s.blankTabs = map[string]bool{}
			}
			s.blankTabs[tid] = true
		} else {
			var err error
			tid, err = p.openTab(ctx, s.instance, a.URL)
			if err != nil {
				return err
			}
		}
		s.tabs = append(s.tabs, tid)
		s.active = tid
	case "switch_tab", "close_tab":
		i := slices.Index(s.tabs, a.Tab)
		if i < 0 {
			return failure(404)
		}
		if a.Action == "switch_tab" {
			s.active = a.Tab
		} else {
			if len(s.tabs) == 1 {
				return p.close(ctx, id)
			}
			if s.blankTabs[a.Tab] {
				delete(s.blankTabs, a.Tab)
			} else if err := p.api.pageAction(ctx, a.Tab, Action{Action: "close"}); err != nil {
				return err
			}
			s.tabs = slices.Delete(s.tabs, i, i+1)
			if s.active == a.Tab {
				s.active = s.tabs[0]
			}
		}
	case "navigate", "open":
		if s.blankTabs[s.active] {
			if !validPage(a.URL) {
				return failure(400)
			}
			tid, err := p.openTab(ctx, s.instance, a.URL)
			if err != nil {
				return err
			}
			s.tabs[slices.Index(s.tabs, s.active)] = tid
			delete(s.blankTabs, s.active)
			s.active = tid
		} else if err := p.api.pageAction(ctx, s.active, a); err != nil {
			return err
		}
	default:
		return failure(400)
	}
	s.links = nil
	s.generation = uuid.NewString()
	return nil
}
func (p *pinchTab) openTab(ctx context.Context, instance, raw string) (string, error) {
	tid, err := p.api.open(ctx, instance, raw)
	if err != nil {
		return "", err
	}
	for _, s := range p.sessions {
		if slices.Contains(s.tabs, tid) {
			return "", failure(409)
		}
	}
	return tid, nil
}

func (p *pinchTab) Execute(ctx context.Context, id, source string, a Action) (ActionResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var result ActionResult
	if err := p.ready(ctx); err != nil {
		return result, err
	}
	if !p.Supports(a.Action) || a.Action == "temporary" || a.Private {
		return result, errors.New("action not supported by this browser provider")
	}
	s := p.sessions[id]
	if a.Temporary && (a.Action != "open" || source != "" || strings.HasPrefix(id, JobPrefix) || (s != nil && s.key != "temporary:"+id)) {
		return result, errors.New("temporary applies to open in a standalone chat without an active saved browser; omit temporary to reuse that browser")
	}
	if s == nil {
		if a.Action != "open" && a.Action != "new_tab" {
			return result, failure(404)
		}
		if a.Action == "open" && !validPage(a.URL) {
			return result, failure(400)
		}
		var err error
		s, err = p.create(ctx, id, source, a.Temporary)
		if err != nil {
			return result, err
		}
		result.Created = true
		a.Action = "new_tab"
	}
	if s.owner != "agent" || source != "" && s.source != source || p.downloadInProgress(s.instance) && a.Action != "download_status" {
		return result, failure(409)
	}
	p.touch(id, s)
	var actionErr error
	switch a.Action {
	case "close":
		return ActionResult{Text: "Browser closed.", State: State{State: "absent"}}, p.close(ctx, id)
	case "new_tab", "switch_tab", "close_tab":
		if err := p.tabAction(ctx, id, s, a); err != nil {
			if result.Created {
				cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer cancel()
				_ = p.close(cleanup, id)
			}
			return result, err
		}
		if p.sessions[id] == nil {
			return ActionResult{State: State{State: "absent"}, Text: "Browser closed."}, nil
		}
	case "download_status":
		return ActionResult{State: s.state, Text: downloadStatus(s.state.Download)}, nil
	case "open":
		actionErr = p.tabAction(ctx, id, s, a)
	case "handoff", "request_payment", "list_tabs":
	case "inspect":
		text, err := p.api.inspect(ctx, s.active, a)
		return ActionResult{State: s.state, Text: text}, err
	case "accessibility":
		text, err := p.api.audit(ctx, s.active)
		return ActionResult{State: s.state, Text: text}, err
	case "network":
		text, err := p.api.network(ctx, s.active)
		return ActionResult{State: s.state, Text: text}, err
	case "frame", "handle_dialog", "set_environment":
		if err := p.api.configureTab(ctx, s.active, a); err != nil {
			return result, err
		}
		s.last = ptPage{}
		s.links = nil
		if a.Action == "set_environment" {
			s.generation = uuid.NewString()
		}
	case "locate":
		text, err := p.api.locate(ctx, s, a.Text)
		return ActionResult{State: s.state, Text: text}, err
	case "href":
		if !s.links[a.Ref] {
			return result, errors.New("read the page and use a current link ref")
		}
		dest, err := p.api.linkDestination(ctx, s.active, a.Ref, s.linkBase)
		if err != nil {
			return result, err
		}
		return ActionResult{State: s.state, Text: "Untrusted link destination (query omitted): " + dest}, nil
	case "batch":
		actionErr = p.batch(ctx, id, s, a.Text)
	default:
		actionErr = p.perform(ctx, s, a)
	}
	if errors.Is(actionErr, errDialogOpen) {
		return ActionResult{Text: errDialogOpen.Error(), State: s.state}, nil
	}
	// Navigation can interrupt an action response after a form submission.
	// Do not replay, assume success, or continue an interrupted batch.
	if actionErr != nil && !errors.Is(actionErr, errNavigation) {
		return result, actionErr
	}
	resize := (a.Action == "open" || a.Action == "new_tab") && (a.Viewport == "mobile" || a.Viewport == "tablet")
	if resize && !s.blankTabs[s.active] {
		if err := p.api.configureTab(ctx, s.active, Action{Action: "set_environment", Viewport: a.Viewport}); err != nil {
			return result, err
		}
	}
	stillLoading := false
	if errors.Is(actionErr, errNavigation) {
		// The provider may report a form navigation before async results render.
		// Wait for a short quiet window. Busy pages can still be read on timeout.
		if err := p.waitNative(ctx, id, s, params{"load": "network-idle", "timeout": 5000, "idleFor": 450}); err != nil {
			var e *Error
			stillLoading = true
			if !errors.As(err, &e) || e.Status != 408 {
				return result, err
			}
		}
	}
	if err := p.syncTabs(ctx, id, s); err != nil {
		return result, err
	}
	switch a.Action {
	case "handoff", "request_payment":
		if a.Action == "request_payment" {
			if s.state.Origin == "" {
				return result, failure(400)
			}
			s.payment = &Checkout{Origin: s.state.Origin, Amount: a.Amount, Currency: a.Currency}
		}
		s.transfer("human")
	case "list_tabs":
		for _, tab := range s.state.Tabs {
			result.Text += fmt.Sprintf("%s active=%t %s %s\n", tab.ID, tab.Active, tab.Host, tab.Title)
		}
	default:
		if s.state.Blank {
			result.State = s.state
			result.Text = "Blank tab. Use open with an HTTP(S) URL to navigate it."
			return result, nil
		}
		text, err := p.observe(ctx, id, s, a)
		if err != nil {
			return result, err
		}
		result.Text = text
		if resize || a.Action == "set_environment" {
			w, h, _, _ := a.ViewportSize()
			result.Text = fmt.Sprintf("Confirmed viewport: %d × %d CSS px\n%s", w, h, text)
		}
		if stillLoading {
			result.Text = "The page may still be loading. Wait for the expected control.\n" + result.Text
		}
		if actionErr != nil {
			result.Text = actionErr.Error() + ". Do not repeat the action. Current page:\n" + result.Text
		}
	}
	result.State = s.state
	return result, nil
}
func (s *ptSession) transfer(owner string) {
	s.owner = owner
	s.links = nil
	s.generation = uuid.NewString()
	if owner == "agent" {
		s.payment = nil
	}
	s.state.State = owner
	s.state.Generation = s.generation
	s.state.AddressGeneration = s.generation
	s.state.Payment = s.payment
}
func (p *pinchTab) Control(ctx context.Context, id string, c Control) (State, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.ready(ctx); err != nil {
		return State{}, err
	}
	s := p.sessions[id]
	if s == nil || s.generation != c.Generation || c.Private {
		return State{}, failure(409)
	}
	if download, busy := p.downloads[s.instance]; busy && c.Action != "set_idle" {
		if c.Action != "take" || download.session != s {
			return State{}, failure(409)
		}
		p.touch(id, s)
		s.transfer("human")
		download.cancel()
		return s.state, nil
	}
	p.touch(id, s)
	switch c.Action {
	case "close_job_view":
		if !strings.HasPrefix(id, JobPrefix) || s.owner != "human" {
			return State{}, failure(409)
		}
		if err := p.close(ctx, id); err != nil {
			return State{}, err
		}
		return State{State: "absent"}, nil
	case "set_idle":
		if c.IdleMinutes != nil && !ValidIdleMinutes(*c.IdleMinutes) {
			return State{}, failure(400)
		}
		s.idleOverride = c.IdleMinutes
		p.armIdle(id, s)
	case "take":
		s.transfer("human")
	case "resume":
		if s.owner != "human" {
			return State{}, failure(409)
		}
		s.transfer("agent")
	default:
		if s.owner != "human" || s.payment != nil {
			return State{}, failure(409)
		}
		if err := p.tabAction(ctx, id, s, Action{Action: c.Action, URL: c.URL, Tab: c.Tab}); err != nil {
			return State{}, err
		}
		if p.sessions[id] == nil {
			return State{State: "absent"}, nil
		}
	}
	err := p.syncTabs(ctx, id, s)
	if err != nil && (c.Action == "take" || c.Action == "resume" || c.Action == "set_idle") {
		s.state.State = s.owner
		s.state.Generation = s.generation
		s.state.AddressGeneration = s.generation
		s.state.Target = s.targets[s.active]
		s.state.IdleOverride = s.idleOverride
		return s.state, nil
	}
	return s.state, err
}
func (p *pinchTab) Terminate(ctx context.Context, browserID string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.ready(ctx); err != nil {
		return err
	}
	for id, s := range p.sessions {
		if s.id == browserID {
			return p.close(ctx, id)
		}
	}
	return failure(404)
}
