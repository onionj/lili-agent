package types

// UserResponse represents the response returned after a user is created or fetched.
type UserResponse struct {
	ID          string   `json:"id"`
	Username    string   `json:"username"`
	DisplayName string   `json:"displayName,omitempty"`
	Roles       []string `json:"roles"`
}

type UserResponseWrapper = APIResponse[UserResponse]

// CreateUserRequest defines the request body for creating a new user.
type CreateUserRequest struct {
	Username    string   `json:"username" binding:"required,min=3,max=100"`
	Password    string   `json:"password" binding:"required,min=12,max=128"`
	DisplayName string   `json:"displayName" binding:"omitempty,max=200"`
	Roles       []string `json:"roles" binding:"required,max=20,dive,min=1,max=100"`
}

// UpdateUserRequest defines the request body for updating a user.
type UpdateUserRequest struct {
	Username    *string  `json:"username" binding:"omitempty,min=3,max=100"`
	Password    *string  `json:"password" binding:"omitempty,min=12,max=128"`
	DisplayName *string  `json:"displayName" binding:"omitempty,max=200"`
	Roles       []string `json:"roles" binding:"omitempty,max=20,dive,min=1,max=100"`
	IsActive    *bool    `json:"isActive"`
}

// UserListResponse represents the paginated list of users.
type UserListResponse struct {
	Users      []UserResponse `json:"users"`
	Total      int64          `json:"total"`
	Page       int            `json:"page"`
	PerPage    int            `json:"per_page"`
	TotalPages int            `json:"total_pages"`
}

type UserListResponseWrapper = APIResponse[UserListResponse]
