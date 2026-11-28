package types

import "time"

// CacheKey represents keys used for storing values in cache.
type CacheKey string

const (
	CacheKeyCaptcha CacheKey = "captcha:%s"
	RedisKeyCaptcha CacheKey = "captcha:%s" // backwards compatibility
)

const (
	CacheTTLCaptcha time.Duration = 5 * time.Minute
	RedisTTLCaptcha time.Duration = 5 * time.Minute // backwards compatibility
)

// ContextKey represents keys used for storing values in Gin context.
type ContextKey string

const (
	ContextKeyUserID     ContextKey = "userId"
	ContextKeyAuthInfo   ContextKey = "authInfo"
	ContextKeyAuthMethod ContextKey = "authMethod"
)

// Permission defines specific API access levels
type Permission string

const (
	PermissionRegisterUser     Permission = "user:register"
	PermissionGetOwnUser       Permission = "user:get_own"
	PermissionUpdateUser       Permission = "user:update"
	PermissionListUsers        Permission = "user:list"
	PermissionDeleteUser       Permission = "user:delete"
	PermissionAgentChat        Permission = "agent:chat"
	PermissionAgentPromptRead  Permission = "agent:prompt_read"
	PermissionAgentPromptWrite Permission = "agent:prompt_write"
)

var AllPermissions = []Permission{
	PermissionRegisterUser,
	PermissionGetOwnUser,
	PermissionUpdateUser,
	PermissionListUsers,
	PermissionDeleteUser,
	PermissionAgentChat,
	PermissionAgentPromptRead,
	PermissionAgentPromptWrite,
}
