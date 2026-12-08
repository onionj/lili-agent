package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/onionj/lili-agent/internal/attachments"
	"github.com/onionj/lili-agent/internal/embedding"
	"github.com/onionj/lili-agent/internal/historyindex"
	"github.com/onionj/lili-agent/internal/memoryindex"
	"github.com/onionj/lili-agent/migrations"
	"github.com/onionj/lili-agent/pkg/llm"
)

type SessionStore struct {
	vectors *embedding.Service
	Updates *SessionUpdates
	db      *sql.DB
}

func (s *SessionStore) SetVectorSearch(service *embedding.Service) { s.vectors = service }

// RoleCompactionNotice is displayed in the transcript and excluded from model input.
const RoleCompactionNotice = "compaction_notice"

// RoleReviewNotice records a background review update in the transcript.
const RoleReviewNotice = "review_notice"

const modelHistoryRole = `role NOT IN ('` + RoleCompactionNotice + `', '` + RoleReviewNotice + `')`

func NewSessionStore(db *sql.DB) (*SessionStore, error) {
	query := migrations.ReviewRunsSchema + migrations.ReviewTraceSchema + memoryindex.SnapshotSchema + migrations.CurrentSessionContextSchema + migrations.CurrentMessageSchema + `
	CREATE INDEX IF NOT EXISTS idx_agent_messages_session ON agent_chat_messages(session_id, created_at);
	CREATE TABLE IF NOT EXISTS agent_context_summaries (
		session_id TEXT PRIMARY KEY,
		through_id TEXT NOT NULL,
		content TEXT NOT NULL
	);

	CREATE TABLE IF NOT EXISTS agent_telegram_reads (
		session_id TEXT PRIMARY KEY,
		message_id TEXT NOT NULL
	);

	CREATE TABLE IF NOT EXISTS agent_sessions (
		id TEXT PRIMARY KEY,
		title TEXT NOT NULL DEFAULT '',
		created_at DATETIME NOT NULL,
		updated_at DATETIME NOT NULL
	);
	`
	if _, err := db.Exec(query); err != nil {
		return nil, fmt.Errorf("failed to create agent messages table: %w", err)
	}
	if err := historyindex.Ensure(context.Background(), db); err != nil {
		return nil, fmt.Errorf("index chat history: %w", err)
	}

	return &SessionStore{db: db, Updates: newSessionUpdates()}, nil
}

func (s *SessionStore) AddMessage(ctx context.Context, sessionID string, msg llm.Message) error {
	_, err := s.appendMessage(ctx, sessionID, msg)
	return err
}

func (s *SessionStore) appendMessage(ctx context.Context, sessionID string, msg llm.Message) (string, error) {
	id, err := s.persistMessage(ctx, sessionID, msg)
	if err == nil {
		if s.vectors != nil && indexMessage(msg) {
			s.vectors.Changed(embedding.History, id)
		}
		reply := msg.Role == llm.RoleAssistant && len(msg.ToolCalls) == 0 && (strings.TrimSpace(msg.Content) != "" || len(msg.Attachments) > 0)
		if reply || msg.Role == llm.RoleUser {
			s.Updates.Publish(sessionID, reply)
		}
	}
	return id, err
}

