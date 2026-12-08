package agent

import (
	"context"
	"database/sql"
	"strings"
	"unicode/utf8"

	"github.com/onionj/lili-agent/internal/historyindex"
	"github.com/onionj/lili-agent/internal/scheduler"
	"github.com/onionj/lili-agent/internal/tools"
)

const visibleHistory = `((role = 'user' AND trim(content) <> '') OR (` + completedReply + `))`

func (s *SessionStore) FindSessionHistory(ctx context.Context, query string, limit, offset int) ([]tools.SessionHistorySummary, error) {
	const statement = `
		WITH recent AS (
			SELECT session_id, MAX(created_at) AS last_active
			FROM agent_chat_messages
			WHERE id <> @current AND ` + visibleHistory + `
			GROUP BY session_id
		)
		SELECT recent.session_id, substr(COALESCE(s.title, ''), 1, 120)
		FROM recent LEFT JOIN agent_sessions s ON s.id = recent.session_id
		WHERE @query = ''
		   OR instr(lower(recent.session_id), lower(@query)) > 0
		   OR instr(lower(s.title), lower(@query)) > 0
		   OR EXISTS (
				SELECT 1 FROM agent_chat_messages
				WHERE session_id = recent.session_id AND id <> @current AND ` + visibleHistory + `
				  AND instr(lower(content), lower(@query)) > 0
		   )
		ORDER BY recent.last_active DESC, recent.session_id
		LIMIT @limit OFFSET @offset`
	rows, err := s.db.QueryContext(ctx, statement,
		sql.Named("query", query), sql.Named("current", tools.CurrentUserMessage(ctx)),
		sql.Named("limit", limit), sql.Named("offset", offset))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	sessions := []tools.SessionHistorySummary{}
	for rows.Next() {
		var session tools.SessionHistorySummary
		if err := rows.Scan(&session.ID, &session.Title); err != nil {
			return nil, err
		}
		sessions = append(sessions, session)
	}
	return sessions, rows.Err()
}

