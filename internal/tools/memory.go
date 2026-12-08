package tools

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/onionj/lili-agent/internal/embedding"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/onionj/lili-agent/internal/historyindex"
	"github.com/onionj/lili-agent/internal/memoryindex"
	"github.com/onionj/lili-agent/internal/scheduler"
)

type MemoryManager struct {
	vectors *embedding.Service
	db      *sql.DB
}

func (m *MemoryManager) SetVectorSearch(service *embedding.Service) { m.vectors = service }
func (m *MemoryManager) indexChanged(id string) {
	if m.vectors != nil {
		m.vectors.Changed(embedding.Facts, id)
	}
}

func NewMemoryManager(db *sql.DB) (*MemoryManager, error) {
	if err := memoryindex.EnsureCurrent(context.Background(), db); err != nil {
		return nil, fmt.Errorf("upgrade memory schema: %w", err)
	}

	return &MemoryManager{db: db}, nil
}

type MemoryItem struct {
	MatchedBy           string    `json:"matched_by,omitempty"`
	Pinned              bool      `json:"pinned"`
	SourceSession       string    `json:"source_session,omitempty"`
	SourceMessageID     string    `json:"source_message_id,omitempty"`
	SourceMessageNumber int       `json:"source_message_number,omitempty"`
	ID                  string    `json:"id"`
	Content             string    `json:"content"`
	CreatedAt           time.Time `json:"created_at"`
}

func (m *MemoryManager) ListItems(ctx context.Context, limit int) ([]MemoryItem, error) {
	if limit <= 0 {
		limit = 100
	}
	return m.Page(ctx, "", limit, 0)
}

func (m *MemoryManager) Page(ctx context.Context, query string, limit, offset int) ([]MemoryItem, error) {
	if query != "" {
		return m.searchItemsPage(ctx, query, limit, offset)
	}
	return m.queryItems(ctx, "SELECT "+memoryColumns+" FROM agent_memories ORDER BY pinned DESC, created_at DESC, id LIMIT ? OFFSET ?", limit, offset)
}

func (m *MemoryManager) Count(ctx context.Context, query string) (int, error) {
	var count int
	if query == "" {
		err := m.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM agent_memories").Scan(&count)
		return count, err
	}
	statement, args := memorySearchQuery(query, "COUNT(*)")
	err := m.db.QueryRowContext(ctx, statement, args...).Scan(&count)
	return count, err
}

func (m *MemoryManager) queryItems(ctx context.Context, statement string, args ...any) ([]MemoryItem, error) {
	rows, err := m.db.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []MemoryItem
	for rows.Next() {
		it, err := scanMemory(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

const memoryColumns = "id, content, created_at, pinned, source_session, source_message_id, source_message_number"

func scanMemory(row interface{ Scan(...any) error }) (MemoryItem, error) {
	var it MemoryItem
	err := row.Scan(&it.ID, &it.Content, &it.CreatedAt, &it.Pinned, &it.SourceSession, &it.SourceMessageID, &it.SourceMessageNumber)
	return it, err
}

func (m *MemoryManager) Item(ctx context.Context, id string) (MemoryItem, error) {
	return scanMemory(m.db.QueryRowContext(ctx, "SELECT "+memoryColumns+" FROM agent_memories WHERE id=?", id))
}

func (m *MemoryManager) Update(ctx context.Context, id, content string) error {
	content = strings.TrimSpace(content)
	if err := ValidateMemoryFact(content); err != nil {
		return err
	}
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var pinned bool
	if err := tx.QueryRowContext(ctx, "UPDATE agent_memories SET content=? WHERE id=? RETURNING pinned", content, id).Scan(&pinned); err != nil {
		return err
	}
	if pinned {
		if err := checkPinnedBudget(ctx, tx); err != nil {
			return err
		}
	}
	if err := replaceMemoryTerms(ctx, tx, id, content); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	m.indexChanged(id)
	return nil
}

func replaceMemoryTerms(ctx context.Context, tx *sql.Tx, id, content string) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM agent_memory_terms WHERE memory_id=?", id); err != nil {
		return err
	}
	return memoryindex.InsertTerms(ctx, tx, id, content)
}

func (m *MemoryManager) Delete(ctx context.Context, id string) error {
	return m.deleteRecords(ctx, id, " WHERE memory_id=?", " WHERE id=?", id)
}

func (m *MemoryManager) ClearAll(ctx context.Context) error {
	return m.deleteRecords(ctx, "", "", "")
}

// Delete the index explicitly as SQLite foreign key enforcement is connection-local.
func (m *MemoryManager) deleteRecords(ctx context.Context, id, termFilter, factFilter string, args ...any) error {
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "DELETE FROM agent_memory_terms"+termFilter, args...); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM agent_memories"+factFilter, args...); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	m.indexChanged(id)
	return nil
}

