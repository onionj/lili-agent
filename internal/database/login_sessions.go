package database

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"time"

	"github.com/onionj/lili-agent/internal/models"
	"github.com/onionj/lili-agent/pkg/jwtutil"
)

func tokenHash(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

func (m *UserManager) OpenLogin(ctx context.Context, user *models.User, session *SessionData, limit int) error {
	if limit < 1 {
		limit = 5
	}
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "DELETE FROM login_sessions WHERE expires<=unixepoch()"); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO login_sessions(user_id,access_hash,refresh_hash,expires)
 SELECT id,?,?,? FROM users WHERE id=? AND password_hash=? AND username=? AND is_active=1 AND deleted_at IS NULL`,
		tokenHash(session.Token), tokenHash(session.RefreshToken), time.Now().Add(jwtutil.RefreshTokenTTL).Unix(), user.ID, user.PasswordHash, user.Username)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return sql.ErrNoRows
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM login_sessions WHERE id IN (SELECT id FROM login_sessions WHERE user_id=? ORDER BY id DESC LIMIT -1 OFFSET ?)`, user.ID, limit)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (m *UserManager) HasLogin(ctx context.Context, userID, token string, refresh bool) bool {
	column := "access_hash"
	if refresh {
		column = "refresh_hash"
	}
	var found int
	return m.db.QueryRowContext(ctx, "SELECT 1 FROM login_sessions WHERE user_id=? AND "+column+"=? AND expires>unixepoch()", userID, tokenHash(token)).Scan(&found) == nil
}

func (m *UserManager) RotateLogin(ctx context.Context, userID, old string, pair *SessionData) bool {
	result, err := m.db.ExecContext(ctx, `UPDATE login_sessions SET access_hash=?,refresh_hash=?,expires=? WHERE user_id=? AND refresh_hash=? AND expires>unixepoch()`, tokenHash(pair.Token), tokenHash(pair.RefreshToken), time.Now().Add(jwtutil.RefreshTokenTTL).Unix(), userID, tokenHash(old))
	if err != nil {
		return false
	}
	n, err := result.RowsAffected()
	return err == nil && n == 1
}
func (m *UserManager) CloseLogin(ctx context.Context, token string) error {
	hash := tokenHash(token)
	_, err := m.db.ExecContext(ctx, "DELETE FROM login_sessions WHERE access_hash=? OR refresh_hash=?", hash, hash)
	return err
}
