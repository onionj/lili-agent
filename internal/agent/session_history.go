package agent

import (
	"context"
	"database/sql"

	"github.com/onionj/lili-agent/internal/scheduler"
	"github.com/onionj/lili-agent/internal/tools"
)

const visibleHistory = `((role = 'user' AND trim(content) <> '') OR (` + completedReply + `))`

func (s *SessionStore) FindSessionHistory(ctx context.Context, chatScope, query string, limit, offset int) ([]tools.SessionHistorySummary, error) {
	const statement = `
		WITH recent AS (
			SELECT session_id, MAX(created_at) AS last_active
			FROM agent_chat_messages
			WHERE ` + visibleHistory + `
			  AND (@chat = '' OR session_id = @chat OR instr(session_id, @topics) = 1)
			GROUP BY session_id
		)
		SELECT recent.session_id, substr(COALESCE(s.title, ''), 1, 120)
		FROM recent LEFT JOIN agent_sessions s ON s.id = recent.session_id
		WHERE @query = ''
		   OR instr(lower(recent.session_id), lower(@query)) > 0
		   OR instr(lower(s.title), lower(@query)) > 0
		   OR EXISTS (
				SELECT 1 FROM agent_chat_messages
				WHERE session_id = recent.session_id AND ` + visibleHistory + `
				  AND instr(lower(content), lower(@query)) > 0
		   )
		ORDER BY recent.last_active DESC, recent.session_id
		LIMIT @limit OFFSET @offset`
	rows, err := s.db.QueryContext(ctx, statement,
		sql.Named("chat", chatScope), sql.Named("topics", chatScope+":topic:"), sql.Named("query", query),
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

func (s *SessionStore) ReadSessionHistory(ctx context.Context, sessionID string, limit, offset int) ([]tools.SessionHistoryMessage, error) {
	return s.readSessionHistory(ctx, sessionID, limit, offset, 1200, true)
}

func (s *SessionStore) readSessionHistory(ctx context.Context, sessionID string, limit, offset, maxChars int, includeDeliveries bool) ([]tools.SessionHistoryMessage, error) {
	const statement = `
		SELECT role, substr(content, 1, @max_chars), length(content) > @max_chars
		FROM agent_chat_messages
		WHERE session_id = @session AND ` + visibleHistory + `
		  AND (@deliveries OR role <> 'assistant' OR (instr(content, @prefix) <> 1 AND instr(content, @footer) = 0))
		ORDER BY created_at DESC, rowid DESC
		LIMIT @limit OFFSET @offset`
	rows, err := s.db.QueryContext(ctx, statement, sql.Named("max_chars", maxChars),
		sql.Named("deliveries", includeDeliveries), sql.Named("prefix", scheduler.DeliveryPrefix),
		sql.Named("footer", scheduler.DeliveryFooter),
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
