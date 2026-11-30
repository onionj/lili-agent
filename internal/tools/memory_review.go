package tools

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

var (
	ErrReviewMemoryChanged   = errors.New("memory changed before the proposed edit was applied")
	ErrReviewMemoryDuplicate = errors.New("the proposed edit duplicates another memory")
)

// ReviewAdd saves a new fact and its pin state together. A duplicate leaves the
// existing item, including its pin state, untouched.
func (m *MemoryManager) ReviewAdd(ctx context.Context, text string, pinned bool) (*MemoryItem, error) {
	return m.insertFact(ctx, text, pinned, true)
}

var memoryCaseFold = cases.Fold()

func normalizedMemory(text string) string {
	return strings.Join(strings.Fields(memoryCaseFold.String(norm.NFKC.String(text))), " ")
}

// Call after a write so the check and mutation hold the same SQLite write lock.
func normalizedMemoryExists(ctx context.Context, tx *sql.Tx, exceptID, content string) (bool, error) {
	rows, err := tx.QueryContext(ctx, "SELECT content FROM agent_memories WHERE id<>?", exceptID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	key := normalizedMemory(content)
	for rows.Next() {
		var other string
		if err := rows.Scan(&other); err != nil {
			return false, err
		}
		if normalizedMemory(other) == key {
			return true, nil
		}
	}
	return false, rows.Err()
}

// ReviewUpdate applies a review decision only if its source fact still matches.
func (m *MemoryManager) ReviewUpdate(ctx context.Context, original MemoryItem, text string, pinned *bool) (bool, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		text = original.Content
	} else if err := ValidateMemoryFact(text); err != nil {
		return false, err
	}
	wantPin := original.Pinned
	if pinned != nil {
		wantPin = *pinned
	}
	if original.Content == text && original.Pinned == wantPin {
		return false, nil
	}

	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	const query = `UPDATE agent_memories SET content=?, pinned=?
		WHERE id=? AND content=? AND pinned=? RETURNING id`
	var id string
	err = tx.QueryRowContext(ctx, query, text, wantPin, original.ID, original.Content, original.Pinned).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrReviewMemoryChanged
	}
	if err != nil {
		return false, err
	}
	if wantPin {
		if err := checkPinnedBudget(ctx, tx); err != nil {
			return false, err
		}
	}
	if original.Content != text {
		duplicate, err := normalizedMemoryExists(ctx, tx, id, text)
		if err != nil {
			return false, err
		}
		if duplicate {
			return false, ErrReviewMemoryDuplicate
		}
		if err := replaceMemoryTerms(ctx, tx, id, text); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}
