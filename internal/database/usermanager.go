package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/onionj/lili-agent/internal/models"
)

// UserManager manages user-related database operations with SQLite.
type UserManager struct {
	db *sql.DB
}

// NewUserManager creates a new UserManager
func NewUserManager(db *sql.DB) *UserManager {
	return &UserManager{
		db: db,
	}
}

func scanUser(row interface {
	Scan(dest ...any) error
}) (*models.User, error) {
	var user models.User
	var rolesJSON string
	var isActiveInt int
	var deletedAt sql.NullTime
	var deletedReason sql.NullString

	err := row.Scan(
		&user.ID,
		&user.Username,
		&user.DisplayName,
		&user.PasswordHash,
		&rolesJSON,
		&isActiveInt,
		&user.CreatedAt,
		&user.UpdatedAt,
		&deletedAt,
		&deletedReason,
	)
	if err != nil {
		return nil, err
	}

	user.IsActive = (isActiveInt == 1)
	if deletedAt.Valid {
		user.DeletedAt = &deletedAt.Time
	}
	if deletedReason.Valid {
		user.DeletedReason = deletedReason.String
	}

	if err := json.Unmarshal([]byte(rolesJSON), &user.Roles); err != nil {
		user.Roles = []string{}
	}

	return &user, nil
}

// GetByUsername retrieves an active user by their username
func (m *UserManager) GetByUsername(ctx context.Context, username string) (*models.User, error) {
	query := `
	SELECT id, username, display_name, password_hash, roles, is_active, created_at, updated_at, deleted_at, deleted_reason
	FROM users
	WHERE username = ? AND deleted_at IS NULL`

	row := m.db.QueryRowContext(ctx, query, username)
	return scanUser(row)
}

// GetByID retrieves a user by their ID
func (m *UserManager) GetByID(ctx context.Context, id string) (*models.User, error) {
	query := `
	SELECT id, username, display_name, password_hash, roles, is_active, created_at, updated_at, deleted_at, deleted_reason
	FROM users
	WHERE id = ? AND deleted_at IS NULL`

	row := m.db.QueryRowContext(ctx, query, id)
	return scanUser(row)
}

// GetByUsernameIncludingDeleted retrieves a user regardless of soft-delete state
func (m *UserManager) GetByUsernameIncludingDeleted(ctx context.Context, username string) (*models.User, error) {
	query := `
	SELECT id, username, display_name, password_hash, roles, is_active, created_at, updated_at, deleted_at, deleted_reason
	FROM users
	WHERE username = ?`

	row := m.db.QueryRowContext(ctx, query, username)
	return scanUser(row)
}

// SoftDelete marks a user as deleted with a reason
func (m *UserManager) SoftDelete(ctx context.Context, id string, reason string) error {
	query := `
	UPDATE users
	SET deleted_at = ?, deleted_reason = ?
	WHERE id = ? AND deleted_at IS NULL`

	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "DELETE FROM login_sessions WHERE user_id=?", id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, query, time.Now().UTC(), reason, id); err != nil {
		return err
	}
	return tx.Commit()
}

// Restore clears the soft delete on a user
func (m *UserManager) Restore(ctx context.Context, id string) error {
	query := `
	UPDATE users
	SET deleted_at = NULL, deleted_reason = ''
	WHERE id = ?`

	_, err := m.db.ExecContext(ctx, query, id)
	return err
}

// UserLabel pairs a username with its display name
type UserLabel struct {
	Username    string
	DisplayName string
}

// GetUserLabelsByIDs returns a map of user ID to username/display-name
func (m *UserManager) GetUserLabelsByIDs(ctx context.Context, ids []string) (map[string]UserLabel, error) {
	result := make(map[string]UserLabel, len(ids))
	if len(ids) == 0 {
		return result, nil
	}

	placeholders := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		placeholders[i] = "?"
		args[i] = id
	}

	query := `SELECT id, username, display_name FROM users WHERE id IN (` + strings.Join(placeholders, ",") + `) AND deleted_at IS NULL`
	rows, err := m.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var id, username, displayName string
		if err := rows.Scan(&id, &username, &displayName); err != nil {
			continue
		}
		result[id] = UserLabel{Username: username, DisplayName: displayName}
	}
	return result, nil
}

