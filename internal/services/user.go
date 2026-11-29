package services

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/database"
	"github.com/onionj/lili-agent/internal/models"
	"github.com/onionj/lili-agent/internal/types"
	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/onionj/lili-agent/pkg/password"
)

// UserService provides user-related business logic.
type UserService struct {
	userManager  *database.UserManager
	roleManager  *database.RoleManager
	logger       *logger.Logger
	env          *envs.Env
	cacheManager *database.CacheManager
}

// NewUserService creates a new UserService.
func NewUserService(userManager *database.UserManager, roleManager *database.RoleManager, logger *logger.Logger, env *envs.Env, cacheManager *database.CacheManager) *UserService {
	return &UserService{
		userManager:  userManager,
		roleManager:  roleManager,
		logger:       logger,
		env:          env,
		cacheManager: cacheManager,
	}
}

// CreateUser creates a new user.
func (s *UserService) CreateUser(ctx context.Context, creatorInfo *types.AuthInfo, username, pw, displayName string, roles []string) (*models.User, *types.APIError) {
	// Get permissions for roles being assigned
	assignedPermissions := s.roleManager.GetPermissionsForRoles(roles)

	// Check if creator has all necessary permissions
	for _, p := range assignedPermissions {
		hasPermission := slices.Contains(creatorInfo.Permissions, p)
		if !hasPermission {
			return nil, types.ErrUnauthorized
		}
	}

	if apiErr := s.validateRoles(ctx, roles); apiErr != nil {
		return nil, apiErr
	}

	// Check if user already exists
	if _, err := s.userManager.GetByUsernameIncludingDeleted(ctx, username); err == nil {
		s.logger.Warn("attempt to create user that already exists", map[string]any{"username": username})
		return nil, types.ErrAlreadyExistObject
	}

	hashedPassword, err := password.Hash(pw)
	if err != nil {
		s.logger.Error("failed to hash password", map[string]any{"error": err})
		return nil, types.ErrInternalError
	}

	user := &models.User{
		Username:     username,
		DisplayName:  displayName,
		PasswordHash: hashedPassword,
		Roles:        roles,
		IsActive:     true,
	}

	if err := s.userManager.Create(ctx, user); err != nil {
		s.logger.Error("failed to create user", map[string]any{"error": err})
		return nil, types.ErrInternalError
	}

	return user, nil
}

func (s *UserService) validateRoles(ctx context.Context, roles []string) *types.APIError {
	for _, name := range roles {
		if _, err := s.roleManager.GetByName(ctx, name); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				s.logger.Warn("attempt to assign non-existent role to user", map[string]any{"role": name})
				return types.ErrBadRequest.WithError(fmt.Errorf("role %s does not exist", name))
			}
			s.logger.Error("failed to get role by name", map[string]any{"error": err, "role": name})
			return types.ErrInternalError
		}
	}
	return nil
}

// GetUserByID retrieves a user by ID.
func (s *UserService) GetUserByID(ctx context.Context, userID string) (*models.User, *types.APIError) {
	user, err := s.userManager.GetByID(ctx, userID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, types.ErrNotFound
		}
		s.logger.Error("failed to get user by ID", map[string]any{"error": err, "userID": userID})
		return nil, types.ErrInternalError
	}
	return user, nil
}

// UpdateUser updates a user.
func (s *UserService) UpdateUser(ctx context.Context, updaterInfo *types.AuthInfo, userID string, req *types.UpdateUserRequest) (*models.User, *types.APIError) {
	user, err := s.userManager.GetByID(ctx, userID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, types.ErrNotFound
		}
		s.logger.Error("failed to get user by ID", map[string]any{"error": err, "userID": userID})
		return nil, types.ErrInternalError
	}

	// Check for username duplication if username is being updated
	if req.Username != nil && *req.Username != user.Username {
		existingUser, err := s.userManager.GetByUsernameIncludingDeleted(ctx, *req.Username)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			s.logger.Error("failed to get user by username", map[string]any{"error": err, "username": *req.Username})
			return nil, types.ErrInternalError
		}
		if existingUser != nil {
			return nil, types.ErrAlreadyExistObject
		}
		user.Username = *req.Username
	}

	// Check if updater has permission to update roles
	if req.Roles != nil {
		assignedPermissions := s.roleManager.GetPermissionsForRoles(req.Roles)
		for _, p := range assignedPermissions {
			hasPermission := slices.Contains(updaterInfo.Permissions, p)
			if !hasPermission {
				return nil, types.ErrUnauthorized
			}
		}
		if apiErr := s.validateRoles(ctx, req.Roles); apiErr != nil {
			return nil, apiErr
		}
		user.Roles = req.Roles
	}

	// Update password if provided
	if req.Password != nil {
		hashedPassword, err := password.Hash(*req.Password)
		if err != nil {
			s.logger.Error("failed to hash password", map[string]any{"error": err})
			return nil, types.ErrInternalError
		}
		user.PasswordHash = hashedPassword
	}

	// Update display name if provided
	if req.DisplayName != nil {
		user.DisplayName = *req.DisplayName
	}

	// Update isActive if provided
	if req.IsActive != nil {
		user.IsActive = *req.IsActive
	}

	// Update user in database
	if err := s.userManager.Update(ctx, user); err != nil {
		s.logger.Error("failed to update user", map[string]any{"error": err, "userID": userID})
		return nil, types.ErrInternalError
	}

	// A changed password, role set or active flag ends the user's current session
	if s.cacheManager != nil && (req.Password != nil || req.Roles != nil || req.IsActive != nil) {
		if err := s.cacheManager.DeleteSession(ctx, user.ID); err != nil {
			s.logger.Error("failed to end session after user update", map[string]any{"error": err})
		}
	}

	return user, nil
}

// ListUsers retrieves a paginated list of users.
func (s *UserService) ListUsers(ctx context.Context, page, perPage int, usernameFilter string) ([]*models.User, int64, *types.APIError) {
	users, total, err := s.userManager.List(ctx, page, perPage, usernameFilter)
	if err != nil {
		s.logger.Error("failed to list users", map[string]any{"error": err})
		return nil, 0, types.ErrInternalError
	}
	return users, total, nil
}
