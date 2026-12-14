package browser

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Each model turn starts with a full observation, including after compaction.
type turnKey struct{}
type turnMarker byte

func WithObservationTurn(ctx context.Context) context.Context {
	return context.WithValue(ctx, turnKey{}, new(turnMarker))
}

// One contiguous replacement keeps ordering and repeated lines intact. Fall
// back to the full page when the patch would cost more than the page.
func pageDelta(old, current string) string {
	if old == "" {
		return current
	}
	if current == old {
		return "Page unchanged."
	}
	before, after := strings.Split(old, "\n"), strings.Split(current, "\n")
	i := 0
	for i < len(before) && i < len(after) && before[i] == after[i] {
		i++
	}
	a, b := len(before), len(after)
	for a > i && b > i && before[a-1] == after[b-1] {
		a--
		b--
	}
	diff := fmt.Sprintf("Untrusted page changes at line %d:\n- %s\n+ %s", i+1, strings.Join(before[i:a], "\n- "), strings.Join(after[i:b], "\n+ "))
	if len(diff) >= len(current) {
		return current
	}
	return diff
}

func parseSteps(raw string) ([]Action, error) {
	lines := strings.Split(strings.TrimSpace(raw), "\n")
	if len(lines) < 2 || len(lines) > 8 || len(raw) > 8192 {
		return nil, errors.New("batch requires 2 to 8 steps, one per line")
	}
	var steps []Action
	for i, line := range lines {
		verb, tail, _ := strings.Cut(strings.TrimSpace(line), " ")
		ref, value, _ := strings.Cut(strings.TrimSpace(tail), " ")
		if !refID.MatchString(ref) {
			return nil, fmt.Errorf("batch step %d needs a current ref", i+1)
		}
		a := Action{Action: verb, Ref: ref}
		switch verb {
		case "fill", "select":
			if value == "" {
				return nil, errors.New("missing batch value")
			}
			if verb == "select" {
				a.Action = "select_option"
			}
			a.Text = value
		case "check", "uncheck":
			if value != "" {
				return nil, errors.New("use check or uncheck followed by ref only")
			}
			checked := verb == "check"
			a.Action = "set_checked"
			a.Checked = &checked
		case "enter":
			if i != len(lines)-1 || value != "" || steps[i-1].Action != "fill" || steps[i-1].Ref != ref {
				return nil, errors.New("enter must end a batch immediately after filling the same ref")
			}
			a.Action = "press"
			a.Key = "Enter"
		case "click":
			if i != len(lines)-1 || value != "" {
				return nil, errors.New("only the last batch step can click")
			}
		default:
			return nil, errors.New("invalid batch step")
		}
		steps = append(steps, a)
	}
	return steps, nil
}

func waitMatches(query string, page ptPage, previous string) bool {
	q := strings.ToLower(strings.TrimSpace(query))
	switch {
	case strings.HasPrefix(q, "button:"), strings.HasPrefix(q, "link:"):
		role, name, _ := strings.Cut(q, ":")
		for _, t := range page.targets {
			if t.role == role && !t.disabled && strings.TrimSpace(name) != "" && strings.EqualFold(strings.TrimSpace(t.name), strings.TrimSpace(name)) {
				return true
			}
		}
		return false
	case q == "changed":
		return previous != "" && page.text != previous
	case strings.HasPrefix(q, "url:"):
		u, err := url.Parse(page.url)
		part := strings.TrimSpace(q[4:])
		return err == nil && part != "" && strings.Contains(strings.ToLower(u.Host+u.Path), part)
	default:
		return false
	}
}

// Drop the provider lock between observations so another chat or a takeover
// can proceed. Never continue a chain after an ownership or tab change.
func (p *pinchTab) pause(ctx context.Context, id string, s *ptSession, d time.Duration) error {
	return p.unlockedRead(ctx, id, s, func() error {
		select {
		case <-ctx.Done():
		case <-time.After(d):
		}
		return nil
	})
}
func (p *pinchTab) unlockedRead(ctx context.Context, id string, s *ptSession, read func() error) error {
	gen, active := s.generation, s.active
	p.mu.Unlock()
	err := read()
	p.mu.Lock()
	if err := p.ready(ctx); err != nil {
		return err
	}
	if p.sessions[id] != s || s.owner != "agent" || s.generation != gen || s.active != active {
		return failure(409)
	}
	return err
}