func (m *MemoryManager) SearchItems(ctx context.Context, keyword string) ([]MemoryItem, error) {
	return m.searchItems(ctx, keyword, 50)
}

func (m *MemoryManager) searchItems(ctx context.Context, keyword string, limit int) ([]MemoryItem, error) {
	lexical, err := m.searchItemsPage(ctx, keyword, limit, 0)
	if err != nil {
		return nil, err
	}
	var semantic []MemoryItem
	if m.vectors != nil {
		hits, profile, _ := m.vectors.Search(ctx, embedding.Filter{Collection: embedding.Facts}, keyword, limit)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		for _, hit := range hits {
			item, err := m.Item(ctx, hit.ID)
			if err == nil && bytes.Equal(profile.Digest(item.Content), hit.Digest) {
				semantic = append(semantic, item)
			}
		}
	}
	return embedding.Fuse(lexical, semantic, limit, func(x MemoryItem) string { return x.ID }, func(x *MemoryItem, via string) { x.MatchedBy = via }), nil
}

func (m *MemoryManager) searchItemsPage(ctx context.Context, keyword string, limit, offset int) ([]MemoryItem, error) {
	statement, args := memorySearchQuery(keyword, memoryColumns)
	statement += ` ORDER BY COALESCE(matches.score,0) DESC, (source_session != '' AND source_session=?) DESC,
		created_at DESC, id LIMIT ? OFFSET ?`
	args = append(args, scheduler.SessionFromContext(ctx), limit, offset)
	return m.queryItems(ctx, statement, args...)
}

func memorySearchQuery(keyword, columns string) (string, []any) {
	matches, args := lexicalMatches(keyword)
	// Substring fallback retains matches for partial identifiers in explicit searches.
	statement := "WITH matches AS (" + matches + ") SELECT " + columns + ` FROM agent_memories
		LEFT JOIN matches ON matches.memory_id=id
		WHERE matches.score IS NOT NULL OR content LIKE ?`
	return statement, append(args, "%"+keyword+"%")
}

func (m *MemoryManager) Save(ctx context.Context, content string) error {
	_, err := m.SaveNew(ctx, content)
	return err
}

// SaveNew returns the inserted fact, or nil when the same fact already exists.
func (m *MemoryManager) SaveNew(ctx context.Context, content string) (*MemoryItem, error) {
	return m.insertFact(ctx, content, false, false)
}