func (s *SessionStore) persistMessage(ctx context.Context, sessionID string, msg llm.Message) (string, error) {
	if !indexMessage(msg) {
		return addMessage(ctx, s.db, sessionID, msg)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	id, err := appendMessageTx(ctx, tx, sessionID, msg)
	if err != nil {
		return "", err
	}
	return id, tx.Commit()
}

func indexMessage(msg llm.Message) bool {
	return strings.Trim(msg.Content, " ") != "" &&
		(msg.Role == llm.RoleUser || (msg.Role == llm.RoleAssistant && len(msg.ToolCalls) == 0))
}

// SaveReviewNotice appends a background review update to an existing transcript.
// It returns sql.ErrNoRows if the transcript no longer contains conversation messages.
func (s *SessionStore) SaveReviewNotice(ctx context.Context, sessionID, text string) error {
	const query = `
		INSERT INTO agent_chat_messages (id, session_id, role, content, created_at)
		SELECT @id, @session, @role, @content, @created_at
		WHERE EXISTS (SELECT 1 FROM agent_chat_messages WHERE session_id = @session AND role IN ('user', 'assistant'))
		RETURNING id`
	var id string
	err := s.db.QueryRowContext(ctx, query, sql.Named("id", uuid.NewString()), sql.Named("session", sessionID),
		sql.Named("role", RoleReviewNotice), sql.Named("content", text), sql.Named("created_at", time.Now().UTC())).Scan(&id)
	if err == nil {
		s.Updates.Publish(sessionID, true)
	}
	return err
}

// AddMessageTx appends a conversation message inside a transaction owned by the caller.
func (s *SessionStore) AddMessageTx(ctx context.Context, tx *sql.Tx, sessionID string, msg llm.Message) error {
	_, err := appendMessageTx(ctx, tx, sessionID, msg)
	return err
}

func appendMessageTx(ctx context.Context, tx *sql.Tx, sessionID string, msg llm.Message) (string, error) {
	id, err := addMessage(ctx, tx, sessionID, msg)
	if err != nil || !indexMessage(msg) {
		return id, err
	}
	return id, historyindex.AddMessage(ctx, tx, id, msg.Content)
}

func addMessage(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, sessionID string, msg llm.Message) (string, error) {
	id := uuid.New().String()
	var toolCallsJSON string
	if len(msg.ToolCalls) > 0 {
		b, _ := json.Marshal(msg.ToolCalls)
		toolCallsJSON = string(b)
	}

	var files string
	if len(msg.Attachments) > 0 {
		encoded, err := json.Marshal(msg.Attachments)
		if err != nil {
			return "", err
		}
		files = string(encoded)
	}
	_, err := db.ExecContext(ctx, `INSERT INTO agent_chat_messages(id,session_id,role,content,tool_calls,tool_call_id,created_at,files,prefix) VALUES(?,?,?,?,?,?,?,?,?)`, id, sessionID, msg.Role, msg.Content, toolCallsJSON, msg.ToolCallID, time.Now().UTC(), files, msg.ModelPrefix)
	return id, err
}

func (s *SessionStore) GetHistory(ctx context.Context, sessionID string, limit int) ([]llm.Message, error) {
	return s.getHistory(ctx, sessionID, limit, true)
}

func (s *SessionStore) getHistory(ctx context.Context, sessionID string, limit int, includeNotices bool) ([]llm.Message, error) {
	if limit <= 0 {
		limit = 30
	}

	query := `
	SELECT role, content, tool_calls, tool_call_id, files
	FROM (
		SELECT id, role, content, tool_calls, tool_call_id, created_at, files
		FROM agent_chat_messages
		WHERE session_id = @session AND (@include_notices OR ` + modelHistoryRole + `)
		ORDER BY created_at DESC
		LIMIT @limit
	) sub
	ORDER BY created_at ASC`

	rows, err := s.db.QueryContext(ctx, query, sql.Named("session", sessionID), sql.Named("limit", limit),
		sql.Named("include_notices", includeNotices))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var messages []llm.Message
	for rows.Next() {
		var msg llm.Message
		var toolCallsJSON, toolCallID, files string
		if err := rows.Scan(&msg.Role, &msg.Content, &toolCallsJSON, &toolCallID, &files); err != nil {
			continue
		}
		if toolCallID != "" {
			msg.ToolCallID = toolCallID
		}
		if toolCallsJSON != "" {
			_ = json.Unmarshal([]byte(toolCallsJSON), &msg.ToolCalls)
		}
		if files != "" {
			_ = json.Unmarshal([]byte(files), &msg.Attachments)
		}
		messages = append(messages, msg)
	}

	return messages, rows.Err()
}

// ChatHistoryPage reads older turns before an exclusive cursor. A live refresh
// can retain the first turn of the latest page while older pages stay in the DOM.
func (s *SessionStore) ChatHistoryPage(ctx context.Context, sessionID, before, from string) ([]llm.Message, string, error) {
	const query = `WITH eligible AS (
 SELECT rowid AS seq,id,role FROM agent_chat_messages WHERE session_id=@session
 AND (@before='' OR rowid < (SELECT rowid FROM agent_chat_messages WHERE session_id=@session AND id=@before))
 ), cutoff AS (
 SELECT COALESCE((SELECT seq FROM eligible WHERE id=@from),
 (SELECT MIN(seq) FROM (SELECT seq FROM eligible ORDER BY seq DESC LIMIT 60))) AS seq
 ), boundary AS (
 SELECT COALESCE((SELECT MAX(seq) FROM eligible WHERE role='user' AND seq<=(SELECT seq FROM cutoff)),(SELECT MIN(seq) FROM eligible)) AS seq
 )
 SELECT m.id,m.role,m.content,m.tool_calls,m.tool_call_id,m.files,EXISTS(SELECT 1 FROM eligible WHERE seq<(SELECT seq FROM boundary))
 FROM eligible e JOIN agent_chat_messages m ON m.rowid=e.seq WHERE e.seq>=(SELECT seq FROM boundary) ORDER BY e.seq`
	rows, err := s.db.QueryContext(ctx, query, sql.Named("session", sessionID), sql.Named("before", before), sql.Named("from", from))
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	var messages []llm.Message
	var cursor string
	for rows.Next() {
		var msg llm.Message
		var id, calls, files string
		var more bool
		if err := rows.Scan(&id, &msg.Role, &msg.Content, &calls, &msg.ToolCallID, &files, &more); err != nil {
			return nil, "", err
		}
		if more && len(messages) == 0 {
			cursor = id
		}
		if calls != "" {
			if err := json.Unmarshal([]byte(calls), &msg.ToolCalls); err != nil {
				return nil, "", err
			}
		}
		if files != "" {
			if err := json.Unmarshal([]byte(files), &msg.Attachments); err != nil {
				return nil, "", err
			}
		}
		messages = append(messages, msg)
	}
	return messages, cursor, rows.Err()
}

func (s *SessionStore) ClearSession(ctx context.Context, sessionID string) error {
	return s.clearSession(ctx, sessionID, false)
}

func (s *SessionStore) DeleteSession(ctx context.Context, sessionID string) error {
	return s.clearSession(ctx, sessionID, true)
}

func (s *SessionStore) clearSession(ctx context.Context, sessionID string, deleteMetadata bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if !deleteMetadata {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO agent_sessions (id, title, created_at, updated_at)
			SELECT ?, '', MIN(created_at), MAX(created_at) FROM agent_chat_messages WHERE session_id = ?
			HAVING COUNT(*) > 0 ON CONFLICT(id) DO NOTHING
		`, sessionID, sessionID); err != nil {
			return err
		}
	}

	if _, err := tx.ExecContext(ctx, "DELETE FROM agent_review_traces WHERE run_id IN (SELECT id FROM agent_review_runs WHERE session_id=?)", sessionID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM agent_review_runs WHERE session_id = ?", sessionID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM agent_session_memory_snapshots WHERE session_id = ?", sessionID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM agent_context_summaries WHERE session_id = ?", sessionID); err != nil {
		return err
	}
	var hasMemoryOrigins bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_table_info('agent_memories') WHERE name='source_message_id')").Scan(&hasMemoryOrigins); err != nil {
		return err
	}
	if hasMemoryOrigins {
		if _, err := tx.ExecContext(ctx, "UPDATE agent_memories SET source_message_id='', source_message_number=0 WHERE source_session=? AND source_message_id<>''", sessionID); err != nil {
			return err
		}
	}
	if err := historyindex.DeleteSession(ctx, tx, sessionID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM agent_chat_messages WHERE session_id = ?", sessionID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM agent_telegram_reads WHERE session_id = ?", sessionID); err != nil {
		return err
	}
	if deleteMetadata {
		if _, err := tx.ExecContext(ctx, "DELETE FROM agent_session_prompt_context WHERE session_id = ?", sessionID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM agent_sessions WHERE id = ?", sessionID); err != nil {
			return err
		}
	}
	err = tx.Commit()
	if err == nil {
		if s.vectors != nil {
			s.vectors.Changed(embedding.History, "")
		}
		s.Updates.Publish(sessionID, false)
	}
	return err
}

func (s *SessionStore) GetHistoryCount(ctx context.Context, sessionID string) (int, error) {
	query := `SELECT COUNT(*) FROM agent_chat_messages WHERE session_id = ?`
	var count int
	err := s.db.QueryRowContext(ctx, query, sessionID).Scan(&count)
	return count, err
}

// activeContext finds the last message covered by the saved summary.
const activeContext = `
	WITH snapshot AS (
		SELECT m.rowid AS boundary, s.through_id, s.content
		FROM agent_context_summaries s
		JOIN agent_chat_messages m ON m.id = s.through_id AND m.session_id = s.session_id
		WHERE s.session_id = @session
	), legacy_summary AS (
		SELECT content FROM agent_chat_messages
		WHERE session_id = @session AND role = 'system' AND content LIKE '[Conversation Context Summary]: %'
		ORDER BY rowid DESC LIMIT 1
	)
`

// GetSessionEstimatedTokens estimates tokens in the current model context.
func (s *SessionStore) GetSessionEstimatedTokens(ctx context.Context, sessionID string) (int, error) {
	query := activeContext + `
		SELECT COALESCE(SUM(LENGTH(content)), 0) + COALESCE((SELECT LENGTH(content) FROM snapshot), 0)
		FROM agent_chat_messages
		WHERE session_id = @session AND ` + modelHistoryRole + ` AND rowid > COALESCE((SELECT boundary FROM snapshot), 0)`
	var charCount int
	err := s.db.QueryRowContext(ctx, query, sql.Named("session", sessionID)).Scan(&charCount)
	return charCount * 10 / 35, err
}

func (s *SessionStore) GetModelHistory(ctx context.Context, sessionID string, limit int) ([]llm.Message, error) {
	if limit <= 0 {
		limit = 30
	}
	query := activeContext + `, tail AS (
		SELECT rowid
		FROM agent_chat_messages
		WHERE session_id = @session AND ` + modelHistoryRole + ` AND rowid > COALESCE((SELECT boundary FROM snapshot), 0)
		ORDER BY rowid DESC LIMIT @limit
	), first_turn AS (
		SELECT MAX(rowid) AS start
		FROM agent_chat_messages
		WHERE session_id = @session AND role = 'user'
		  AND rowid > COALESCE((SELECT boundary FROM snapshot), 0)
		  AND rowid <= (SELECT MIN(rowid) FROM tail)
	)
	SELECT 0, 'system', '[Conversation Context Summary]: ' || content, '', '', '', '' FROM snapshot
	UNION ALL
	SELECT 0, 'system', content, '', '', '', '' FROM legacy_summary WHERE NOT EXISTS (SELECT 1 FROM snapshot)
	UNION ALL
	SELECT m.rowid, role, content, tool_calls, tool_call_id, files, prefix
	FROM agent_chat_messages m
	WHERE session_id = @session AND ` + modelHistoryRole + ` AND m.rowid >= COALESCE((SELECT start FROM first_turn), (SELECT MIN(rowid) FROM tail))
	  AND NOT (role = 'system' AND content LIKE '[Conversation Context Summary]: %')
	ORDER BY 1`
	rows, err := s.db.QueryContext(ctx, query, sql.Named("session", sessionID), sql.Named("limit", limit))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var messages []llm.Message
	haveUser := false
	for rows.Next() {
		var order int64
		var msg llm.Message
		var toolCalls, files, prefix string
		if err := rows.Scan(&order, &msg.Role, &msg.Content, &toolCalls, &msg.ToolCallID, &files, &prefix); err != nil {
			return nil, err
		}
		msg.Content = stripWorkspaceGuidePrefix(prefix) + msg.Content
		haveUser = haveUser || msg.Role == llm.RoleUser
		isAssistantText := msg.Role == llm.RoleAssistant && toolCalls == ""
		if order != 0 && !haveUser && !isAssistantText {
			continue // A bounded history may start inside a tool exchange.
		}
		if toolCalls != "" {
			if err := json.Unmarshal([]byte(toolCalls), &msg.ToolCalls); err != nil {
				return nil, err
			}
		}
		if files != "" {
			var refs []llm.Attachment
			if err := json.Unmarshal([]byte(files), &refs); err != nil {
				return nil, err
			}
			msg.Content = attachments.ModelText(msg.Content, refs)
		}
		messages = append(messages, msg)
	}
	return completeToolExchanges(messages), rows.Err()
}

// Older sessions saved the automatic skill list in the user-message prefix.
func stripWorkspaceGuidePrefix(prefix string) string {
	for _, marker := range []string{
		"[Workspace guides: read the matching guide with file_ops.]\n",
		"[Available workspace guides: read a matching guide with file_ops before acting.]\n",
	} {
		before, rest, found := strings.Cut(prefix, marker)
		if !found {
			continue
		}
		for {
			line, next, more := strings.Cut(rest, "\n")
			if !more || !strings.HasPrefix(line, "skills/") || !strings.HasSuffix(line, "/SKILL.md") {
				return before + rest
			}
			rest = next
		}
	}
	return prefix
}

// A stopped turn may have persisted its tool plan before all calls ran.
func completeToolExchanges(history []llm.Message) []llm.Message {
	result := make([]llm.Message, 0, len(history))
	for i := 0; i < len(history); i++ {
		message := history[i]
		if message.Role == llm.RoleTool {
			continue
		}
		result = append(result, message)
		if len(message.ToolCalls) == 0 {
			continue
		}
		outputs := make(map[string]llm.Message)
		for i+1 < len(history) && history[i+1].Role == llm.RoleTool {
			i++
			outputs[history[i].ToolCallID] = history[i]
		}
		for _, call := range message.ToolCalls {
			output, ok := outputs[call.ID]
			if !ok {
				output = llm.Message{
					Role: llm.RoleTool, ToolCallID: call.ID,
					Content: `{"error":"No tool result was recorded for this call."}`,
				}
			}
			output.Name = call.Function.Name
			result = append(result, output)
		}
	}
	return result
}

type compactionSnapshot struct {
	previousID string
	throughID  string
	transcript string
}

func (s *SessionStore) snapshotForCompaction(ctx context.Context, sessionID string) (compactionSnapshot, error) {
	// Keep the latest two user turns intact, including any in-progress tool calls.
	query := activeContext + `
		SELECT m.id, role, content, tool_calls, files,
			COALESCE((SELECT through_id FROM snapshot), ''),
			COALESCE((SELECT content FROM snapshot), (SELECT content FROM legacy_summary), '')
		FROM agent_chat_messages m
		WHERE session_id = @session
			AND ` + modelHistoryRole + `
			AND NOT (role = 'system' AND content LIKE '[Conversation Context Summary]: %')
			AND m.rowid > COALESCE((SELECT boundary FROM snapshot), 0)
			AND m.rowid < (
				SELECT rowid FROM agent_chat_messages WHERE session_id = @session AND role = 'user'
				ORDER BY rowid DESC LIMIT 1 OFFSET 1
			)
		ORDER BY m.rowid`
	rows, err := s.db.QueryContext(ctx, query, sql.Named("session", sessionID))
	if err != nil {
		return compactionSnapshot{}, err
	}
	defer rows.Close()

	var snapshot compactionSnapshot
	var transcript strings.Builder
	for rows.Next() {
		var role, content, calls, files, previousSummary string
		if err := rows.Scan(&snapshot.throughID, &role, &content, &calls, &files, &snapshot.previousID, &previousSummary); err != nil {
			return compactionSnapshot{}, err
		}
		if transcript.Len() == 0 && previousSummary != "" {
			fmt.Fprintf(&transcript, "Previous summary: %s\n", previousSummary)
		}
		if files != "" {
			var refs []llm.Attachment
			if err := json.Unmarshal([]byte(files), &refs); err != nil {
				return compactionSnapshot{}, err
			}
			content = attachments.ModelText(content, refs)
		}
		if role == llm.RoleTool {
			content = compactExcerpt(content)
		}
		fmt.Fprintf(&transcript, "%s: %s\n", role, content)
		if calls != "" {
			fmt.Fprintf(&transcript, "tool calls: %s\n", compactExcerpt(calls))
		}
	}
	snapshot.transcript = transcript.String()
	return snapshot, rows.Err()
}

func compactExcerpt(content string) string {
	runes := []rune(content)
	if len(runes) <= 600 {
		return content
	}
	return string(runes[:300]) + " … [omitted] … " + string(runes[len(runes)-300:])
}

func (s *SessionStore) saveCompaction(ctx context.Context, sessionID string, snapshot compactionSnapshot, summary, notice string) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	// Reject results based on a superseded summary or on a transcript cleared while the model was running.
	result, err := tx.ExecContext(ctx, `
		INSERT INTO agent_context_summaries (session_id, through_id, content)
		SELECT @session, @through, @content
		WHERE EXISTS (SELECT 1 FROM agent_chat_messages WHERE session_id = @session AND id = @through)
		  AND COALESCE((SELECT through_id FROM agent_context_summaries WHERE session_id = @session), '') = @previous
		ON CONFLICT(session_id) DO UPDATE SET through_id = excluded.through_id, content = excluded.content`,
		sql.Named("session", sessionID), sql.Named("through", snapshot.throughID),
		sql.Named("previous", snapshot.previousID), sql.Named("content", summary))
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	if err != nil || count == 0 {
		return false, err
	}
	if notice != "" {
		if err := s.AddMessageTx(ctx, tx, sessionID, llm.Message{Role: RoleCompactionNotice, Content: notice}); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}

type SessionSummary struct {
	ID           string    `json:"id"`
	Title        string    `json:"title"`
	MessageCount int       `json:"message_count"`
	LastMessage  string    `json:"last_message"`
	LastActive   time.Time `json:"last_active"`
	LastReplyID  string    `json:"last_reply_id"`
	TelegramRead string    `json:"telegram_read"`
}

func (s SessionSummary) DisplayTitle() string {
	if s.Title != "" {
		return s.Title
	}
	if s.ID == "web-default" {
		return "گفتگوی اصلی"
	}
	return s.ID
}

// SetSessionTitle sets or updates the human/AI title for a session
func (s *SessionStore) SetSessionTitle(ctx context.Context, sessionID, title string) error {
	return s.setSessionTitle(ctx, sessionID, title, false)
}

func (s *SessionStore) setSessionTitle(ctx context.Context, sessionID, title string, onlyIfUntitled bool) error {
	query := `
	INSERT INTO agent_sessions (id, title, created_at, updated_at)
	SELECT ?, ?, ?, ?
	WHERE NOT ? OR EXISTS (SELECT 1 FROM agent_chat_messages WHERE session_id = ?)
	ON CONFLICT(id) DO UPDATE SET title = excluded.title, updated_at = excluded.updated_at
	WHERE NOT ? OR agent_sessions.title = ''`
	now := time.Now().UTC()
	_, err := s.db.ExecContext(ctx, query, sessionID, strings.TrimSpace(title), now, now, onlyIfUntitled, sessionID, onlyIfUntitled)
	if err == nil {
		s.Updates.Publish(sessionID, false)
	}
	return err
}

// GetSessionTitle retrieves the saved title for a session
func (s *SessionStore) GetSessionTitle(ctx context.Context, sessionID string) (string, error) {
	var title string
	err := s.db.QueryRowContext(ctx, "SELECT title FROM agent_sessions WHERE id = ?", sessionID).Scan(&title)
	if err != nil {
		if err == sql.ErrNoRows {
			return "", nil
		}
		return "", err
	}
	return title, nil
}

const completedReply = `role = 'assistant' AND COALESCE(tool_calls, '') IN ('', '[]') AND trim(content) <> ''`

// MarkSessionRead acknowledges the latest completed reply in an external conversation.
func (s *SessionStore) MarkSessionRead(ctx context.Context, sessionID string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO agent_telegram_reads (session_id, message_id)
		SELECT session_id, id FROM agent_chat_messages WHERE session_id = ? AND `+completedReply+`
		ORDER BY created_at DESC, rowid DESC LIMIT 1
		ON CONFLICT(session_id) DO UPDATE SET message_id = excluded.message_id`, sessionID)
	if err == nil {
		s.Updates.Publish(sessionID, false)
	}
	return err
}

// LatestActiveSession includes both message activity and newly opened conversations.
func (s *SessionStore) LatestActiveSession(ctx context.Context) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `
		WITH activity AS (
			SELECT id, updated_at FROM agent_sessions
			UNION ALL
			SELECT session_id, MAX(created_at) FROM agent_chat_messages GROUP BY session_id
		)
		SELECT id FROM activity GROUP BY id ORDER BY MAX(updated_at) DESC, id DESC LIMIT 1
	`).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "web-default", nil
	}
	return id, err
}

