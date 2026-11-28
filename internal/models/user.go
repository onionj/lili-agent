package models

import (
	"time"
)

// User represents a user in the system.
type User struct {
	ID            string     `json:"id"`
	Username      string     `json:"username"`
	DisplayName   string     `json:"displayName,omitempty"`
	PasswordHash  string     `json:"-"`
	Roles         []string   `json:"roles"`
	IsActive      bool       `json:"isActive"`
	CreatedAt     time.Time  `json:"createdAt"`
	UpdatedAt     time.Time  `json:"updatedAt"`
	DeletedAt     *time.Time `json:"deletedAt,omitempty"`
	DeletedReason string     `json:"deletedReason,omitempty"`
}
