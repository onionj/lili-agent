package historyindex

import (
	"context"
	"database/sql"
	"strings"
	"unicode"
)

// Visible limits recall to user messages and completed assistant replies.
func Visible(prefix string) string {
	return `((` + prefix + `role='user' AND (trim(` + prefix + `content)<>'' OR ` + prefix + `files<>'')) OR (` + prefix + `role='assistant' AND COALESCE(` + prefix + `tool_calls,'') IN ('','[]') AND trim(` + prefix + `content)<>''))`
}

var spelling = []string{
	"ي", "ی", "ى", "ی", "ك", "ک", "\u200c", " ", "\u200d", "", "ـ", "",
	"َ", "", "ُ", "", "ِ", "", "ً", "", "ٌ", "", "ٍ", "", "ْ", "", "ّ", "",
}

var normalize = strings.NewReplacer(spelling...)

func normalizedSQL(column string) string {
	for i := 0; i < len(spelling); i += 2 {
		column = `replace(` + column + `,'` + spelling[i] + `','` + spelling[i+1] + `')`
	}
	return column
}

// Match compiles plain search words instead of accepting FTS query syntax.
func Match(query string) string {
	words := strings.FieldsFunc(normalize.Replace(query), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	if len(words) == 0 {
		return ""
	}
	return `body : ("` + strings.Join(words[:min(len(words), 16)], `" AND "`) + `")`
}

const Schema = "CREATE VIRTUAL TABLE agent_history_fts USING fts5(message_id, body)"

// Ensure creates and populates the index once, including existing messages.
// Index entries refer to stable message IDs so SQLite backups can move rowids.
func Ensure(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := EnsureTx(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

func EnsureTx(ctx context.Context, tx *sql.Tx) error {
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='agent_history_fts')`).Scan(&exists); err != nil || exists {
		return err
	}
	_, err := tx.ExecContext(ctx, Schema+`;
		INSERT INTO agent_history_fts(message_id, body)
			SELECT id,`+normalizedSQL("content")+` FROM agent_chat_messages WHERE `+Visible("")+` AND trim(content)<>'';`)
	return err
}

func Drop(ctx context.Context, db *sql.DB) error {
	_, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS agent_history_fts")
	return err
}

func AddMessage(ctx context.Context, tx *sql.Tx, id, content string) error {
	_, err := tx.ExecContext(ctx, "INSERT INTO agent_history_fts(message_id, body) VALUES(?, ?)", id, normalize.Replace(content))
	return err
}

func DeleteSession(ctx context.Context, tx *sql.Tx, sessionID string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM agent_history_fts WHERE message_id IN (
		SELECT id FROM agent_chat_messages WHERE session_id = ? AND `+Visible("")+` AND trim(content)<>''
	)`, sessionID)
	return err
}
