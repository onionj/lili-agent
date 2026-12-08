package memoryindex

import (
	"context"
	"database/sql"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

const SnapshotSchema = `CREATE TABLE IF NOT EXISTS agent_session_memory_snapshots (
	session_id TEXT PRIMARY KEY, facts TEXT NOT NULL,
	last_user_activity_ms INTEGER NOT NULL DEFAULT 0
);`

// EnsureSnapshotSchema upgrades snapshots from earlier installations and backups in place.
func EnsureSnapshotSchema(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := ensureSnapshotSchema(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

func ensureSnapshotSchema(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, SnapshotSchema); err != nil {
		return err
	}
	var hasActivity bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('agent_session_memory_snapshots')
		WHERE name = 'last_user_activity_ms')`).Scan(&hasActivity); err != nil || hasActivity {
		return err
	}
	if _, err := tx.ExecContext(ctx, `ALTER TABLE agent_session_memory_snapshots ADD COLUMN last_user_activity_ms INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	var hasMessages bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema
		WHERE type = 'table' AND name = 'agent_chat_messages')`).Scan(&hasMessages); err != nil || !hasMessages {
		return err
	}
	// Earlier releases stored UTC timestamps using Go's time format. The first
	// 19 characters are also valid SQLite date text and cover legacy date formats.
	_, err := tx.ExecContext(ctx, `UPDATE agent_session_memory_snapshots AS snapshot
		SET last_user_activity_ms = COALESCE((
			SELECT unixepoch(substr(created_at, 1, 19)) * 1000
			FROM agent_chat_messages
			WHERE session_id = snapshot.session_id AND role = 'user'
			ORDER BY created_at DESC LIMIT 1
		), 0)`)
	return err
}

// A plain SQLite index keeps backups portable and works without extensions or external models.
func Ensure(ctx context.Context, db *sql.DB) error {
	return ensure(ctx, db, false)
}

func EnsureCurrent(ctx context.Context, db *sql.DB) error {
	return ensure(ctx, db, true)
}

func ensure(ctx context.Context, db *sql.DB, withOrigins bool) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := ensureSnapshotSchema(ctx, tx); err != nil {
		return err
	}
	query := `
	CREATE TABLE IF NOT EXISTS agent_memories (
		id TEXT PRIMARY KEY,
		content TEXT NOT NULL,
		created_at DATETIME NOT NULL,
		pinned INTEGER NOT NULL DEFAULT 0,
		source_session TEXT NOT NULL DEFAULT ''
	);`
	if _, err := tx.ExecContext(ctx, query); err != nil {
		return err
	}
	if err := addColumns(ctx, tx, "pinned INTEGER NOT NULL DEFAULT 0", "source_session TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if withOrigins {
		if err := AddOriginColumns(ctx, tx); err != nil {
			return err
		}
	}
	var indexed bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='agent_memory_terms')").Scan(&indexed); err != nil {
		return err
	}
	if !indexed {
		if _, err := tx.ExecContext(ctx, `CREATE TABLE agent_memory_terms (
			memory_id TEXT NOT NULL REFERENCES agent_memories(id) ON DELETE CASCADE,
			term TEXT NOT NULL, PRIMARY KEY(memory_id, term));
			CREATE INDEX agent_memory_terms_lookup ON agent_memory_terms(term, memory_id)`); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, "SELECT id, content FROM agent_memories")
		if err != nil {
			return err
		}
		for rows.Next() {
			var id, content string
			if err := rows.Scan(&id, &content); err != nil {
				rows.Close()
				return err
			}
			if err := InsertTerms(ctx, tx, id, content); err != nil {
				rows.Close()
				return err
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// AddOriginColumns adds the durable message anchor fields introduced by migration 010.
func AddOriginColumns(ctx context.Context, tx *sql.Tx) error {
	return addColumns(ctx, tx, "source_message_id TEXT NOT NULL DEFAULT ''", "source_message_number INTEGER NOT NULL DEFAULT 0")
}

func addColumns(ctx context.Context, tx *sql.Tx, definitions ...string) error {
	for _, def := range definitions {
		name, _, _ := strings.Cut(def, " ")
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_table_info('agent_memories') WHERE name = ?)", name).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			if _, err := tx.ExecContext(ctx, "ALTER TABLE agent_memories ADD COLUMN "+def); err != nil {
				return err
			}
		}
	}
	return nil
}

const memoryStopWords = " a an and are as at be can do for from how i in is it me my of on or that the this to user was what which with you your از است با بر برای به در را که من می هم و یا این ان درباره چه فی فین علی عن هل "

func Terms(text string) []string {
	folded := strings.Map(func(r rune) rune {
		switch r {
		case 'ي', 'ى':
			return 'ی'
		case 'ك':
			return 'ک'
		case '۰', '۱', '۲', '۳', '۴', '۵', '۶', '۷', '۸', '۹':
			return '0' + r - '۰'
		case '٠', '١', '٢', '٣', '٤', '٥', '٦', '٧', '٨', '٩':
			return '0' + r - '٠'
		case 'ـ':
			return -1
		}
		if unicode.IsMark(r) {
			return -1
		}
		return unicode.ToLower(r)
	}, norm.NFKD.String(text))
	words := strings.FieldsFunc(folded, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	seen := make(map[string]bool)
	var terms []string
	for _, word := range words {
		if !seen[word] && !strings.Contains(memoryStopWords, " "+word+" ") {
			seen[word] = true
			terms = append(terms, word)
		}
	}
	return terms
}

func InsertTerms(ctx context.Context, tx *sql.Tx, id, content string) error {
	for _, term := range Terms(content) {
		if _, err := tx.ExecContext(ctx, "INSERT INTO agent_memory_terms(memory_id, term) VALUES (?, ?)", id, term); err != nil {
			return err
		}
	}
	return nil
}

// PinnedChars counts the stored Unicode code points within the caller's transaction.
func PinnedChars(ctx context.Context, tx *sql.Tx) (int, error) {
	var exists bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='agent_memories')").Scan(&exists); err != nil || !exists {
		return 0, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT content FROM agent_memories WHERE pinned")
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	total := 0
	for rows.Next() {
		var content string
		if err := rows.Scan(&content); err != nil {
			return 0, err
		}
		total += utf8.RuneCountInString(content)
	}
	return total, rows.Err()
}
