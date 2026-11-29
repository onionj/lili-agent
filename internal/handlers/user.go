package handlers

import (
	"math"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/onionj/lili-agent/internal/middleware"
	"github.com/onionj/lili-agent/internal/response"
	"github.com/onionj/lili-agent/internal/services"
	"github.com/onionj/lili-agent/internal/types"
	"github.com/onionj/lili-agent/pkg/logger"
)

// UserHandler handles user-related HTTP requests.
type UserHandler struct {
	userService *services.UserService
	logger      *logger.Logger
}

// NewUserHandler creates a new UserHandler.
func NewUserHandler(userService *services.UserService, logger *logger.Logger) *UserHandler {
	return &UserHandler{
		userService: userService,
		logger:      logger,
	}
}

// @Summary Register a new user
// @Tags users
// @Accept json
// @Produce json
// @Param user body types.CreateUserRequest true "User registration details"
// @Success 201 {object} types.UserResponseWrapper
// @Security CookieAuth
// @Router /users/register [post]
func (h *UserHandler) Register(c *gin.Context) {
	var req types.CreateUserRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, types.ErrBadRequest.WithError(err))
		return
	}
	authInfo, exists := middleware.GetAuthInfo(c)
	if !exists {
		response.Error(c, types.ErrUnauthorized)
		return
	}
	user, apiErr := h.userService.CreateUser(
		c.Request.Context(), authInfo, req.Username, req.Password, req.DisplayName, req.Roles)
	if apiErr != nil {
		response.Error(c, apiErr)
		return
	}
	safeUser := &types.UserResponse{
		ID:          user.ID,
		Username:    user.Username,
		DisplayName: user.DisplayName,
		Roles:       user.Roles,
	}
	response.Success(c, http.StatusCreated, safeUser)
}

// @Summary Get own user profile
// @Tags users
// @Accept json
// @Produce json
// @Success 200 {object} types.UserResponseWrapper
// @Security CookieAuth
// @Router /users/own [get]
func (h *UserHandler) GetOwnProfile(c *gin.Context) {
	authInfo, exists := middleware.GetAuthInfo(c)
	if !exists {
		response.Error(c, types.ErrUnauthorized)
		return
	}
	userResp, apiErr := h.userService.GetUserByID(c.Request.Context(), authInfo.UserID)
	if apiErr != nil {
		response.Error(c, apiErr)
		return
	}
	userSafeResp := &types.UserResponse{
		ID:          userResp.ID,
		Username:    userResp.Username,
		DisplayName: userResp.DisplayName,
		Roles:       userResp.Roles,
	}
	response.Success(c, http.StatusOK, userSafeResp)
}

// @Summary Update a user
// @Tags users
// @Accept json
// @Produce json
// @Param id path string true "User ID"
// @Param user body types.UpdateUserRequest true "User update details"
// @Success 200 {object} types.UserResponseWrapper
// @Security CookieAuth
// @Router /users/{id} [put]
func (h *UserHandler) UpdateUser(c *gin.Context) {
	var req types.UpdateUserRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, types.ErrBadRequest.WithError(err))
		return
	}

	authInfo, exists := middleware.GetAuthInfo(c)
	if !exists {
		response.Error(c, types.ErrUnauthorized)
		return
	}

	userID := c.Param("id")
	user, apiErr := h.userService.UpdateUser(c.Request.Context(), authInfo, userID, &req)
	if apiErr != nil {
		response.Error(c, apiErr)
		return
	}

	safeUser := &types.UserResponse{
		ID:          user.ID,
		Username:    user.Username,
		DisplayName: user.DisplayName,
		Roles:       user.Roles,
	}
	response.Success(c, http.StatusOK, safeUser)
}

// @Summary List users
// @Tags users
// @Accept json
// @Produce json
// @Param page query int false "Page number"
// @Param per_page query int false "Number of users per page"
// @Param username query string false "Username filter"
// @Success 200 {object} types.UserListResponseWrapper
// @Security CookieAuth
// @Router /users [get]
func (h *UserHandler) ListUsers(c *gin.Context) {
	page, pageErr := strconv.Atoi(c.DefaultQuery("page", "1"))
	perPage, perPageErr := strconv.Atoi(c.DefaultQuery("per_page", "10"))
	if pageErr != nil || perPageErr != nil || page < 1 || perPage < 1 || page-1 > math.MaxInt/perPage {
		response.Error(c, types.ErrBadRequest)
		return
	}
	usernameFilter, _ := c.GetQuery("username")

	users, total, apiErr := h.userService.ListUsers(c.Request.Context(), page, perPage, usernameFilter)
	if apiErr != nil {
		response.Error(c, apiErr)
		return
	}

	userResponses := make([]types.UserResponse, len(users))
	for i, user := range users {
		userResponses[i] = types.UserResponse{
			ID:          user.ID,
			Username:    user.Username,
			DisplayName: user.DisplayName,
			Roles:       user.Roles,
		}
	}

	totalPages := total / int64(perPage)
	if total%int64(perPage) != 0 {
		totalPages++
	}

	response.Success(c, http.StatusOK, &types.UserListResponse{
		Users:      userResponses,
		Total:      total,
		Page:       page,
		PerPage:    perPage,
		TotalPages: int(totalPages),
	})
}

// RegisterRoutes registers user-related routes on the provided router group.
func (h *UserHandler) RegisterRoutes(parent *gin.RouterGroup, requirePermission func(types.Permission) gin.HandlerFunc, authMiddleware gin.HandlerFunc) {
	userRoutes := parent.Group("/users", authMiddleware)
	userRoutes.POST("/register", requirePermission(types.PermissionRegisterUser), h.Register)
	userRoutes.GET("/own", requirePermission(types.PermissionGetOwnUser), h.GetOwnProfile)
	userRoutes.PUT("/:id", requirePermission(types.PermissionUpdateUser), h.UpdateUser)
	userRoutes.GET("", requirePermission(types.PermissionListUsers), h.ListUsers)
}