func (m *MemoryManager) insertFact(ctx context.Context, content string, pinned, review bool) (*MemoryItem, error) {
	content = strings.TrimSpace(content)
	if err := ValidateMemoryFact(content); err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	item := &MemoryItem{
		Pinned:        pinned,
		ID:            uuid.New().String(),
		SourceSession: scheduler.SessionFromContext(ctx),
		Content:       content,
		CreatedAt:     now,
	}
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	sourceID := CurrentUserMessage(ctx)
	if sourceID != "" && item.SourceSession != "" {
		query := `
			WITH anchor AS (
				SELECT rowid AS seq FROM agent_chat_messages
				WHERE id = @message AND session_id = @session AND role = 'user' AND ` + historyindex.Visible("") + `
			)
			INSERT INTO agent_memories (id, content, created_at, source_session, pinned, source_message_id, source_message_number)
			SELECT @id, @content, @created, @session, @pinned,
				CASE WHEN EXISTS (SELECT 1 FROM anchor) THEN @message ELSE '' END,
				(SELECT count(*) FROM agent_chat_messages older
				 WHERE older.session_id = @session AND older.rowid <= (SELECT seq FROM anchor)
				   AND ` + historyindex.Visible("older.") + `)
			WHERE NOT EXISTS (SELECT 1 FROM agent_memories WHERE content = @content)
			RETURNING source_message_id, source_message_number`
		err = tx.QueryRowContext(ctx, query, sql.Named("id", item.ID), sql.Named("content", content),
			sql.Named("created", now), sql.Named("session", item.SourceSession), sql.Named("pinned", pinned),
			sql.Named("message", sourceID)).Scan(&item.SourceMessageID, &item.SourceMessageNumber)
	} else {
		const query = `INSERT INTO agent_memories (id, content, created_at, source_session, pinned)
			SELECT ?, ?, ?, ?, ? WHERE NOT EXISTS (SELECT 1 FROM agent_memories WHERE content = ?)
			RETURNING id`
		err = tx.QueryRowContext(ctx, query, item.ID, content, now, item.SourceSession, pinned, content).Scan(&item.ID)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if review {
		duplicate, err := normalizedMemoryExists(ctx, tx, item.ID, content)
		if err != nil || duplicate {
			return nil, err
		}
	}
	if pinned {
		if err := checkPinnedBudget(ctx, tx); err != nil {
			return nil, err
		}
	}
	if err := memoryindex.InsertTerms(ctx, tx, item.ID, item.Content); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	m.indexChanged(item.ID)
	return item, nil
}

func (m *MemoryManager) List(ctx context.Context, limit int) ([]string, error) {
	if limit <= 0 {
		limit = 20
	}
	query := `SELECT content FROM agent_memories ORDER BY created_at DESC LIMIT ?`
	rows, err := m.db.QueryContext(ctx, query, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var memories []string
	for rows.Next() {
		var content string
		if err := rows.Scan(&content); err != nil {
			continue
		}
		memories = append(memories, content)
	}
	return memories, nil
}

func (m *MemoryManager) Search(ctx context.Context, keyword string) ([]string, error) {
	items, err := m.searchItems(ctx, keyword, 10)
	if err != nil {
		return nil, err
	}
	var facts []string
	for _, item := range items {
		facts = append(facts, item.Content)
	}
	return facts, nil
}

// ── MemoryTool ──────────────────────────────────────────────────────────────

type MemoryTool struct {
	searches factSearchCache
	manager  *MemoryManager
}

func NewMemoryTool(manager *MemoryManager) *MemoryTool {
	return &MemoryTool{manager: manager}
}

func (t *MemoryTool) Name() string {
	return "manage_memory"
}

func (t *MemoryTool) Description() string {
	return "Manages persistent long-term memory: saves concise facts (up to 180 Unicode characters), updates outdated facts, deletes a specific memory only at the user's explicit request, pins or unpins facts by ID, and fetches, lists, or searches memories. Search returns compact ranked pages. Use get for source details. Saving creates searchable memory. Pin separately when the fact should appear in most new chats or the user explicitly requests it."
}

func (t *MemoryTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"action": map[string]any{
				"type":        "string",
				"enum":        []string{"save", "get", "update", "delete", "list", "search", "pin", "unpin"},
				"description": "'get' to read a known ID; 'save' to remember a new atomic fact; 'update' to correct/supersede an existing memory by ID; 'delete' only when the user explicitly requests removal of a specific memory ID; 'pin' or 'unpin' to set high or low importance for future conversations; 'list' to inspect stored memories with IDs; 'search' to find facts by keyword",
			},
			"cursor": map[string]any{"type": "string", "description": "For list or search: empty on the first page. Copy next_cursor verbatim to continue."},
			"query":  map[string]any{"type": "string", "description": "Search words for the search action."},
			"fact": map[string]any{
				"type":        "string",
				"description": "Concise fact or user preference (up to 180 Unicode characters, atomic, no walls of text). Required for 'save' and 'update'.",
			},
			"id": map[string]any{
				"type":        "string",
				"description": "The UUID of the memory item to read, update, pin, unpin, or delete.",
			},
		},
	}
}