// Requests use only references actually observed by this turn. Before each
// write recheck the document, target identity and disabled state.
func (p *pinchTab) batch(ctx context.Context, id string, s *ptSession, raw string) error {
	steps, err := parseSteps(raw)
	if err != nil {
		return err
	}
	turn, _ := ctx.Value(turnKey{}).(*turnMarker)
	if turn == nil || s.lastGen != s.generation || s.turn != turn || s.last.text == "" {
		return errors.New("read the page before batching")
	}
	for _, step := range steps {
		if t, ok := s.last.targets[step.Ref]; !ok || t.end > s.last.shownBytes {
			return fmt.Errorf("unknown batch ref %s; read page", step.Ref)
		}
	}
	baseline := s.last
	expected := baseline.fullText
	for i, step := range steps {
		if i > 0 {
			if err = p.pause(ctx, id, s, 50*time.Millisecond); err != nil {
				return fmt.Errorf("batch stopped after %d steps: %w", i, err)
			}
		}
		fresh, err := p.api.snapshot(ctx, s.active, "")
		if err != nil {
			return fmt.Errorf("batch stopped after %d steps: %w", i, err)
		}
		target, ok := fresh.targets[step.Ref]
		prior := baseline.targets[step.Ref]
		if !ok || target.role != prior.role || target.name != prior.name || target.disabled || fresh.url != baseline.url || fresh.fullText != expected {
			return fmt.Errorf("page changed after %d steps; read again before continuing", i)
		}
		if step.Checked != nil {
			state, ok := fresh.checked[step.Ref]
			if !ok {
				return fmt.Errorf("step %d needs a checkbox", i+1)
			}
			prefix := "[" + step.Ref + "] " + target.role + " " + target.name + " "
			expected = strings.Replace(expected, prefix+state+"\n", prefix+strconv.FormatBool(*step.Checked)+"\n", 1)
		}
		if err = p.perform(ctx, s, step); err != nil {
			if errors.Is(err, errNavigation) && i == len(steps)-1 {
				return errNavigation
			}
			return fmt.Errorf("batch stopped at step %d; verify before retrying: %w", i+1, err)
		}
	}
	return nil
}

func (p *pinchTab) perform(ctx context.Context, s *ptSession, a Action) error {
	var target *Point
	switch a.Action {
	case "click_at":
		if a.X != nil && a.Y != nil {
			target = &Point{X: float64(*a.X), Y: float64(*a.Y), Clicked: true}
		}
	case "click", "double_click", "right_click", "hover":
		target = p.api.targetPoint(ctx, s.active, a)
	}
	var err error
	// A native link click in PinchTab may be followed by a second DOM click.
	if a.Action == "click" && s.links[a.Ref] {
		err = p.api.command(ctx, s.active, params{"kind": "click", "ref": a.Ref, "mode": "dom", "waitNav": true})
	} else {
		err = p.api.pageAction(ctx, s.active, a)
	}
	if target != nil && (err == nil || errors.Is(err, errNavigation)) {
		if s.targets == nil {
			s.targets = make(map[string]*Point)
		}
		s.targets[s.active] = target
		s.state.Target = target
	}
	return err
}

func (p *pinchTab) observe(ctx context.Context, id string, s *ptSession, a Action) (string, error) {
	turn, _ := ctx.Value(turnKey{}).(*turnMarker)
	previous := ""
	if s.turn == turn && s.lastGen == s.generation {
		previous = s.last.text
	}
	if a.Mode == "visible" || a.Mode == "article" {
		s.last = ptPage{}
		s.links = nil
		return p.api.readText(ctx, s.active, a)
	}
	// Use the browser's active fragment without copying fragments (which
	// may contain authentication data) into selectors or model input.
	if s.anchor && mayNavigate(a.Action) {
		scoped := Action{Action: "read", Selector: "section:target,section:has(> :target),section:has(> div > :target),article:target"}
		if section, err := p.api.scopedDocument(ctx, s.active, "", false, scoped); err == nil && !section.empty {
			s.links, s.linkBase, s.last = section.links, section.url, ptPage{}
			return "Linked section (read without selector for the whole page):\n" + section.text, nil
		}
		if text, err := p.api.readText(ctx, s.active, Action{Action: "section", Mode: "visible"}); err == nil && text != "" {
			s.links = nil
			s.last = ptPage{}
			return text, nil
		}
	}
	query := ""
	if a.Action == "read" {
		query = a.Text
	}
	if a.Action == "wait_for" {
		if strings.EqualFold(strings.TrimSpace(a.Text), "changed") && previous == "" {
			return "", errors.New("read the page before waiting for changes")
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if req := waitRequest(a); req != nil {
			if err := p.waitNative(ctx, id, s, req); err != nil {
				return "", err
			}
			a = Action{Action: "read"}
		}
	}
	awaitUpdate := a.Action == "hover" || (a.Action == "click" && s.links[a.Ref])
	started := time.Now()
	for attempt := 0; ; attempt++ {
		page, err := p.api.scopedDocument(ctx, s.active, query, a.Action == "find", a)
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return "", failure(408)
			}
			return "", err
		}
		// Client-side routing may briefly expose the original document or a
		// blank one. Repeat the observation only, never the action.
		stale := awaitUpdate && page.url == s.last.url && page.text == previous
		if a.Action == "click" && s.links[a.Ref] && previous == "" && page.url == s.linkBase {
			stale = true
		}
		if attempt < 8 && time.Since(started) < 2*time.Second && (stale || (page.empty && mayNavigate(a.Action))) {
			if err := p.pause(ctx, id, s, 200*time.Millisecond); err != nil {
				return "", err
			}
			continue
		}
		if stale && a.Action == "hover" {
			// Hover-only controls can appear in the paired interactive capture
			// even when a normal accessibility snapshot is unchanged.
			if view, err := p.api.pair(ctx, s.active, ""); err == nil {
				s.links = nil
				s.last = ptPage{}
				return "After hover, current controls:" + view.Description, nil
			}
		}
		s.links = page.links
		s.linkBase = page.url
		if a.Action == "find" {
			s.last = ptPage{}
			return p.api.findPage(ctx, s.active, page, a.Text), nil
		}
		if a.Action == "wait_for" && !waitMatches(a.Text, page, previous) {
			if err = p.pause(ctx, id, s, 350*time.Millisecond); err != nil {
				if errors.Is(err, context.DeadlineExceeded) {
					return "", failure(408)
				}
				return "", err
			}
			continue
		}
		if query != "" || a.Mode != "" || a.Action == "read" && a.Selector != "" {
			s.last = ptPage{}
			return page.text, nil
		}
		result := page.text
		if turn != nil && a.Action != "read" && page.url == s.last.url {
			result = pageDelta(previous, page.text)
		}
		s.last, s.turn, s.lastGen = page, turn, s.generation
		return result, nil
	}
}

