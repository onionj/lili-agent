package browser

import (
	"cmp"
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
)

type Profile struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Color    string   `json:"color"`
	Sessions []string `json:"sessions,omitempty"`
}

type ProfileChange struct {
	Action   string `json:"action"`
	Revision int    `json:"revision"`
	Profile  string `json:"profile"`
	Session  string `json:"session,omitempty"`
	Name     string `json:"name,omitempty"`
	Color    string `json:"color,omitempty"`
	Site     string `json:"site,omitempty"`
}

var profileColor = regexp.MustCompile("^#[a-fA-F0-9]{6}$")

func (c *Client) ChangeProfile(ctx context.Context, ch ProfileChange) error {
	named := uuid.Validate(ch.Profile) == nil
	known := named || ch.Profile == "shared"
	invalid := errors.New("invalid browser profile change")
	if ch.Revision < 0 {
		return invalid
	}
	switch ch.Action {
	case "create", "update":
		ch.Name = strings.TrimSpace(ch.Name)
		if (ch.Action == "update" && !named) || ch.Name == "" || utf8.RuneCountInString(ch.Name) > 48 || !profileColor.MatchString(ch.Color) {
			return invalid
		}
	case "assign":
		if !ValidChatSession(ch.Session) || (!known && ch.Profile != "") {
			return invalid
		}
	case "delete":
		if !named {
			return invalid
		}
	case "clear_site", "clear_profile":
		if !known || (ch.Action == "clear_site") != (ch.Site != "") {
			return invalid
		}
		ch.Action = "clear"
	default:
		return invalid
	}
	return c.ApplyProfile(ctx, ch)
}

// ProfileRow joins the saved data, the access list and the currently open
// browsers. A personal store can remain on disk while its chat uses a group.
type ProfileRow struct {
	Profile
	Personal string
	Active   []ActiveSession
	Bytes    int64
	Sites    []SiteUsage
}

func (inv Inventory) ProfileRows() []ProfileRow {
	var rows []ProfileRow
	indices := map[string]int{}
	assigned := map[string]string{}
	for _, p := range inv.Profiles {
		key := "@" + p.ID
		indices[key] = len(rows)
		rows = append(rows, ProfileRow{Profile: p})
		for _, s := range p.Sessions {
			assigned[s] = key
		}
	}
	lookup := func(key string) *ProfileRow {
		if i, ok := indices[key]; ok {
			return &rows[i]
		}
		if !ValidChatSession(key) && !strings.HasPrefix(key, JobPrefix) {
			return nil
		}
		row := ProfileRow{Personal: key}
		if assigned[key] == "" && ValidChatSession(key) {
			row.Sessions = []string{key}
		}
		indices[key] = len(rows)
		rows = append(rows, row)
		return &rows[len(rows)-1]
	}
	for _, a := range inv.Sessions {
		source := cmp.Or(a.Source, a.Session)
		key := cmp.Or(assigned[source], source)
		if a.ProfileID != "" {
			key = "@" + a.ProfileID
		}
		if r := lookup(key); r != nil {
			r.Active = append(r.Active, a)
		}
	}
	for _, s := range inv.Storage {
		if r := lookup(s.Session); r != nil {
			r.Bytes = s.Bytes
			r.Sites = s.Sites
		}
	}
	slices.SortStableFunc(rows, func(a, b ProfileRow) int { return cmp.Compare(len(b.Active), len(a.Active)) })
	return rows
}
