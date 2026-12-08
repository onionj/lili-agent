package agent

import (
	"bytes"
	"context"
	"database/sql"
	"strings"
	"unicode/utf8"

	"github.com/onionj/lili-agent/internal/embedding"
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
	lexical, err := s.searchLexicalMessages(ctx, query, sessionID, limit)
	if err != nil {
		return nil, err
	}
	var semantic []tools.SessionHistoryMatch
	var passages []historyPassage
	var excerptInputs []embedding.Passage
	var ranges [][2]int
	var lengths []int
	if s.vectors != nil {
		searchCtx, cancel := context.WithTimeout(ctx, embedding.SearchTimeout)
		defer cancel()
		current := tools.CurrentUserMessage(ctx)
		hits, profile, vector, _ := s.vectors.SearchWithQueryVector(searchCtx, embedding.Filter{Collection: embedding.History, Session: sessionID, ExcludeID: current}, query, limit)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		for _, hit := range hits {
			var row tools.SessionHistoryMatch
			var chunk string
			var messageLength int
			err := s.db.QueryRowContext(ctx, "SELECT session_id,id,role,created_at,substr(content,?,?),length(content) FROM agent_chat_messages WHERE id=? AND id<>? AND (?='' OR session_id=?) AND "+historyindex.Visible(""), hit.Part*embedding.HistoryChunkSize+1, embedding.HistoryChunkSize, hit.ID, current, sessionID, sessionID).Scan(&row.SessionID, &row.MessageID, &row.Role, &row.CreatedAt, &chunk, &messageLength)
			if err == sql.ErrNoRows {
				continue
			}
			if err != nil {
				return nil, err
			}
			if bytes.Equal(profile.Digest(chunk), hit.Digest) {
				base := hit.Part * embedding.HistoryChunkSize
				candidates := historyPassages(chunk, base)
				if len(candidates) == 0 {
					continue
				}
				first := candidates[0]
				row.Snippet, row.SnippetOffset = first.text, &first.offset
				row.Truncated = first.offset != 0 || utf8.RuneCountInString(first.text) < messageLength
				lengths = append(lengths, messageLength)
				start := len(passages)
				if len(candidates) > 1 && !lexicalMatch(lexical, row.MessageID) {
					passages = append(passages, candidates...)
					for _, candidate := range candidates {
						excerptInputs = append(excerptInputs, embedding.Passage{Parent: hit.Key, ParentDigest: hit.Digest, Text: candidate.text})
					}
				}
				ranges = append(ranges, [2]int{start, len(passages)})
				semantic = append(semantic, row)
			}
		}
		if len(passages) > 0 {
			if scores, err := s.vectors.ScorePassages(searchCtx, profile, vector, excerptInputs); err == nil {
				for i, span := range ranges {
					if span[0] == span[1] {
						continue
					}
					best := span[0]
					for j := best + 1; j < span[1]; j++ {
						if scores[j] > scores[best] {
							best = j
						}
					}
					semantic[i].Snippet, semantic[i].SnippetOffset = passages[best].text, &passages[best].offset
					semantic[i].Truncated = passages[best].offset != 0 || utf8.RuneCountInString(passages[best].text) < lengths[i]
				}
			}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	return embedding.Fuse(lexical, semantic, limit, func(x tools.SessionHistoryMatch) string { return x.MessageID }, func(x *tools.SessionHistoryMatch, via string) { x.MatchedBy = via }), nil
}

func (s *SessionStore) searchLexicalMessages(ctx context.Context, query, sessionID string, limit int) ([]tools.SessionHistoryMatch, error) {
	matches := []tools.SessionHistoryMatch{}
	match := historyindex.Match(query)
	if match == "" {
		return matches, nil
	}
	const statement = `
		SELECT m.session_id, m.id, m.role, m.created_at, length(agent_history_fts.body),
		       snippet(agent_history_fts, 1, char(1), char(2), char(3), 22)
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
		var messageLength int
		if err := rows.Scan(&result.SessionID, &result.MessageID, &result.Role, &result.CreatedAt, &messageLength, &result.Snippet); err != nil {
			return nil, err
		}
		hasOmittedText := strings.ContainsRune(result.Snippet, 3)
		result.Snippet = historySnippet(result.Snippet)
		result.Truncated = hasOmittedText || utf8.RuneCountInString(result.Snippet) < messageLength
		matches = append(matches, result)
	}
	return matches, rows.Err()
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
		SELECT m.id, m.role, m.created_at, substr(m.content, 1, @size), length(m.content) > @size,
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
		if err := rows.Scan(&message.MessageID, &message.Role, &message.CreatedAt, &message.Content, &message.Truncated, &firstNumber); err != nil {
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
		SELECT id, role, created_at, substr(content, 1, @max_chars), length(content) > @max_chars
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
		if err := rows.Scan(&message.MessageID, &message.Role, &message.CreatedAt, &message.Content, &message.Truncated); err != nil {
			return nil, err
		}
		messages = append(messages, message)
	}
	return messages, rows.Err()
}

// ReadMessagePart pages by Unicode characters, matching SQLite substr offsets.
func (s *SessionStore) ReadMessagePart(ctx context.Context, sessionID, messageID string, offset int) (tools.SessionHistoryMessage, bool, error) {
	const size = 1200
	var message tools.SessionHistoryMessage
	err := s.db.QueryRowContext(ctx, `SELECT role, created_at, substr(content, ? + 1, ?) FROM agent_chat_messages WHERE session_id=? AND id=? AND id<>? AND `+visibleHistory, offset, size+1, sessionID, messageID, tools.CurrentUserMessage(ctx)).Scan(&message.Role, &message.CreatedAt, &message.Content)
	if err != nil {
		return message, false, err
	}
	chars := []rune(message.Content)
	if len(chars) > size {
		message.Content = string(chars[:size])
		return message, true, nil
	}
	return message, false, nil
}
