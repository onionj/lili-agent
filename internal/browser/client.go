// Package browser connects Lili to a configurable browser provider.
package browser

import (
	"context"
	"errors"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"

	"github.com/google/uuid"
)

type Client struct {
	controlChanges sync.Map
	scheduledRuns  sync.Map // runtime ID -> context.CancelCauseFunc
	connection     func() (string, string)
	public         string
	Provider
}

type Point struct {
	Clicked bool    `json:"clicked,omitempty"`
	X       float64 `json:"x"`
	Y       float64 `json:"y"`
}

type Checkout struct {
	Origin   string `json:"origin"`
	Amount   string `json:"amount"`
	Currency string `json:"currency"`
}
type Tab struct {
	Private bool   `json:"private,omitempty"`
	Icon    string `json:"icon,omitempty"`
	ID      string `json:"id"`
	Title   string `json:"title"`
	Host    string `json:"host"`
	Active  bool   `json:"active"`
}

type ScheduledView struct {
	Name    string `json:"name,omitempty"`
	Session string `json:"session"`
	Origin  string `json:"origin,omitempty"`
}

type State struct {
	Blank             bool              `json:"blank,omitempty"`
	Download          *DownloadProgress `json:"download,omitempty"`
	ViewportWidth     float64           `json:"viewport_width,omitempty"`
	ViewportHeight    float64           `json:"viewport_height,omitempty"`
	IdleOverride      *int              `json:"idle_override,omitempty"`
	Profile           *Profile          `json:"profile,omitempty"`
	AddressGeneration string            `json:"address_generation,omitempty"`
	ScheduledViews    []ScheduledView   `json:"scheduled_views,omitempty"`
	PrivateTabs       bool              `json:"private_tabs,omitempty"`
	TabLimit          int               `json:"tab_limit,omitempty"`
	ManualTabs        bool              `json:"manual_tabs,omitempty"`
	Pathname          string            `json:"pathname,omitempty"`
	CanGoBack         bool              `json:"can_go_back,omitempty"`
	Tabs              []Tab             `json:"tabs,omitempty"`
	Payment           *Checkout         `json:"payment,omitempty"`
	Target            *Point            `json:"target,omitempty"`
	CanSaveLogin      bool              `json:"can_save_login"`
	LoginSaved        bool              `json:"login_saved"`
	SavedOrigin       string            `json:"saved_origin,omitempty"`
	Origin            string            `json:"origin,omitempty"`
	State             string            `json:"state"`
	BrowserID         string            `json:"browser_id,omitempty"`
	Generation        string            `json:"generation,omitempty"`
}

type FormField struct {
	Ref  string `json:"ref"`
	Text string `json:"text"`
}
type Action struct {
	Width         int         `json:"width,omitempty"`
	Height        int         `json:"height,omitempty"`
	Mode          string      `json:"mode,omitempty"`
	Selector      string      `json:"selector,omitempty"`
	X             *int        `json:"x,omitempty"`
	Y             *int        `json:"y,omitempty"`
	Script        string      `json:"script,omitempty"`
	Private       bool        `json:"private,omitempty"`
	Temporary     bool        `json:"temporary,omitempty"`
	Viewport      string      `json:"viewport,omitempty"`
	Accept        *bool       `json:"accept,omitempty"`
	ColorScheme   string      `json:"color_scheme,omitempty"`
	ReducedMotion string      `json:"reduced_motion,omitempty"`
	Amount        string      `json:"amount,omitempty"`
	Currency      string      `json:"currency,omitempty"`
	Fields        []FormField `json:"fields,omitempty"`
	Attachment    string      `json:"attachment,omitempty"`
	WorkspaceFile string      `json:"workspace_file,omitempty"`
	Tab           string      `json:"tab,omitempty"`
	Key           string      `json:"key,omitempty"`
	Checked       *bool       `json:"checked,omitempty"`
	TargetRef     string      `json:"target_ref,omitempty"`
	Direction     string      `json:"direction,omitempty"`
	Action        string      `json:"action"`
	URL           string      `json:"url,omitempty"`
	Ref           string      `json:"ref,omitempty"`
	Text          string      `json:"text,omitempty"`
}

type ActionResult struct {
	State
	Text    string `json:"text"`
	Created bool   `json:"created,omitempty"`
}

type Control struct {
	IdleMinutes *int   `json:"idle_minutes,omitempty"`
	Private     bool   `json:"private,omitempty"`
	URL         string `json:"url,omitempty"`
	Tab         string `json:"tab,omitempty"`
	Action      string `json:"action"`
	Generation  string `json:"generation"`
}

