package browser

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"
)

// Return candidates only. A fuzzy match is never authorization to act.
func (a ptAPI) locate(ctx context.Context, s *ptSession, query string) (string, error) {
	var data struct {
		Confidence, Strategy string
		Matches              []struct {
			Ref, Role, Name string
			Score           float64
		}
	}
	if err := a.call(ctx, "/tabs/"+s.active+"/find", params{"query": query, "topK": 12}, &data); err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Untrusted candidates (%.40s, confidence %.16s). Verify before acting. If the label is not a control, try site navigation or the homepage.\n", data.Strategy, data.Confidence)
	count := 0
	// Resolve only the first few links, without waiting on a slow provider.
	linkCtx, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
	defer cancel()
	base := s.state.Origin + s.state.Pathname
	s.links = make(map[string]bool)
	s.linkBase = base
	s.last = ptPage{}
	for _, m := range data.Matches {
		if !refID.MatchString(m.Ref) {
			continue
		}
		switch strings.ToLower(m.Role) {
		case "statictext", "inlinetextbox", "heading", "paragraph", "generic", "none", "rootwebarea", "listitem", "list", "group", "section", "labeltext", "linebreak", "text", "":
			continue
		}
		hint := ""
		if strings.EqualFold(m.Role, "link") {
			s.links[m.Ref] = true
			if count < 3 && linkCtx.Err() == nil {
				if dest, err := a.linkDestination(linkCtx, s.active, m.Ref, base); err == nil {
					if strings.HasPrefix(dest, base+"#") {
						hint = "same page"
					} else {
						hint = dest
					}
				}
			}
		}
		fmt.Fprintf(&b, "[%s] %.40s %.180s (%.2f) %.180s\n", m.Ref, m.Role, m.Name, m.Score, hint)
		count++
		if count == 5 {
			break
		}
	}
	if count == 0 {
		b.WriteString("No matching controls. Try read with mode interactive.")
	}
	return b.String(), nil
}

type extractedText struct {
	URL, Text string
	Truncated bool
}

func (a ptAPI) extract(ctx context.Context, id, mode string) (extractedText, error) {
	path := "/tabs/" + id + "/text?maxChars=1000000"
	if mode == "visible" {
		path += "&mode=raw"
	}
	var data extractedText
	err := a.call(ctx, path, nil, &data)
	return data, err
}

// Inline formatting can split a phrase across accessibility nodes. Consult
// rendered text once, retaining refs for all terms that matched the tree.
func (a ptAPI) findPage(ctx context.Context, id string, page ptPage, query string) string {
	var visible string
	lower := strings.ToLower(page.fullText)
	for _, term := range strings.SplitN(query, "|", 4) {
		term = strings.TrimSpace(term)
		if strings.Contains(term, " ") && !strings.Contains(lower, strings.ToLower(term)) {
			if data, err := a.extract(ctx, id, "visible"); err == nil && data.URL == page.url && page.url != "" {
				visible = data.Text
			}
			break
		}
	}
	return findExcerpts(page.fullText, visible, query)
}
func (a ptAPI) readText(ctx context.Context, id string, act Action) (string, error) {
	data, err := a.extract(ctx, id, act.Mode)
	if err != nil {
		return "", err
	}
	if act.Action == "section" {
		if u, err := url.Parse(data.URL); err == nil {
			return sectionText(data.Text, u.Fragment), nil
		}
		return "", nil
	}
	if strings.TrimSpace(data.Text) == "" {
		return "No extracted text. Try read without mode.", nil
	}
	text := "Untrusted page text:\n" + data.Text
	if act.Text != "" {
		text = findContext(data.Text, act.Text)
	}
	if len([]rune(text)) > 8192 {
		text = fmt.Sprintf("%.8192s", text)
		data.Truncated = true
	}
	if data.Truncated {
		text += "\n[Excerpt truncated. Use find for specific terms.]"
	}
	return text, nil
}

func waitRequest(a Action) params {
	v := params{"timeout": 9000}
	t := strings.TrimSpace(a.Text)
	lower := strings.ToLower(t)
	switch {
	case a.Selector != "":
		v["selector"] = a.Selector
		if t == "hidden" {
			v["state"] = "hidden"
		}
	case lower == "changed", strings.HasPrefix(lower, "url:"), strings.HasPrefix(lower, "button:"), strings.HasPrefix(lower, "link:"):
		return nil
	case lower == "network-idle", lower == "ready-state", lower == "content-loaded":
		v["load"] = lower
	case strings.HasPrefix(lower, "gone:"):
		v["notText"] = strings.TrimSpace(t[5:])
	default:
		v["text"] = t
	}
	return v
}