// ListSessions returns a list of all active sessions sorted by recency
func (s *SessionStore) ListSessions(ctx context.Context) ([]SessionSummary, error) {
	query := `
	WITH session_ids AS (
		SELECT session_id FROM agent_chat_messages
		UNION SELECT id FROM agent_sessions
	)
	SELECT ids.session_id,
	       COALESCE(s.title, ''),
	       COUNT(m1.id) as count,
	       COALESCE(MAX(m1.created_at), s.updated_at) as last_active,
	       COALESCE((SELECT substr(m2.content, 1, 91) FROM agent_chat_messages m2
	                 WHERE m2.session_id = ids.session_id AND
	                       (m2.role IN ('user', '` + RoleReviewNotice + `') OR (` + completedReply + `))
	                 ORDER BY m2.created_at DESC, m2.rowid DESC LIMIT 1), ''),
	       COALESCE((SELECT id FROM agent_chat_messages
	                 WHERE session_id = ids.session_id AND ` + completedReply + `
	                 ORDER BY created_at DESC, rowid DESC LIMIT 1), ''),
	       COALESCE(r.message_id, '')
	FROM session_ids ids
	LEFT JOIN agent_chat_messages m1 ON m1.session_id = ids.session_id
	LEFT JOIN agent_sessions s ON s.id = ids.session_id
	LEFT JOIN agent_telegram_reads r ON r.session_id = ids.session_id
	GROUP BY ids.session_id
	ORDER BY last_active DESC, ids.session_id`

	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var sessions []SessionSummary
	hasDefault := false
	for rows.Next() {
		var sm SessionSummary
		var rawTime any
		if err := rows.Scan(&sm.ID, &sm.Title, &sm.MessageCount, &rawTime, &sm.LastMessage, &sm.LastReplyID, &sm.TelegramRead); err != nil {
			return nil, err
		}
		if t, ok := rawTime.(time.Time); ok {
			sm.LastActive = t
		}
		if sm.ID == "web-default" {
			hasDefault = true
		}
		if preview := []rune(strings.Join(strings.Fields(sm.LastMessage), " ")); len(preview) > 90 {
			sm.LastMessage = string(preview[:90]) + "…"
		} else {
			sm.LastMessage = string(preview)
		}
		sessions = append(sessions, sm)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	if !hasDefault {
		defTitle, _ := s.GetSessionTitle(ctx, "web-default")
		sessions = append([]SessionSummary{{
			ID:           "web-default",
			Title:        defTitle,
			MessageCount: 0,
			LastMessage:  "",
		}}, sessions...)
	}

	return sessions, nil
}