type Input struct {
	FrameW     float64  `json:"frameW,omitempty"`
	FrameH     float64  `json:"frameH,omitempty"`
	Action     string   `json:"action"`
	Generation string   `json:"generation"`
	X          float64  `json:"x"`
	Y          float64  `json:"y"`
	ToX        *float64 `json:"to_x,omitempty"`
	ToY        *float64 `json:"to_y,omitempty"`
	DeltaX     float64  `json:"deltaX,omitempty"`
	DeltaY     float64  `json:"deltaY,omitempty"`
	Text       string   `json:"text,omitempty"`
	Key        string   `json:"key,omitempty"`
}

type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return e.Message }

func httpOrigin(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, errors.New("expected an HTTP(S) origin")
	}
	u.Path = ""
	return u, nil
}

func NewClient(workerURL, token, publicURL string) (*Client, error) {
	url, err := NormalizeWorkerURL(workerURL)
	if err != nil || url == "" {
		return nil, errors.New("invalid browser service URL")
	}
	if !ValidToken(token) {
		return nil, errors.New("invalid browser service token")
	}
	return NewRuntimeClient(publicURL, func() (string, string) { return url, token }), nil
}

func NormalizeWorkerURL(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", nil
	}
	u, err := httpOrigin(strings.TrimSpace(raw))
	if err != nil {
		return "", errors.New("invalid browser service URL")
	}
	return u.String(), nil
}

func ValidToken(token string) bool {
	return len(token) >= 32 && !strings.ContainsFunc(token, func(r rune) bool { return r < 33 || r > 126 })
}

func (c *Client) Enabled() bool {
	if c == nil {
		return false
	}
	url, token := c.connection()
	return url != "" && ValidToken(token)
}

func NewRuntimeClient(publicURL string, connection func() (string, string), dataDir ...string) *Client {
	dir := ""
	if len(dataDir) > 0 {
		dir = dataDir[0]
	}
	return NewProviderClient(publicURL, connection, newPinchTab(connection, dir))
}

// NewProviderClient keeps delivery, cancellation and authorization independent of the browser engine.
func NewProviderClient(publicURL string, connection func() (string, string), provider Provider) *Client {
	var public string
	if p, err := httpOrigin(publicURL); err == nil {
		host := p.Hostname()
		ip := net.ParseIP(host)
		local := strings.EqualFold(strings.TrimSuffix(host, "."), "localhost") || ip.IsLoopback()
		if !ip.IsUnspecified() && (p.Scheme == "https" || local) {
			public = p.String()
		}
	}
	return &Client{connection: connection, public: public, Provider: provider}
}

func (c *Client) ViewerURL(session string) string {
	return c.public + "/browser?" + url.Values{"session_id": {session}}.Encode()
}

func failure(status int) *Error {
	switch status {
	case 400:
		return &Error{400, "Invalid browser action or unavailable element. Read the page again."}
	case 404:
		return &Error{404, "This browser session has ended. Open the page again."}
	case 409:
		return &Error{409, "Browser control or page references have changed. Check the current state."}
	case 408:
		return &Error{408, "Timed out waiting for the requested page state."}
	case 429:
		return &Error{429, "The browser service is busy. Try again shortly."}
	default:
		return &Error{502, "Browser service unavailable. Check its address, credentials and browser installation."}
	}
}

// Provider scopes all requests to Lili sessions. The provider owns browser
// handles. Model input must never select a remote profile or instance ID.
type Provider interface {
	Shutdown(context.Context) error
	State(context.Context, string) (State, error)
	Execute(context.Context, string, string, Action) (ActionResult, error)
	Control(context.Context, string, Control) (State, error)
	Input(context.Context, string, Input) (bool, error)
	Frame(context.Context, string, string) ([]byte, error)
	StreamFrames(context.Context, string, string, func(ViewerUpdate) error) error
	ListSessions(context.Context) (Inventory, error)
	Terminate(context.Context, string) error
	ApplyProfile(context.Context, ProfileChange) error
	ClearStorage(context.Context, string, string, string) error
	Capture(context.Context, string, Action) (Capture, error)
	Upload(context.Context, string, string, string, []byte) error
	Supports(string) bool
}

func (c *Client) Control(ctx context.Context, session string, control Control) (State, error) {
	state, err := c.Provider.Control(ctx, session, control)
	if err == nil && (control.Action == "take" || control.Action == "resume") {
		c.noteControl(session, state)
	}
	if err == nil && control.Action == "take" && state.State == "human" {
		if cancel, ok := c.scheduledRuns.Load(session); ok {
			cancel.(context.CancelCauseFunc)(errors.New("scheduled run stopped because the user took its browser tab"))
		}
	}
	return state, err
}

func (c *Client) Action(ctx context.Context, session string, action Action) (ActionResult, error) {
	return c.action(ctx, session, "", action)
}

type scheduledViewKey struct{}

// WithScheduledView associates a run with the originating chat for display only.
func WithScheduledView(ctx context.Context, source, name string) context.Context {
	return context.WithValue(ctx, scheduledViewKey{}, ScheduledView{Session: source, Name: name})
}