func (t *MemoryTool) Execute(ctx context.Context, rawArgs json.RawMessage) (any, error) {
	var args struct {
		Cursor string `json:"cursor"`
		Before *int64 `json:"before"`
		Action string `json:"action"`
		Query  string `json:"query"`
		Fact   string `json:"fact"`
		ID     string `json:"id"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}

	action := strings.ToLower(strings.TrimSpace(args.Action))
	if action == "" {
		action = "save"
	}

	switch action {
	case "save":
		fact := strings.TrimSpace(args.Fact)
		if fact == "" {
			return nil, fmt.Errorf("fact cannot be empty for save")
		}
		item, err := t.manager.SaveNew(ctx, fact)
		if err != nil {
			return nil, fmt.Errorf("failed to save memory: %w", err)
		}
		if item == nil {
			return map[string]any{"status": "already_saved"}, nil
		}
		return map[string]any{
			"id":      item.ID,
			"status":  "saved",
			"message": fmt.Sprintf("Saved memory: %s", fact),
		}, nil

	case "update":
		id := strings.TrimSpace(args.ID)
		fact := strings.TrimSpace(args.Fact)
		if id == "" || fact == "" {
			return nil, fmt.Errorf("both 'id' and 'fact' are required for update")
		}
		if err := t.manager.Update(ctx, id, fact); err != nil {
			return nil, fmt.Errorf("failed to update memory %s: %w", id, err)
		}
		return map[string]any{
			"status":  "updated",
			"id":      id,
			"message": fmt.Sprintf("Updated memory: %s", fact),
		}, nil

	case "delete":
		id := strings.TrimSpace(args.ID)
		if id != "" {
			if err := t.manager.Delete(ctx, id); err != nil {
				return nil, fmt.Errorf("failed to delete memory %s: %w", id, err)
			}
			return map[string]any{
				"status":  "deleted",
				"id":      id,
				"message": "Memory record deleted successfully",
			}, nil
		}
		return nil, fmt.Errorf("a specific memory ID is required for deletion")

	case "pin", "unpin":
		if err := t.manager.SetPinned(ctx, args.ID, action == "pin"); err != nil {
			return nil, err
		}
		return map[string]any{"id": args.ID, "pinned": action == "pin"}, nil

	case "get":
		id := strings.TrimSpace(args.ID)
		if id == "" {
			return nil, fmt.Errorf("id is required for get")
		}
		return t.manager.Item(ctx, id)

	case "search":
		return t.searchPage(ctx, args.Query, args.Cursor)
	case "list":
		if args.Cursor != "" {
			raw, ok := strings.CutPrefix(args.Cursor, "mem:")
			row, err := strconv.ParseInt(raw, 10, 64)
			if !ok || err != nil || row < 1 {
				return nil, errors.New("invalid cursor: omit it to start or use next_cursor")
			}
			args.Before = &row
		} else if args.Before != nil && *args.Before == 1 {
			// Older models supplied the schema minimum for page one. The pager
			// never returns row 1 as a continuation because it has no older row.
			args.Before = nil
		}
		return t.manager.listPage(ctx, args.Before)

	default:
		return nil, fmt.Errorf("unsupported action: %s", action)
	}
}

type memoryPageEntry struct {
	ID      string `json:"id"`
	Content string `json:"content"`
	Pinned  bool   `json:"pinned"`
}

type memoryPage struct {
	Items      []memoryPageEntry `json:"items"`
	NextCursor string            `json:"next_cursor,omitempty"`
}

func (m *MemoryManager) listPage(ctx context.Context, before *int64) (memoryPage, error) {
	const pageSize = 12
	page := memoryPage{Items: []memoryPageEntry{}}
	query := "SELECT rowid, id, content, pinned FROM agent_memories"
	var args []any
	if before != nil {
		if *before < 1 {
			return page, fmt.Errorf("before must be a positive cursor")
		}
		query += " WHERE rowid < ?"
		args = append(args, *before)
	}
	rows, err := m.db.QueryContext(ctx, query+" ORDER BY rowid DESC LIMIT ?", append(args, pageSize+1)...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	var last int64
	for rows.Next() {
		if len(page.Items) == pageSize {
			page.NextCursor = fmt.Sprintf("mem:%d", last)
			break
		}
		var entry memoryPageEntry
		if err := rows.Scan(&last, &entry.ID, &entry.Content, &entry.Pinned); err != nil {
			return page, err
		}
		page.Items = append(page.Items, entry)
	}
	return page, rows.Err()
}
