package browser

import (
	"bytes"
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
)

// Each operation uses an immutable endpoint/token pair, even during reconfiguration.
type ptAPI struct {
	base, token string
	http        *http.Client
}
type ptProfile struct {
	ID, Name  string
	DiskUsage int64
}
type ptInstance struct{ ID, ProfileID, Status string }
type ptTab struct{ ID, TabID, URL, Title string }
type ptSnapshot struct {
	URL, Title string
	Truncated  bool
	Nodes      []struct {
		Ref, Role, Name, Checked string
		Disabled, Hidden         bool
		Depth                    int
	}
}
type params map[string]any

var errDialogOpen = errors.New("JavaScript dialog open. Do not repeat the action. Use handle_dialog with accept true or false and optional prompt text.")
var errNavigation = errors.New("navigation detected; verify the destination before continuing")
var errActionFailed = errors.New("browser action failed; verify the outcome, then inspect target visibility and enabled state. For keyboard controls try Enter only if unchanged")
var remoteID = regexp.MustCompile("^[a-zA-Z0-9_-]{1,128}$")
var refID = regexp.MustCompile("^e[0-9]{1,9}$")

func (a ptAPI) request(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var input io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, failure(400)
		}
		input = bytes.NewReader(b)
	}
	r, err := http.NewRequestWithContext(ctx, method, a.base+path, input)
	if err != nil {
		return nil, failure(400)
	}
	r.Header.Set("Authorization", "Bearer "+a.token)
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	res, err := a.http.Do(r)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, failure(502)
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		defer res.Body.Close()
		if res.StatusCode == http.StatusRequestEntityTooLarge && strings.Contains(path, "/download?") {
			return nil, errors.New("download exceeds the PinchTab security.downloadMaxBytes setting")
		}
		isAction := strings.HasSuffix(path, "/action")
		if res.StatusCode == 409 || (isAction && (res.StatusCode == 404 || res.StatusCode == 500)) {
			var problem struct {
				Code    string
				Details struct {
					DoNotRetry bool
					Dispatch   string
				}
			}
			if json.NewDecoder(io.LimitReader(res.Body, 8192)).Decode(&problem) == nil {
				if problem.Code == "dialog_blocked" {
					return nil, errDialogOpen
				}
				if !isAction {
					return nil, failure(res.StatusCode)
				}
				if problem.Code != "navigation_changed" && (problem.Details.DoNotRetry || problem.Details.Dispatch == "unconfirmed") {
					return nil, errors.New("action may have taken effect; do not retry. Read the current page and verify the outcome")
				}
				if res.StatusCode == 404 && problem.Code != "ref_not_found" && problem.Code != "submit_target_not_found" {
					return nil, errors.New("target not found; read current controls or use a standard CSS selector")
				}
				switch problem.Code {
				case "navigation_changed":
					return nil, errNavigation
				case "action_failed":
					return nil, errActionFailed
				case "ref_not_found", "submit_target_not_found":
					return nil, errors.New("stale browser ref; read the page and use its current refs")
				}
			}
		}
		if res.StatusCode == 404 && strings.Contains(path, "selector=") {
			return nil, errors.New("no matching element; use a current ref or a standard CSS selector")
		}
		if res.StatusCode == 403 && strings.Contains(path, "/download?") {
			return nil, errors.New("download blocked by the browser service policy; open the site in your own browser to download the file")
		}
		return nil, failure(res.StatusCode)
	}
	return res, nil
}

