package models

import (
	"time"

	"github.com/onionj/lili-agent/internal/types"
)

// Role represents a user role with associated permissions.
type Role struct {
	ID          string             `json:"id"`
	Name        string             `json:"name"`
	Permissions []types.Permission `json:"permissions"`
	CreatedAt   time.Time          `json:"createdAt"`
	UpdatedAt   time.Time          `json:"updatedAt"`
}
