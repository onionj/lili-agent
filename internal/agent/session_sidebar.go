package agent

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"

	"github.com/onionj/lili-agent/internal/historyindex"
)

const sidebarPageSize = 24

var ErrInvalidSidebarCursor = errors.New("invalid conversation cursor")

type SessionSidebarPage struct {
	Sessions    []SessionSummary
	Next        string
	HasTelegram bool
}

func (s *SessionStore) SidebarPage(ctx context.Context, query, before string, hideTelegram bool) (SessionSidebarPage, error) {
	var page SessionSidebarPage
	var sortTime, afterID string
	if before != "" {
		if len(before) > 512 {
			return page, ErrInvalidSidebarCursor
		}
		data, err := base64.RawURLEncoding.DecodeString(before)
		var ok bool
		sortTime, afterID, ok = strings.Cut(string(data), "\x00")
		if err != nil || !ok || afterID == "" {
			return page, ErrInvalidSidebarCursor
		}
	}

	filter := ` AND (@query = '' OR instr(lower(c.id), lower(@query)) > 0
		OR instr(lower(c.title), lower(@query)) > 0`
	args := []any{sql.Named("query", query), sql.Named("at", sortTime), sql.Named("last", afterID),
		sql.Named("hide_telegram", hideTelegram), sql.Named("limit", sidebarPageSize+1)}
	if terms := historyindex.Match(query); terms != "" {
		filter += ` OR c.id IN (
			SELECT m.session_id FROM agent_history_fts
			JOIN agent_chat_messages m ON m.id = agent_history_fts.message_id
			WHERE agent_history_fts MATCH @terms
		)`
		args = append(args, sql.Named("terms", terms))
	}
	filter += ")"
	rows, err := s.sidebarSummaries(ctx, `
		WITH ids(id) AS (
			SELECT id FROM agent_sessions UNION SELECT session_id FROM agent_chat_messages UNION SELECT 'web-default'
		), candidates AS (
			SELECT ids.id, COALESCE(s.title, '') AS title, `+sidebarActivity+` AS activity
			FROM ids LEFT JOIN agent_sessions s USING(id)
		), page AS (
			SELECT * FROM candidates c
			WHERE (NOT @hide_telegram OR c.id NOT GLOB 'tg:*')
			  AND (@last = '' OR c.activity < @at OR (c.activity = @at AND c.id < @last))
			  `+filter+`
			ORDER BY c.activity DESC, c.id DESC LIMIT @limit
		)`+sidebarSummarySQL, args...)
	if err != nil {
		return page, err
	}
	if len(rows) > sidebarPageSize {
		last := rows[sidebarPageSize-1]
		page.Next = base64.RawURLEncoding.EncodeToString([]byte(last.activity + "\x00" + last.ID))
		rows = rows[:sidebarPageSize]
	}
	for _, row := range rows {
		page.Sessions = append(page.Sessions, row.SessionSummary)
	}
	if before == "" {
		err = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM agent_sessions WHERE id GLOB 'tg:*')
			OR EXISTS(SELECT 1 FROM agent_chat_messages WHERE session_id GLOB 'tg:*')`).Scan(&page.HasTelegram)
	}
	return page, err
}

// RecentTelegramSidebarIDs lets the web sidebar retain a bounded unread signal
// for new Telegram activity while hiding Telegram rows.
func (s *SessionStore) RecentTelegramSidebarIDs(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		WITH ids(id) AS (
			SELECT id FROM agent_sessions WHERE id GLOB 'tg:*'
			UNION SELECT session_id FROM agent_chat_messages WHERE session_id GLOB 'tg:*'
		)
		SELECT ids.id FROM ids LEFT JOIN agent_sessions s USING(id)
		ORDER BY `+sidebarActivity+` DESC, ids.id DESC LIMIT 8`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *SessionStore) SidebarSessionsByID(ctx context.Context, ids []string) ([]SessionSummary, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := s.sidebarSummaries(ctx, `
		WITH ids(id) AS (SELECT DISTINCT value FROM json_each(@ids)), page AS (
			SELECT ids.id, COALESCE(s.title, '') AS title, `+sidebarActivity+` AS activity
			FROM ids LEFT JOIN agent_sessions s USING(id)
			WHERE s.id IS NOT NULL OR ids.id = 'web-default'
			   OR EXISTS(SELECT 1 FROM agent_chat_messages WHERE session_id = ids.id)
		)`+sidebarSummarySQL, sql.Named("ids", string(raw)))
	if err != nil {
		return nil, err
	}
	sessions := make([]SessionSummary, 0, len(rows))
	for _, row := range rows {
		sessions = append(sessions, row.SessionSummary)
	}
	return sessions, nil
}

// The message counts and previews are looked up only after IDs have been paginated.
const sidebarActivity = `COALESCE(
	 (SELECT CAST(created_at AS TEXT) FROM agent_chat_messages
	  WHERE session_id = ids.id ORDER BY created_at DESC LIMIT 1),
	 CAST(s.updated_at AS TEXT), '')`

const sidebarSummarySQL = `
	SELECT p.id, p.title, p.activity,
	       (SELECT COUNT(*) FROM agent_chat_messages WHERE session_id = p.id),
	       COALESCE((SELECT substr(content, 1, 180) FROM agent_chat_messages
	                 WHERE session_id = p.id AND (role IN ('user', '` + RoleReviewNotice + `') OR (` + completedReply + `))
	                 ORDER BY created_at DESC, rowid DESC LIMIT 1), ''),
	       COALESCE((SELECT id FROM agent_chat_messages
	                 WHERE session_id = p.id AND ` + completedReply + `
	                 ORDER BY created_at DESC, rowid DESC LIMIT 1), ''),
	       COALESCE(r.message_id, '')
	FROM page p LEFT JOIN agent_telegram_reads r ON r.session_id = p.id
	ORDER BY p.activity DESC, p.id DESC`

type sidebarSession struct {
	SessionSummary
	activity string
}

func (s *SessionStore) sidebarSummaries(ctx context.Context, statement string, args ...any) ([]sidebarSession, error) {
	rows, err := s.db.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var sessions []sidebarSession
	for rows.Next() {
		var session sidebarSession
		if err := rows.Scan(&session.ID, &session.Title, &session.activity, &session.MessageCount,
			&session.LastMessage, &session.LastReplyID, &session.TelegramRead); err != nil {
			return nil, err
		}
		preview := []rune(strings.Join(strings.Fields(session.LastMessage), " "))
		if len(preview) > 90 {
			session.LastMessage = string(preview[:90]) + "…"
		} else {
			session.LastMessage = string(preview)
		}
		sessions = append(sessions, session)
	}
	return sessions, rows.Err()
}