// Restrict inspection to typed state. Never forward provider JSON, input values
// or network URLs, which can include credentials.
func (a ptAPI) inspect(ctx context.Context, id string, act Action) (string, error) {
	var data struct {
		Visible, OnScreen, Checked, Enabled *bool
		Count                               *int
		Box                                 *struct{ X, Y, Width, Height float64 }
	}
	query := url.Values{}
	if act.Selector != "" {
		query.Set("selector", act.Selector)
	} else if refID.MatchString(act.Ref) {
		query.Set("ref", act.Ref)
	} else {
		return "", failure(400)
	}
	switch act.Text {
	case "count":
		if act.Selector == "" {
			return "", failure(400)
		}
	case "visible", "enabled", "checked", "box":
	default:
		return "", failure(400)
	}
	if err := a.call(ctx, "/tabs/"+id+"/"+act.Text+"?"+query.Encode(), nil, &data); err != nil {
		return "", err
	}
	switch act.Text {
	case "count":
		if data.Count != nil {
			return fmt.Sprintf("count=%d", *data.Count), nil
		}
	case "box":
		if b := data.Box; b != nil {
			return fmt.Sprintf("x=%.1f y=%.1f width=%.1f height=%.1f", b.X, b.Y, b.Width, b.Height), nil
		}
	case "visible", "enabled", "checked":
		b := map[string]*bool{"visible": data.Visible, "enabled": data.Enabled, "checked": data.Checked}[act.Text]
		if b != nil {
			text := fmt.Sprintf("%s=%t", act.Text, *b)
			if act.Text == "visible" && data.OnScreen != nil {
				text += fmt.Sprintf(" onScreen=%t", *data.OnScreen)
			}
			return text, nil
		}
	}
	return "", failure(502)
}

var browserNetError = regexp.MustCompile(`^(?:net::)?ERR_[A-Z0-9_]{2,64}$`)

func (a ptAPI) network(ctx context.Context, id string) (string, error) {
	var data struct {
		Broken []struct {
			ResourceType, URL, Error string
			StatusCode               int
		}
	}
	if err := a.call(ctx, "/tabs/"+id+"/network?broken=true&limit=100", nil, &data); err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d recorded failures among up to 100 recent tab requests.\n", len(data.Broken))
	for _, entry := range data.Broken[:min(10, len(data.Broken))] {
		host, reason := "", ""
		if u, err := url.Parse(entry.URL); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
			host = u.Hostname()
		}
		if browserNetError.MatchString(entry.Error) {
			reason = entry.Error
		}
		fmt.Fprintf(&b, "%.32s status=%d %.120s %s\n", entry.ResourceType, entry.StatusCode, host, reason)
	}
	return b.String(), nil
}

// ViewportSize resolves a named device preset or explicitly sized desktop viewport.
func (act Action) ViewportSize() (w, h int, mobile, valid bool) {
	if act.Width != 0 || act.Height != 0 {
		return act.Width, act.Height, false, act.Viewport == "" &&
			act.Width >= 240 && act.Width <= 3840 && act.Height >= 240 && act.Height <= 2160
	}
	switch act.Viewport {
	case "mobile":
		return 390, 844, true, true
	case "tablet":
		return 820, 1180, true, true
	case "desktop":
		return 1280, 800, false, true
	default:
		return 0, 0, false, false
	}
}

func (a ptAPI) configureTab(ctx context.Context, id string, act Action) error {
	path := "/tabs/" + id
	switch act.Action {
	case "set_environment":
		w, h, mobile, valid := act.ViewportSize()
		if !valid {
			return failure(400)
		}
		var applied struct {
			Width, Height int
			Mobile        bool
			Status        string
		}
		if err := a.call(ctx, path+"/emulation/viewport", params{"width": w, "height": h, "mobile": mobile, "deviceScaleFactor": 1}, &applied); err != nil {
			return err
		}
		if applied.Status != "applied" || applied.Width != w || applied.Height != h || applied.Mobile != mobile {
			return fmt.Errorf("browser did not confirm the requested viewport")
		}
		return nil
	case "frame":
		return a.call(ctx, path+"/frame", params{"target": act.Text}, nil)
	case "handle_dialog":
		if act.Accept == nil {
			return failure(400)
		}
		action := "dismiss"
		if *act.Accept {
			action = "accept"
		}
		return a.call(ctx, path+"/dialog", params{"action": action, "text": act.Text}, nil)
	}
	return failure(400)
}

