package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/onionj/lili-agent/internal/models"
	"github.com/onionj/lili-agent/internal/types"
)

// RoleManager manages role-related database operations with SQLite.
type RoleManager struct {
	db *sql.DB
}

// NewRoleManager creates a new RoleManager.
func NewRoleManager(db *sql.DB) *RoleManager {
	return &RoleManager{
		db: db,
	}
}

// Create creates a new role.
func (m *RoleManager) Create(ctx context.Context, role *models.Role) error {
	if role.ID == "" {
		role.ID = uuid.New().String()
	}
	now := time.Now().UTC()
	if role.CreatedAt.IsZero() {
		role.CreatedAt = now
	}
	role.UpdatedAt = now

	permsJSON, err := json.Marshal(role.Permissions)
	if err != nil {
		return err
	}

	query := `INSERT OR REPLACE INTO roles (id, name, permissions, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`
	_, err = m.db.ExecContext(ctx, query, role.ID, role.Name, string(permsJSON), role.CreatedAt, role.UpdatedAt)
	return err
}

// GetByName retrieves a role by its name.
func (m *RoleManager) GetByName(ctx context.Context, name string) (*models.Role, error) {
	var role models.Role
	var permsJSON string

	query := `SELECT id, name, permissions, created_at, updated_at FROM roles WHERE name = ?`
	err := m.db.QueryRowContext(ctx, query, name).Scan(&role.ID, &role.Name, &permsJSON, &role.CreatedAt, &role.UpdatedAt)
	if err != nil {
		return nil, err
	}

	if err := json.Unmarshal([]byte(permsJSON), &role.Permissions); err != nil {
		return nil, err
	}

	return &role, nil
}

// GetPermissionsForRoles retrieves deduplicated permissions for the given roles.
func (m *RoleManager) GetPermissionsForRoles(roles []string) []types.Permission {
	if len(roles) == 0 {
		return nil
	}

	placeholders := make([]string, len(roles))
	args := make([]any, len(roles))
	for i, r := range roles {
		placeholders[i] = "?"
		args[i] = r
	}

	query := `SELECT permissions FROM roles WHERE name IN (` + strings.Join(placeholders, ",") + `)`
	rows, err := m.db.Query(query, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()

	permissionSet := make(map[types.Permission]struct{})
	for rows.Next() {
		var permsJSON string
		if err := rows.Scan(&permsJSON); err != nil {
			continue
		}
		var perms []types.Permission
		if err := json.Unmarshal([]byte(permsJSON), &perms); err != nil {
			continue
		}
		for _, p := range perms {
			permissionSet[p] = struct{}{}
		}
	}

	permissions := make([]types.Permission, 0, len(permissionSet))
	for p := range permissionSet {
		permissions = append(permissions, p)
	}

	return permissions
}
