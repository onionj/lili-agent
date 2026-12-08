package tools

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/onionj/lili-agent/internal/scheduler"
)

const memorySearchPageSize = 5

type memorySearchHit struct {
	ID              string     `json:"id"`
	Content         string     `json:"content"`
	MatchedBy       string     `json:"matched_by"`
	CreatedAt       time.Time  `json:"created_at"`
	SourceMessageAt *time.Time `json:"source_message_at,omitempty"`
}
type memorySearchPage struct {
	Items      []memorySearchHit `json:"items"`
	NextCursor string            `json:"next_cursor,omitempty"`
}
type rankedFact struct{ id, via string }
type factSearchSnapshot struct {
	hits           []rankedFact
	session, query string
	expires        time.Time
}
type factSearchCache struct {
	mu      sync.Mutex
	entries map[string]factSearchSnapshot
}

func (c *factSearchCache) save(snapshot factSearchSnapshot) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]factSearchSnapshot)
	}
	now := time.Now()
	var oldest string
	for id, s := range c.entries {
		if !s.expires.After(now) {
			delete(c.entries, id)
			continue
		}
		if oldest == "" || s.expires.Before(c.entries[oldest].expires) {
			oldest = id
		}
	}
	if len(c.entries) >= 128 {
		delete(c.entries, oldest)
	}
	id := uuid.NewString()
	snapshot.expires = now.Add(10 * time.Minute)
	c.entries[id] = snapshot
	return id
}

func (m *MemoryManager) searchHit(ctx context.Context, item MemoryItem, via string) (memorySearchHit, error) {
	hit := memorySearchHit{ID: item.ID, Content: item.Content, MatchedBy: via, CreatedAt: item.CreatedAt}
	if item.SourceMessageID == "" {
		return hit, nil
	}
	var timestamp time.Time
	err := m.db.QueryRowContext(ctx, "SELECT created_at FROM agent_chat_messages WHERE id=? AND session_id=?", item.SourceMessageID, item.SourceSession).Scan(&timestamp)
	if err == nil {
		hit.SourceMessageAt = &timestamp
	} else if !errors.Is(err, sql.ErrNoRows) {
		return hit, err
	}
	return hit, nil
}

func (t *MemoryTool) searchPage(ctx context.Context, query, cursor string) (memorySearchPage, error) {
	const candidates = 50
	page := memorySearchPage{Items: []memorySearchHit{}}
	query = strings.TrimSpace(query)
	session := scheduler.SessionFromContext(ctx)
	var key string
	var offset int
	var hits []rankedFact
	if cursor == "" {
		if query == "" {
			return page, errors.New("query is required for search")
		}
		items, err := t.manager.searchItems(ctx, query, candidates)
		if err != nil {
			return page, err
		}
		for _, item := range items {
			hits = append(hits, rankedFact{item.ID, item.MatchedBy})
			if len(page.Items) < memorySearchPageSize {
				result, err := t.manager.searchHit(ctx, item, item.MatchedBy)
				if err != nil {
					return page, err
				}
				page.Items = append(page.Items, result)
			}
		}
		offset = len(page.Items)
		if offset < len(hits) {
			key = t.searches.save(factSearchSnapshot{hits: hits, session: session, query: query})
		}
	} else {
		var raw string
		key, raw, _ = strings.Cut(cursor, ":")
		start, err := strconv.Atoi(raw)
		t.searches.mu.Lock()
		snapshot, ok := t.searches.entries[key]
		t.searches.mu.Unlock()
		if err != nil || !ok || !snapshot.expires.After(time.Now()) || snapshot.session != session || (query != "" && snapshot.query != query) || start < 1 || start >= len(snapshot.hits) {
			return page, errors.New("invalid or expired search cursor; start a new search")
		}
		hits = snapshot.hits
		offset = start
		for offset < len(hits) && len(page.Items) < memorySearchPageSize {
			hit := hits[offset]
			offset++
			item, err := t.manager.Item(ctx, hit.id)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return page, err
			}
			result, err := t.manager.searchHit(ctx, item, hit.via)
			if err != nil {
				return page, err
			}
			page.Items = append(page.Items, result)
		}
	}
	if offset < len(hits) {
		page.NextCursor = key + ":" + strconv.Itoa(offset)
	}
	return page, nil
}