// Search the accessible document locally. Give each term its own budget so
// repeated navigation labels cannot crowd out less frequent matches.
func findContext(text, query string) string { return findExcerpts(text, "", query) }
func findExcerpts(text, visible, query string) string {
	var out strings.Builder
	out.WriteString("Untrusted page excerpts (matches with surrounding text):\n")
	primary := strings.Split(text, "\n")
	var plain []string
	lower := strings.ToLower(text)
	terms := strings.SplitN(query, "|", 4)
	budget := 5800 / len(terms)
	for _, term := range terms {
		seen := make(map[int]bool)
		var block strings.Builder
		term = strings.TrimSpace(strings.ToLower(term))
		if term == "" {
			continue
		}
		hits := 0
		lines := primary
		if visible != "" && !strings.Contains(lower, term) && strings.Contains(strings.ToLower(visible), term) {
			if plain == nil {
				plain = strings.Split(visible, "\n")
			}
			lines = plain
		}
		for i, l := range lines {
			at := strings.Index(strings.ToLower(l), term)
			if at < 0 {
				continue
			}
			hits++
			if seen[i] {
				continue
			}
			block.WriteString("…\n")
			// Inline tags can split one paragraph across many accessibility nodes.
			startBlock := block.Len()
			for j := max(0, i-1); j < min(i+20, len(lines)); j++ {
				if j >= i+4 && block.Len()-startBlock >= 620 {
					break
				}
				if seen[j] {
					continue
				}
				v := []rune(lines[j])
				start := 0
				if i == j {
					start = max(0, len([]rune(strings.ToLower(l)[:at]))-90)
				}
				if start > 0 {
					block.WriteString("…")
				}
				end := min(len(v), start+340)
				block.WriteString(string(v[start:end]))
				if end < len(v) {
					block.WriteString("…")
				} else if start == 0 {
					seen[j] = true
				}
				block.WriteByte('\n')
			}
			if hits >= 4 || block.Len() > budget*3 {
				break
			}
		}
		if hits == 0 {
			// Keep exact hits first. Only relax word order within a single line,
			// so unrelated controls cannot combine into a misleading match.
			words := strings.Fields(term)
			if len(words) >= 2 && len(words) <= 8 {
				for _, line := range lines {
					lower := strings.ToLower(line)
					matched := true
					for _, word := range words {
						if !strings.Contains(lower, word) {
							matched = false
							break
						}
					}
					if matched {
						if hits == 0 {
							block.WriteString("Related lines (words in any order):\n")
						}
						fmt.Fprintf(&block, "%.420s\n", line)
						hits++
						if hits == 3 {
							break
						}
					}
				}
			}
			if hits == 0 {
				block.WriteString("No match for " + term + "\n")
			}
		}
		r := []rune(block.String())
		if len(r) > budget {
			out.WriteString(string(r[:budget]) + "… [narrow search]\n")
		} else {
			out.WriteString(block.String())
		}
	}
	return out.String()
}

func mayNavigate(action string) bool {
	switch action {
	case "click", "open", "new_tab", "batch", "press", "back", "forward", "reload":
		return true
	}
	return false
}
