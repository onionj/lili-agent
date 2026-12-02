package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/onionj/lili-agent/internal/memoryindex"
	"github.com/onionj/lili-agent/internal/settings"
)

const maxFactRunes = 180

var (
	ErrInvalidFact = errors.New("memory must contain between 1 and 180 Unicode characters")
	ErrPinLimit    = errors.New("high-importance facts exceed the configured character limit; shorten or unpin a fact first")
)

// ValidateMemoryFact checks the trimmed text written by all memory entry points.
func ValidateMemoryFact(content string) error {
	content = strings.TrimSpace(content)
	if content == "" || utf8.RuneCountInString(content) > maxFactRunes {
		return ErrInvalidFact
	}
	return nil
}

func (m *MemoryManager) SetPinned(ctx context.Context, id string, pinned bool) error {
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, "UPDATE agent_memories SET pinned=? WHERE id=?", pinned, id)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		return sql.ErrNoRows
	}
	if pinned {
		if err := checkPinnedBudget(ctx, tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// The preceding UPDATE owns SQLite's write lock until the caller commits or rolls back.
func checkPinnedBudget(ctx context.Context, tx *sql.Tx) error {
	limit := settings.DefaultPinnedMemoryChars
	var settingsExist bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='agent_settings')").Scan(&settingsExist); err != nil {
		return err
	}
	if settingsExist {
		err := tx.QueryRowContext(ctx, "SELECT CAST(value AS INTEGER) FROM agent_settings WHERE key='pinned_memory_chars' AND CAST(value AS INTEGER)>0").Scan(&limit)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	usage, err := memoryindex.PinnedChars(ctx, tx)
	if err != nil {
		return err
	}
	if usage > limit {
		return fmt.Errorf("%w (%d)", ErrPinLimit, limit)
	}
	return nil
}

const livePinnedFacts = `SELECT json_group_array(content ORDER BY created_at, id) FROM agent_memories WHERE pinned`

func decodeFacts(row *sql.Row) ([]string, error) {
	var raw string
	if err := row.Scan(&raw); err != nil {
		return nil, err
	}
	var facts []string
	err := json.Unmarshal([]byte(raw), &facts)
	return facts, err
}

func (m *MemoryManager) CurrentPinnedFacts(ctx context.Context) ([]string, error) {
	return decodeFacts(m.db.QueryRowContext(ctx, livePinnedFacts))
}

// PreviewSessionFacts projects the first turn when the session has no saved snapshot.
func (m *MemoryManager) PreviewSessionFacts(ctx context.Context, sessionID string) ([]string, error) {
	return decodeFacts(m.db.QueryRowContext(ctx, `SELECT COALESCE(
		(SELECT facts FROM agent_session_memory_snapshots WHERE session_id=?), (`+livePinnedFacts+`))`, sessionID))
}

// FrozenSessionFacts returns only facts already captured by an ordinary model turn.
func (m *MemoryManager) FrozenSessionFacts(ctx context.Context, sessionID string) ([]string, error) {
	facts, err := decodeFacts(m.db.QueryRowContext(ctx, "SELECT facts FROM agent_session_memory_snapshots WHERE session_id=?", sessionID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return facts, err
}

// FreezeSessionFacts captures the pins if the session has no saved snapshot yet.
func (m *MemoryManager) FreezeSessionFacts(ctx context.Context, sessionID string) ([]string, error) {
	return m.SessionFactsForTurn(ctx, sessionID, time.Time{})
}

// SessionFactsForTurn starts an ordinary model turn. A nonzero refreshBefore
// allows snapshots last used on or before that time to pick up changes.
func (m *MemoryManager) SessionFactsForTurn(ctx context.Context, sessionID string, refreshBefore time.Time) ([]string, error) {
	if sessionID == "" {
		return m.PreviewSessionFacts(ctx, "")
	}
	var cutoff any
	if !refreshBefore.IsZero() {
		cutoff = refreshBefore.UnixMilli()
	}
	return m.saveSessionFacts(ctx, sessionID, time.Now().UnixMilli(), cutoff, false)
}

// RefreshSessionFacts captures the current pins without counting as a model turn.
func (m *MemoryManager) RefreshSessionFacts(ctx context.Context, sessionID string) error {
	if sessionID == "" {
		return errors.New("pinned memory refresh requires a session ID")
	}
	_, err := m.saveSessionFacts(ctx, sessionID, 0, nil, true)
	return err
}

func (m *MemoryManager) saveSessionFacts(ctx context.Context, sessionID string, now int64, cutoff any, force bool) ([]string, error) {
	// busy_timeout is connection-local. Concurrent turns may arrive on
	// different pooled connections, including from other running clients.
	conn, err := m.db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "PRAGMA busy_timeout=5000"); err != nil {
		return nil, err
	}
	return decodeFacts(conn.QueryRowContext(ctx, `INSERT INTO agent_session_memory_snapshots(session_id, facts, last_user_activity_ms)
		VALUES (@session, COALESCE((
			SELECT CASE WHEN @force OR last_user_activity_ms <= @cutoff THEN NULL ELSE facts END
			FROM agent_session_memory_snapshots WHERE session_id = @session
		), (`+livePinnedFacts+`)), @now)
		ON CONFLICT(session_id) DO UPDATE SET
			facts = CASE WHEN json(facts) = excluded.facts THEN facts ELSE excluded.facts END,
			last_user_activity_ms = MAX(last_user_activity_ms, excluded.last_user_activity_ms)
		RETURNING facts`, sql.Named("session", sessionID), sql.Named("cutoff", cutoff), sql.Named("now", now), sql.Named("force", force)))
}

// FinishSessionFacts records turn completion before any queued turn can start.
func (m *MemoryManager) FinishSessionFacts(ctx context.Context, sessionID string) error {
	if sessionID == "" {
		return nil
	}
	_, err := m.db.ExecContext(ctx, `UPDATE agent_session_memory_snapshots
		SET last_user_activity_ms = MAX(last_user_activity_ms, ?) WHERE session_id = ?`, time.Now().UnixMilli(), sessionID)
	return err
}

// lexicalMatches returns candidate IDs and word-overlap scores for explicit search.
func lexicalMatches(query string) (string, []any) {
	terms := memoryindex.Terms(query)
	terms = terms[:min(len(terms), 32)]
	if len(terms) == 0 {
		return "SELECT memory_id, 0 AS score FROM agent_memory_terms WHERE 0", nil
	}
	var args []any
	for _, term := range terms {
		args = append(args, term)
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(terms)), ",")
	return fmt.Sprintf("SELECT memory_id, COUNT(*) AS score FROM agent_memory_terms WHERE term IN (%s) GROUP BY memory_id", placeholders), args
}