func (s *SessionStore) SearchSessionMessages(ctx context.Context, query, sessionID string, limit int) ([]tools.SessionHistoryMatch, error) {
	matches := []tools.SessionHistoryMatch{}
	match := historyindex.Match(query)
	if match == "" {
		return matches, nil
	}
	const statement = `
		SELECT m.session_id, m.id, m.role, m.created_at,
		       snippet(agent_history_fts, 1, char(1), char(2), ' … ', 22)
		FROM agent_history_fts JOIN agent_chat_messages m ON m.id = agent_history_fts.message_id
		WHERE agent_history_fts MATCH @match AND m.id <> @current
		  AND (@session = '' OR m.session_id = @session)
		ORDER BY rank, m.rowid DESC LIMIT @limit`
	rows, err := s.db.QueryContext(ctx, statement, sql.Named("match", match),
		sql.Named("session", sessionID), sql.Named("limit", limit),
		sql.Named("current", tools.CurrentUserMessage(ctx)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var result tools.SessionHistoryMatch
		if err := rows.Scan(&result.SessionID, &result.MessageID, &result.Role, &result.CreatedAt, &result.Snippet); err != nil {
			return nil, err
		}
		result.Snippet = historySnippet(result.Snippet)
		matches = append(matches, result)
	}
	return matches, rows.Err()
}

func historySnippet(marked string) string {
	const maxBytes = 240
	if start := strings.IndexByte(marked, 1); len(marked) > maxBytes && start > maxBytes/3 {
		start -= maxBytes / 3
		for !utf8.RuneStart(marked[start]) {
			start++
		}
		marked = "… " + marked[start:]
	}
	marked = strings.NewReplacer("\x01", "", "\x02", "").Replace(marked)
	excerpt, _ := clipHistoryText(marked, maxBytes)
	return excerpt
}

func (s *SessionStore) ReadSessionWindow(ctx context.Context, sessionID, messageID string, before, after int) ([]tools.SessionHistoryMessage, error) {
	const maxBytes = 512
	statement := `
		WITH anchor AS (
			SELECT rowid AS seq FROM agent_chat_messages
			WHERE id = @message AND session_id = @session AND ` + historyindex.Visible("") + `
		), earlier AS (
			SELECT rowid AS seq FROM agent_chat_messages
			WHERE session_id = @session AND rowid < (SELECT seq FROM anchor) AND ` + historyindex.Visible("") + `
			ORDER BY rowid DESC LIMIT @before
		), later AS (
			SELECT rowid AS seq FROM agent_chat_messages
			WHERE session_id = @session AND rowid > (SELECT seq FROM anchor) AND ` + historyindex.Visible("") + `
			ORDER BY rowid LIMIT @after
		), neighbors AS (
			SELECT seq FROM earlier UNION ALL SELECT seq FROM anchor UNION ALL SELECT seq FROM later
		)
		SELECT m.id, m.role, substr(m.content, 1, @size), length(m.content) > @size,
		       (SELECT count(*) FROM agent_chat_messages older
		        WHERE older.session_id = @session AND older.rowid <= (SELECT min(seq) FROM neighbors)
		          AND ` + historyindex.Visible("older.") + `)
		FROM neighbors JOIN agent_chat_messages m ON m.rowid = neighbors.seq ORDER BY neighbors.seq`
	rows, err := s.db.QueryContext(ctx, statement, sql.Named("session", sessionID), sql.Named("message", messageID),
		sql.Named("before", before), sql.Named("after", after), sql.Named("size", maxBytes))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	messages := []tools.SessionHistoryMessage{}
	for rows.Next() {
		var message tools.SessionHistoryMessage
		var firstNumber int
		if err := rows.Scan(&message.MessageID, &message.Role, &message.Content, &message.Truncated, &firstNumber); err != nil {
			return nil, err
		}
		message.Number = firstNumber + len(messages)
		var clipped bool
		message.Content, clipped = clipHistoryText(message.Content, maxBytes)
		message.Truncated = message.Truncated || clipped
		messages = append(messages, message)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(messages) == 0 {
		return nil, sql.ErrNoRows
	}
	return messages, nil
}

func clipHistoryText(content string, maxBytes int) (string, bool) {
	if len(content) <= maxBytes {
		return content, false
	}
	for !utf8.RuneStart(content[maxBytes]) {
		maxBytes--
	}
	return content[:maxBytes], true
}

func (s *SessionStore) ReadSessionHistory(ctx context.Context, sessionID string, limit, offset int) ([]tools.SessionHistoryMessage, error) {
	return s.readSessionHistory(ctx, sessionID, limit, offset, 1200, true)
}

func (s *SessionStore) readSessionHistory(ctx context.Context, sessionID string, limit, offset, maxChars int, includeDeliveries bool) ([]tools.SessionHistoryMessage, error) {
	const statement = `
		SELECT role, substr(content, 1, @max_chars), length(content) > @max_chars
		FROM agent_chat_messages
		WHERE session_id = @session AND id <> @current AND ` + visibleHistory + `
		  AND (@deliveries OR role <> 'assistant' OR (instr(content, @prefix) <> 1 AND instr(content, @footer) = 0))
		ORDER BY created_at DESC, rowid DESC
		LIMIT @limit OFFSET @offset`
	rows, err := s.db.QueryContext(ctx, statement, sql.Named("max_chars", maxChars),
		sql.Named("deliveries", includeDeliveries), sql.Named("prefix", scheduler.DeliveryPrefix),
		sql.Named("footer", scheduler.DeliveryFooter), sql.Named("current", tools.CurrentUserMessage(ctx)),
		sql.Named("session", sessionID), sql.Named("limit", limit), sql.Named("offset", offset))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	messages := []tools.SessionHistoryMessage{}
	for rows.Next() {
		var message tools.SessionHistoryMessage
		if err := rows.Scan(&message.Role, &message.Content, &message.Truncated); err != nil {
			return nil, err
		}
		messages = append(messages, message)
	}
	return messages, rows.Err()
}
