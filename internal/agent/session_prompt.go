package agent

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/onionj/lili-agent/internal/prompt"
)

type sessionLanguageKey struct{}

// WithSessionLanguage supplies the language selected by the web user for new sessions.
func WithSessionLanguage(ctx context.Context, language string) context.Context {
	return context.WithValue(ctx, sessionLanguageKey{}, language)
}

func (a *Agent) sessionLanguage(ctx context.Context) string {
	if language, _ := ctx.Value(sessionLanguageKey{}).(string); language != "" {
		return language
	}
	return a.GetConfig().DefaultLanguage
}

// CreateSession records the web conversation and its prompt environment together.
func (s *SessionStore) CreateSession(ctx context.Context, sessionID, language string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UTC()
	if _, err := tx.ExecContext(ctx, "INSERT INTO agent_sessions (id, created_at, updated_at) VALUES (?, ?, ?)", sessionID, now, now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO agent_session_prompt_context (session_id, created_at, language) VALUES (?, ?, ?)", sessionID, now, language); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *SessionStore) promptEnvironment(ctx context.Context, sessionID, language string, now time.Time, persist bool) (prompt.Environment, error) {
	var env prompt.Environment
	const selectEnvironment = "SELECT created_at, language FROM agent_session_prompt_context WHERE session_id = ?"
	err := s.db.QueryRowContext(ctx, selectEnvironment, sessionID).Scan(&env.CreatedAt, &env.Language)
	if !errors.Is(err, sql.ErrNoRows) {
		return env, err
	}

	env = prompt.Environment{CreatedAt: now.UTC(), Language: language}
	// Older conversations have a creation date but did not record their language.
	const selectCreation = `
		SELECT created_at FROM (
			SELECT created_at FROM agent_sessions WHERE id = ?
			UNION ALL
			SELECT created_at FROM (
				SELECT created_at FROM agent_chat_messages WHERE session_id = ? ORDER BY created_at LIMIT 1
			)
		) ORDER BY created_at LIMIT 1`
	err = s.db.QueryRowContext(ctx, selectCreation, sessionID, sessionID).Scan(&env.CreatedAt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return env, err
	}
	if !persist {
		return env, nil
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO agent_session_prompt_context (session_id, created_at, language)
		VALUES (?, ?, ?) ON CONFLICT(session_id) DO NOTHING`, sessionID, env.CreatedAt, env.Language)
	if err != nil {
		return env, err
	}
	err = s.db.QueryRowContext(ctx, selectEnvironment, sessionID).Scan(&env.CreatedAt, &env.Language)
	return env, err
}
