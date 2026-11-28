package types

// AuthInfo holds authenticated user information extracted from the context.
type AuthInfo struct {
	UserID      string
	Username    string
	Roles       []string
	Permissions []Permission
}

// NewCLIAuthInfo returns an AuthInfo representing a CLI system operator with full permissions.
func NewCLIAuthInfo() *AuthInfo {
	return &AuthInfo{
		UserID:      "cli-system",
		Username:    "cli",
		Roles:       []string{"admin"},
		Permissions: AllPermissions,
	}
}
