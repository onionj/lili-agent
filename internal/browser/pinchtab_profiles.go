package browser

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/google/uuid"
)

// Persist grants and opaque profile names only. PinchTab keeps the actual
// browser data. A different endpoint gets a separate access catalog.
type ptCatalog struct {
	loaded   bool
	Profiles []Profile
	Revision int
	Names    map[string]string
}

func (c ptCatalog) key(id string) string {
	for _, profile := range c.Profiles {
		if slices.Contains(profile.Sessions, id) {
			return "@" + profile.ID
		}
	}
	return id
}
func (p *pinchTab) catalogPath() string {
	return filepath.Join(p.dir, fmt.Sprintf("browser-access-%x.json", sha256.Sum256([]byte(p.api.base))))
}
func (p *pinchTab) loadCatalog() error {
	c := ptCatalog{Profiles: []Profile{{ID: "shared", Color: "#287470"}}, Names: map[string]string{}}
	if p.dir != "" {
		data, err := os.ReadFile(p.catalogPath())
		if err == nil {
			if json.Unmarshal(data, &c) != nil || c.Names == nil {
				return errors.New("invalid browser access file")
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	c.loaded = true
	p.catalog = c
	return nil
}
func (p *pinchTab) save(c ptCatalog) error {
	if p.dir != "" {
		if err := os.MkdirAll(p.dir, 0700); err != nil {
			return err
		}
		f, err := os.CreateTemp(p.dir, ".browser-access-*")
		if err != nil {
			return err
		}
		defer os.Remove(f.Name())
		err = json.NewEncoder(f).Encode(c)
		if err = errors.Join(err, f.Close()); err != nil {
			return err
		}
		if err = os.Rename(f.Name(), p.catalogPath()); err != nil {
			return err
		}
	}
	p.catalog = c
	return nil
}
func (p *pinchTab) remember(key, name string) error {
	if p.catalog.Names[key] == name {
		return nil
	}
	p.catalog.Names[key] = name
	if err := p.save(p.catalog); err != nil {
		delete(p.catalog.Names, key)
		return err
	}
	return nil
}
func (p *pinchTab) ListSessions(ctx context.Context) (Inventory, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var inv Inventory
	if err := p.ready(ctx); err != nil {
		return inv, err
	}
	profiles, err := p.api.profiles(ctx)
	if err != nil {
		return inv, err
	}
	inv = Inventory{Engine: "PinchTab", Capacity: profileLimit, Sessions: []ActiveSession{}, Profiles: p.catalog.Profiles, ProfileRevision: p.catalog.Revision}
	used := map[string]bool{}
	for id, s := range p.sessions {
		a := ActiveSession{IdleOverride: s.idleOverride, Session: id, Source: s.source, BrowserID: s.id, State: s.owner, Origin: s.state.Origin}
		if strings.HasPrefix(s.key, "@") {
			a.ProfileID = s.key[1:]
		}
		inv.Sessions = append(inv.Sessions, a)
		used[s.key] = true
	}
	total := len(used)
	inv.Used = &total
	for key, name := range p.catalog.Names {
		for _, prof := range profiles {
			if prof.Name == name {
				inv.Storage = append(inv.Storage, StoredSession{Session: key, Bytes: prof.DiskUsage})
			}
		}
	}
	return inv, nil
}
func (p *pinchTab) clear(ctx context.Context, key string) error {
	name := p.catalog.Names[key]
	if name == "" {
		return failure(404)
	}
	for _, s := range p.sessions {
		if s.key == key {
			return errors.New("close this profile's sessions first")
		}
	}
	profiles, err := p.api.profiles(ctx)
	if err != nil {
		return err
	}
	for _, prof := range profiles {
		if prof.Name == name && remoteID.MatchString(prof.ID) {
			_, err = p.api.send(ctx, "DELETE", "/profiles/"+prof.ID, nil, 1<<20)
			if err != nil {
				return err
			}
		}
	}
	delete(p.catalog.Names, key)
	return p.save(p.catalog)
}
func (p *pinchTab) ClearStorage(ctx context.Context, action, id, site string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.ready(ctx); err != nil {
		return err
	}
	if action != "clear_session" || site != "" || !ValidChatSession(id) {
		return failure(400)
	}
	return p.clear(ctx, id)
}
func (p *pinchTab) ApplyProfile(ctx context.Context, ch ProfileChange) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.ready(ctx); err != nil {
		return err
	}
	if ch.Revision != p.catalog.Revision {
		return failure(409)
	}
	c := p.catalog
	c.Profiles = slices.Clone(c.Profiles)
	i := slices.IndexFunc(c.Profiles, func(f Profile) bool { return f.ID == ch.Profile })
	if ch.Profile != "" && i < 0 {
		return failure(404)
	}
	key := "@" + ch.Profile
	switch ch.Action {
	case "create":
		c.Profiles = append(c.Profiles, Profile{ID: uuid.NewString(), Name: ch.Name, Color: ch.Color})
	case "update":
		c.Profiles[i].Name = ch.Name
		c.Profiles[i].Color = ch.Color
	case "assign":
		for id, s := range p.sessions {
			if id == ch.Session || s.source == ch.Session {
				return errors.New("close this chat's browser first")
			}
		}
		for j, f := range c.Profiles {
			sessions := slices.DeleteFunc(slices.Clone(f.Sessions), func(id string) bool { return id == ch.Session })
			if j == i {
				sessions = append(sessions, ch.Session)
			}
			c.Profiles[j].Sessions = sessions
		}
	case "clear":
		if ch.Site != "" || i < 0 {
			return failure(400)
		}
		return p.clear(ctx, key)
	case "delete":
		if i < 0 || len(c.Profiles[i].Sessions) != 0 || c.Names[key] != "" {
			return errors.New("remove assignments and clear profile data first")
		}
		c.Profiles = slices.Delete(c.Profiles, i, i+1)
	default:
		return failure(400)
	}
	c.Revision++
	return p.save(c)
}