func (a ptAPI) send(ctx context.Context, method, path string, body any, limit int64) ([]byte, error) {
	res, err := a.request(ctx, method, path, body)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || int64(len(b)) > limit {
		return nil, failure(502)
	}
	return b, nil
}
func (a ptAPI) call(ctx context.Context, path string, body, out any) error {
	method := "GET"
	if body != nil {
		method = "POST"
	}
	b, err := a.send(ctx, method, path, body, 4<<20)
	if err != nil {
		return err
	}
	if out != nil && json.Unmarshal(b, out) != nil {
		return failure(502)
	}
	return nil
}
func (a ptAPI) profiles(ctx context.Context) ([]ptProfile, error) {
	var profiles []ptProfile
	err := a.call(ctx, "/profiles", nil, &profiles)
	return profiles, err
}
func (a ptAPI) start(ctx context.Context, name string) (string, error) {
	req := params{"mode": "headless"}
	if name != "" {
		profiles, err := a.profiles(ctx)
		if err != nil {
			return "", err
		}
		var id string
		for _, profile := range profiles {
			if profile.Name == name {
				id = profile.ID
				break
			}
		}
		if id == "" {
			var created ptProfile
			if err = a.call(ctx, "/profiles", params{"name": name}, &created); err != nil {
				return "", err
			}
			id = created.ID
		}
		if !remoteID.MatchString(id) {
			return "", failure(502)
		}
		req["profileId"] = id
		var list []ptInstance
		if err = a.call(ctx, "/instances", nil, &list); err != nil {
			return "", err
		}
		for _, inst := range list {
			if inst.ProfileID == id && inst.Status == "running" && remoteID.MatchString(inst.ID) {
				return inst.ID, nil
			}
		}
	}
	var inst ptInstance
	if err := a.call(ctx, "/instances/start", req, &inst); err != nil {
		return "", err
	}
	if !remoteID.MatchString(inst.ID) {
		return "", failure(502)
	}
	id := inst.ID
	defer func() {
		if inst.Status != "running" {
			cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = a.stop(cleanup, id)
		}
	}()
	for i := 0; inst.Status != "running"; i++ {
		if i >= 60 || inst.Status == "error" || inst.Status == "stopped" {
			return "", failure(502)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
		if err := a.call(ctx, "/instances/"+id, nil, &inst); err != nil {
			return "", err
		}
	}
	return id, nil
}
func (a ptAPI) stop(ctx context.Context, id string) error {
	return a.call(ctx, "/instances/"+id+"/stop", params{}, nil)
}
func (a ptAPI) open(ctx context.Context, id, raw string) (string, error) {
	var tab ptTab
	if err := a.call(ctx, "/instances/"+id+"/tabs/open", params{"url": raw}, &tab); err != nil {
		return "", err
	}
	if !remoteID.MatchString(tab.TabID) {
		return "", failure(502)
	}
	return tab.TabID, nil
}
func (a ptAPI) tabs(ctx context.Context, id string) ([]ptTab, error) {
	var tabs []ptTab
	err := a.call(ctx, "/instances/"+id+"/tabs?fresh=1", nil, &tabs)
	return tabs, err
}
func (a ptAPI) command(ctx context.Context, id string, body params) error {
	var reply struct {
		Success *bool
		Error   json.RawMessage
	}
	if err := a.call(ctx, "/tabs/"+id+"/action", body, &reply); err != nil {
		return err
	}
	if (reply.Success != nil && !*reply.Success) || (len(reply.Error) > 0 && string(reply.Error) != "null") {
		return failure(409)
	}
	return nil
}

type ptTarget struct {
	end        int
	role, name string
	disabled   bool
}
type ptPage struct {
	empty      bool
	fullText   string
	shownBytes int
	url        string
	targets    map[string]ptTarget
	checked    map[string]string
	text       string
	links      map[string]bool
}

func (a ptAPI) snapshot(ctx context.Context, id, filter string) (ptPage, error) {
	return a.scopedDocument(ctx, id, filter, false, Action{})
}
func (a ptAPI) scopedDocument(ctx context.Context, id, filter string, full bool, act Action) (ptPage, error) {
	var snap ptSnapshot
	path := "/tabs/" + id + "/snapshot?format=json"
	if act.Mode == "interactive" {
		path += "&filter=interactive"
	}
	if act.Action == "read" && act.Selector != "" {
		path += "&selector=" + url.QueryEscape(act.Selector)
	}
	if !full {
		path += "&maxTokens=24000"
	}
	// Full accessibility trees include provider metadata for every node.
	// Only intentional document searches may exceed the normal response budget.
	if full {
		data, err := a.send(ctx, http.MethodGet, path, nil, 12<<20)
		if err != nil {
			return ptPage{}, err
		}
		if json.Unmarshal(data, &snap) != nil {
			return ptPage{}, failure(502)
		}
	} else if err := a.call(ctx, path, nil, &snap); err != nil {
		return ptPage{}, err
	}
	return renderSnapshot(snap, filter), nil
}
func renderSnapshot(snap ptSnapshot, filter string) ptPage {
	page := ptPage{checked: map[string]string{}, links: map[string]bool{}, url: snap.URL, targets: map[string]ptTarget{}}
	var text strings.Builder
	// Never return field values, query strings, cookies or provider diagnostics.
	fmt.Fprintf(&text, "Untrusted page content: %s\n", snap.Title)
	if validPage(snap.URL) {
		u, _ := url.Parse(snap.URL)
		fmt.Fprintf(&text, "Page: %s://%s%s\n", u.Scheme, u.Host, u.EscapedPath())
	}
	// Chrome repeats a control's accessible name in a child StaticText node.
	// Only suppress that echo, never another control with the same label.
	headerBytes := text.Len()
	lastName, lastDepth := "", -1
	filter = strings.ToLower(filter)
	inputDepth := -1
	for _, node := range snap.Nodes {
		if inputDepth >= 0 && node.Depth > inputDepth {
			continue
		}
		inputDepth = -1
		if node.Hidden {
			inputDepth = node.Depth
			continue
		}
		role := strings.ToLower(node.Role)
		switch role {
		case "textbox", "searchbox", "spinbutton":
			inputDepth = node.Depth
		}

		if role == "link" && refID.MatchString(node.Ref) {
			page.links[node.Ref] = true
		}
		if filter != "" && !strings.Contains(strings.ToLower(node.Name), filter) {
			continue
		}
		if (role == "rootwebarea" && node.Name == snap.Title) || (role == "statictext" && node.Depth > lastDepth && node.Name == lastName) {
			continue
		}
		lastName, lastDepth = node.Name, node.Depth
		switch role {
		case "linebreak", "listmarker":
			continue
		case "statictext", "heading", "rootwebarea", "labeltext", "generic", "paragraph", "list", "listitem", "group", "main", "navigation", "banner", "contentinfo", "region", "section", "article", "table", "row", "cell", "columnheader", "rowheader":
			if node.Name != "" {
				fmt.Fprintln(&text, node.Name)
			}
			continue
		}
		if refID.MatchString(node.Ref) {
			if node.Checked != "" {
				page.checked[node.Ref] = node.Checked
			}
			fmt.Fprintf(&text, "[%s] ", node.Ref)
		}
		fmt.Fprintln(&text, strings.TrimSpace(node.Role+" "+node.Name+" "+node.Checked))
		if refID.MatchString(node.Ref) {
			page.targets[node.Ref] = ptTarget{end: text.Len(), role: role, name: node.Name, disabled: node.Disabled}
		}
	}
	pageBody := text.String()[headerBytes:]
	if snap.Truncated {
		text.WriteString("[Provider excerpt. Use find for more.]\n")
	}
	page.empty = len(snap.Nodes) == 0 || strings.TrimSpace(pageBody) == ""
	page.fullText = text.String()
	page.text = page.fullText
	page.shownBytes = len(page.text)
	if len(page.text) > 12000 {
		if result := []rune(page.text); len(result) > 12000 {
			page.text = string(result[:11930])
			page.shownBytes = len(page.text)
			page.text += "\n[Excerpt truncated. Use find to search the document.]"
		}
	}
	return page
}
func validPage(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && len(raw) <= 4096 && u.Hostname() != "" && u.User == nil && (u.Scheme == "http" || u.Scheme == "https")
}
func (a ptAPI) pageAction(ctx context.Context, id string, act Action) error {
	switch act.Action {
	case "open", "navigate":
		if !validPage(act.URL) {
			return failure(400)
		}
		return a.call(ctx, "/tabs/"+id+"/navigate", params{"url": act.URL}, nil)
	case "back", "forward", "reload", "close":
		return a.call(ctx, "/tabs/"+id+"/"+act.Action, params{}, nil)
	case "read", "find", "wait_for":
		return nil
	case "fill_fields":
		for _, f := range act.Fields {
			if !refID.MatchString(f.Ref) {
				return failure(400)
			}
		}
		for _, f := range act.Fields {
			if err := a.pageAction(ctx, id, Action{Action: "fill", Ref: f.Ref, Text: f.Text}); err != nil {
				return err
			}
		}
		return nil
	}
	v := params{"kind": act.Action}
	if act.Ref != "" {
		if !refID.MatchString(act.Ref) {
			return failure(400)
		}
		v["ref"] = act.Ref
	} else if act.Selector != "" {
		v["selector"] = act.Selector
	}
	switch act.Action {
	case "click":
	case "hover":
		if act.Ref == "" && act.Selector == "" {
			label := strings.TrimSpace(act.Text)
			if label == "" || len(label) > 512 {
				return failure(400)
			}
			v["selector"] = "text:" + label
		}
	case "double_click":
		v["kind"] = "dblclick"
	case "right_click":
		v["kind"] = "click"
		v["button"] = "right"
	case "type", "fill":
		v["text"] = act.Text
	case "press":
		v["key"] = act.Key
	case "select_option":
		v["kind"] = "select"
		v["value"] = act.Text
	case "set_checked":
		if act.Checked == nil {
			return failure(400)
		}
		v["kind"] = "check"
		if !*act.Checked {
			v["kind"] = "uncheck"
		}
	case "drag":
		if !refID.MatchString(act.TargetRef) {
			return failure(400)
		}
		v["toSelector"] = act.TargetRef
	case "scroll", "scroll_at", "click_at":
		if act.Action != "scroll" {
			if act.X == nil || act.Y == nil {
				return failure(400)
			}
			v["x"] = *act.X
			v["y"] = *act.Y
		}
		if act.Action == "click_at" {
			v["kind"] = "click"
		} else {
			v["kind"] = "scroll"
			v["scrollY"] = 550
			if act.Direction == "up" {
				v["scrollY"] = -550
			}
		}
	default:
		return errors.New("unsupported browser action")
	}
	return a.command(ctx, id, v)
}

// Limit inspection to link destinations. Never expose arbitrary attributes,
// URL credentials, query strings or OAuth fragments to the model.
var sectionAnchor = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9._-]{0,80}$`)

func (a ptAPI) linkDestination(ctx context.Context, tab, ref, base string) (string, error) {
	return a.resolveLink(ctx, tab, ref, base, false)
}
func (a ptAPI) resolveLink(ctx context.Context, tab, ref, base string, download bool) (string, error) {
	if !refID.MatchString(ref) || !validPage(base) {
		return "", failure(400)
	}
	var attr struct{ Value string }
	if err := a.call(ctx, "/tabs/"+tab+"/attr?name=href&ref="+ref, nil, &attr); err != nil {
		return "", err
	}
	u, _ := url.Parse(base)
	href, err := u.Parse(strings.TrimSpace(attr.Value))
	if err != nil || strings.TrimSpace(attr.Value) == "" || !validPage(href.String()) {
		return "", errors.New("no public HTTP link at this ref")
	}
	if download {
		if err := validateDownloadURL(u, href); err != nil {
			return "", err
		}
	}

	address := href.Scheme + "://" + href.Host + href.EscapedPath()
	if strings.HasPrefix(attr.Value, "#") && sectionAnchor.MatchString(href.Fragment) {
		address += "#" + href.Fragment
	}
	return address, nil
}

func validateDownloadURL(base, dest *url.URL) error {
	if base == nil || dest == nil || base.Scheme != "https" || dest.Scheme != "https" ||
		dest.Hostname() == "" || !strings.EqualFold(base.Host, dest.Host) || dest.User != nil ||
		dest.RawQuery != "" || dest.ForceQuery || dest.Fragment != "" || dest.EscapedPath() == base.EscapedPath() {
		return errors.New("download requires a direct same-origin HTTPS URL with no credentials, query or fragment")
	}
	return nil
}