// Create inserts a new user into the database
func (m *UserManager) Create(ctx context.Context, user *models.User) error {
	if user.ID == "" {
		user.ID = uuid.New().String()
	}
	now := time.Now().UTC()
	if user.CreatedAt.IsZero() {
		user.CreatedAt = now
	}
	user.UpdatedAt = now

	rolesJSON, err := json.Marshal(user.Roles)
	if err != nil {
		return err
	}

	isActiveInt := 0
	if user.IsActive {
		isActiveInt = 1
	}

	query := `
	INSERT INTO users (id, username, display_name, password_hash, roles, is_active, created_at, updated_at, deleted_at, deleted_reason)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

	_, err = m.db.ExecContext(ctx, query,
		user.ID,
		user.Username,
		user.DisplayName,
		user.PasswordHash,
		string(rolesJSON),
		isActiveInt,
		user.CreatedAt,
		user.UpdatedAt,
		user.DeletedAt,
		user.DeletedReason,
	)
	return err
}

// Update updates a user in the database
func (m *UserManager) Update(ctx context.Context, user *models.User) error {
	user.UpdatedAt = time.Now().UTC()

	rolesJSON, err := json.Marshal(user.Roles)
	if err != nil {
		return err
	}

	isActiveInt := 0
	if user.IsActive {
		isActiveInt = 1
	}

	query := `
	UPDATE users
	SET username = ?, display_name = ?, password_hash = ?, roles = ?, is_active = ?, updated_at = ?
	WHERE id = ?`

	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `DELETE FROM login_sessions WHERE user_id IN (SELECT id FROM users WHERE id=? AND (password_hash<>? OR roles<>? OR is_active<>?))`, user.ID, user.PasswordHash, string(rolesJSON), isActiveInt)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, query,
		user.Username,
		user.DisplayName,
		user.PasswordHash,
		string(rolesJSON),
		isActiveInt,
		user.UpdatedAt,
		user.ID,
	)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// List retrieves a paginated list of users from the database
func (m *UserManager) List(ctx context.Context, page, perPage int, usernameFilter string) ([]*models.User, int64, error) {
	if page < 1 {
		page = 1
	}
	if perPage < 1 {
		perPage = 10
	}
	offset := (page - 1) * perPage

	var whereClauses []string
	var args []any

	whereClauses = append(whereClauses, "deleted_at IS NULL")
	if usernameFilter != "" {
		whereClauses = append(whereClauses, "username LIKE ?")
		args = append(args, "%"+usernameFilter+"%")
	}

	whereSQL := " WHERE " + strings.Join(whereClauses, " AND ")

	var total int64
	countQuery := "SELECT COUNT(*) FROM users" + whereSQL
	if err := m.db.QueryRowContext(ctx, countQuery, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	selectQuery := `
	SELECT id, username, display_name, password_hash, roles, is_active, created_at, updated_at, deleted_at, deleted_reason
	FROM users` + whereSQL + ` ORDER BY created_at DESC LIMIT ? OFFSET ?`

	selectArgs := append(args, perPage, offset)
	rows, err := m.db.QueryContext(ctx, selectQuery, selectArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var users []*models.User
	for rows.Next() {
		user, err := scanUser(rows)
		if err != nil {
			return nil, 0, err
		}
		users = append(users, user)
	}

	return users, total, nil
}

// ChangeCredentials updates only the verified account and revokes its logins atomically.
func (m *UserManager) ChangeCredentials(ctx context.Context, user *models.User, username, hash string) error {
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE users SET username=?,password_hash=?,updated_at=?
		WHERE id=? AND username=? AND password_hash=? AND deleted_at IS NULL AND is_active=1
		AND NOT EXISTS (SELECT 1 FROM users WHERE username=? AND id<>?)`,
		username, hash, time.Now().UTC(), user.ID, user.Username, user.PasswordHash, username, user.ID)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return sql.ErrNoRows
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM login_sessions WHERE user_id=?", user.ID); err != nil {
		return err
	}
	return tx.Commit()
}