// ScheduledAction scopes a saved login to the originating chat. The model
// cannot supply profile_session through Action's JSON schema or decoder.
func (c *Client) ScheduledAction(ctx context.Context, runtime, profile string, action Action) (ActionResult, error) {
	if !strings.HasPrefix(runtime, JobPrefix) || (profile != "" && (!ValidChatSession(profile) || (action.Action != "open" && action.Action != "new_tab"))) {
		return ActionResult{}, errors.New("invalid scheduled browser scope")
	}
	return c.action(ctx, runtime, profile, action)
}

func (c *Client) action(ctx context.Context, session, profile string, action Action) (ActionResult, error) {
	result, err := c.Execute(ctx, session, profile, action)
	if err != nil {
		return ActionResult{}, err
	}
	if result.State.State == "human" && (action.Action == "handoff" || action.Action == "request_payment") {
		c.noteControl(session, result.State)
	}
	return result, nil
}

type ActiveSession struct {
	IdleOverride *int   `json:"idle_override,omitempty"`
	Source       string `json:"source,omitempty"`
	ProfileID    string `json:"profile_id,omitempty"`
	BrowserID    string `json:"browser_id"`
	Session      string `json:"session"`
	State        string `json:"state"`
	Origin       string `json:"origin,omitempty"`
	Busy         bool   `json:"busy"`
}

type SiteUsage struct {
	Site  string `json:"site"`
	Bytes int64  `json:"bytes"`
}

type StoredSession struct {
	Session string      `json:"session"`
	Bytes   int64       `json:"bytes"`
	Sites   []SiteUsage `json:"sites"`
}

const MaxUploadBytes = 4 << 20
const MaxDownloadBytes = 100 << 20

var ErrDownloadLimit = errors.New("download exceeds the allowed size")

// WriteDownload transfers an authorized browser file to dst without buffering it in Lili.
func (c *Client) WriteDownload(ctx context.Context, session string, act Action, dst io.Writer, limit int64) (string, error) {
	if act.Action != "download" || limit <= 0 {
		return "", failure(400)
	}
	limit = min(limit, int64(MaxDownloadBytes))
	if p, ok := c.Provider.(interface {
		writeDownload(context.Context, string, Action, io.Writer, int64) (string, error)
	}); ok {
		return p.writeDownload(ctx, session, act, dst, limit)
	}
	data, err := c.Capture(ctx, session, act)
	if err != nil {
		return "", err
	}
	if int64(len(data.Data)) > limit {
		return "", ErrDownloadLimit
	}
	n, err := dst.Write(data.Data)
	if err == nil && n != len(data.Data) {
		err = io.ErrShortWrite
	}
	return data.Filename, err
}

type Inventory struct {
	Engine          string          `json:"engine,omitempty"`
	Profiles        []Profile       `json:"profiles,omitempty"`
	ProfileRevision int             `json:"profile_revision,omitempty"`
	Used            *int            `json:"used,omitempty"`
	Storage         []StoredSession `json:"storage,omitempty"`
	Capacity        int             `json:"capacity"`
	Sessions        []ActiveSession `json:"sessions"`
}

func (inventory Inventory) UsedSlots() int {
	if inventory.Used != nil {
		return *inventory.Used
	}
	return len(inventory.Sessions)
}

func (c *Client) TrackScheduledRun(runtime string, cancel context.CancelCauseFunc) func() {
	c.scheduledRuns.Store(runtime, cancel)
	return func() { c.scheduledRuns.Delete(runtime) }
}

func (c *Client) Terminate(ctx context.Context, id string) error {
	if uuid.Validate(id) != nil {
		return errors.New("use the browser_id from the active browser list")
	}
	return c.Provider.Terminate(ctx, id)
}

type ViewerUpdate struct {
	JPEG    []byte
	Pointer *Point
}

// Capture keeps binary artifacts out of chat history and tool JSON.
type Capture struct {
	Filename    string `json:"-"`
	Data        []byte `json:"-"`
	Description string
}

func ValidIdleMinutes(minutes int) bool { return minutes >= 0 && minutes <= 525600 }

func (c *Client) SetDefaultIdleMinutes(minutes int) {
	p, ok := c.Provider.(*pinchTab)
	if !ok || !ValidIdleMinutes(minutes) {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.idleMinutes == minutes {
		return
	}
	p.idleMinutes = minutes
	for id, s := range p.sessions {
		if s.idleOverride == nil {
			p.armIdle(id, s)
		}
	}
}

func (c *Client) SetSessionIdleMinutes(ctx context.Context, browserID string, minutes *int) error {
	p, ok := c.Provider.(*pinchTab)
	if !ok || (minutes != nil && !ValidIdleMinutes(*minutes)) {
		return failure(400)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.ready(ctx); err != nil {
		return err
	}
	for id, s := range p.sessions {
		if s.id == browserID {
			s.idleOverride = minutes
			p.armIdle(id, s)
			return nil
		}
	}
	return failure(404)
}