func (a ptAPI) audit(ctx context.Context, id string) (string, error) {
	var data struct {
		Score    *int
		Findings []struct {
			Rule, Severity string
			Count          int
		}
	}
	if err := a.call(ctx, "/tabs/"+id+"/a11y/audit", nil, &data); err != nil {
		return "", err
	}
	if data.Score == nil {
		return "", failure(502)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Automated accessibility checks: %d/100 (not a compliance assessment)\n", *data.Score)
	for _, f := range data.Findings[:min(20, len(data.Findings))] {
		fmt.Fprintf(&b, "%.56s %.20s ×%d\n", f.Rule, f.Severity, f.Count)
	}
	return b.String(), nil
}

func (p *pinchTab) waitNative(ctx context.Context, id string, s *ptSession, req params) error {
	api, tab := p.api, s.active
	var result struct{ Waited bool }
	if err := p.unlockedRead(ctx, id, s, func() error { return api.call(ctx, "/tabs/"+tab+"/wait", req, &result) }); err != nil {
		return err
	}
	if !result.Waited {
		return failure(408)
	}
	return nil
}

func (a ptAPI) downloadURL(ctx context.Context, s *ptSession, act Action) (string, error) {
	var dest string
	if act.URL != "" {
		base, _ := url.Parse(s.state.Origin + s.state.Pathname)
		target, err := url.Parse(act.URL)
		if act.Ref != "" || len(act.URL) > 4096 || err != nil {
			return "", failure(400)
		}
		if err = validateDownloadURL(base, target); err != nil {
			return "", err
		}
		dest = target.String()
	} else {
		if !s.links[act.Ref] {
			return "", fmt.Errorf("download needs a current direct HTTPS file link or an explicitly known download URL on the active site")
		}
		var err error
		dest, err = a.resolveLink(ctx, s.active, act.Ref, s.linkBase, true)
		if err != nil {
			return "", err
		}
	}

	return dest, nil
}

func (a ptAPI) download(ctx context.Context, s *ptSession, act Action) (Capture, error) {
	var data bytes.Buffer
	name, err := a.writeDownload(ctx, s, act, &data, MaxDownloadBytes)
	if err != nil {
		return Capture{}, err
	}
	return Capture{Data: data.Bytes(), Filename: name}, nil
}

func (a ptAPI) writeDownload(ctx context.Context, s *ptSession, act Action, dst io.Writer, limit int64) (string, error) {
	dest, err := a.downloadURL(ctx, s, act)
	if err != nil {
		return "", err
	}
	return a.writeDownloadURL(ctx, s.active, dest, dst, limit)
}

func (a ptAPI) writeDownloadURL(ctx context.Context, tab, dest string, dst io.Writer, limit int64) (string, error) {
	res, err := a.request(ctx, http.MethodGet, "/tabs/"+tab+"/download?raw=true&url="+url.QueryEscape(dest), nil)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()

	if res.ContentLength > limit {
		return "", ErrDownloadLimit
	}
	reader := bufio.NewReader(res.Body)
	prefix, _ := reader.Peek(512)
	name := downloadName(dest, prefix)
	n, err := io.Copy(dst, io.LimitReader(reader, limit))
	if err != nil {
		return "", err
	}
	if n == limit {
		if _, err := reader.ReadByte(); err == nil {
			return "", ErrDownloadLimit
		} else if err != io.EOF {
			return "", err
		}
	}
	return name, nil
}

// Only keep a plain basename whose suffix agrees with its content type.
var safeDownloadName = regexp.MustCompile(`^[a-zA-Z0-9_-][a-zA-Z0-9_ -]{0,95}\.[a-zA-Z0-9]{2,7}$`)

func downloadName(dest string, data []byte) string {
	name, err := url.PathUnescape(path.Base(dest))
	if err != nil {
		return ""
	}
	return downloadFilename(name, data)
}

func downloadFilename(name string, data []byte) string {
	if !safeDownloadName.MatchString(name) {
		return ""
	}
	ext := strings.ToLower(path.Ext(name))
	if ext == ".db" || ext == ".sqlite" || ext == ".sqlite3" {
		if len(data) >= 100 && bytes.HasPrefix(data, []byte("SQLite format 3\x00")) {
			return name
		}
		return ""
	}
	allowed := map[string]string{".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".png": "image/png", ".pdf": "application/pdf", ".txt": "text/plain; charset=utf-8"}
	if allowed[ext] != http.DetectContentType(data) {
		return ""
	}
	return name
}

// Older documents use named anchors without a section container. Match a
// readable heading in page text and never echo arbitrary URL fragments.
func sectionText(text, fragment string) string {
	if !sectionAnchor.MatchString(fragment) || len(fragment) < 4 {
		return ""
	}
	content := strings.ToLower(text)
	for _, term := range []string{strings.Replace(fragment, "_", " ", 1), strings.ReplaceAll(fragment, "-", " "), fragment} {
		if strings.Contains(content, strings.ToLower(term)) {
			return findContext(text, term)
		}
	}
	return ""
}

func (a ptAPI) targetPoint(ctx context.Context, tab string, act Action) *Point {
	query := url.Values{}
	switch {
	case refID.MatchString(act.Ref):
		query.Set("ref", act.Ref)
	case act.Selector != "":
		query.Set("selector", act.Selector)
	default:
		return nil
	}
	var response struct {
		Box *struct{ X, Y, Width, Height float64 }
	}
	probe, cancel := context.WithTimeout(ctx, 350*time.Millisecond)
	defer cancel()
	if a.call(probe, "/tabs/"+tab+"/box?"+query.Encode(), nil, &response) != nil || response.Box == nil {
		return nil
	}
	box := response.Box
	return &Point{X: box.X + box.Width/2, Y: box.Y + box.Height/2, Clicked: act.Action != "hover"}
}
