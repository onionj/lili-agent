package types

import "time"

// CaptchaResponse is a one-time image challenge.
type CaptchaResponse struct {
	ID    string `json:"id"`
	Image string `json:"image"`
}

type CaptchaResponseWrapper = APIResponse[CaptchaResponse]

// LoginRequest is the login form. The captcha comes from GET /captcha.
type LoginRequest struct {
	Username      string `json:"username" binding:"required,min=3,max=100"`
	Password      string `json:"password" binding:"required,min=1,max=256"`
	CaptchaID     string `json:"captchaId" binding:"required"`
	CaptchaAnswer string `json:"captchaAnswer" binding:"required"`
}

// LoginResponse carries the user only: tokens are set as HttpOnly cookies, never in the body.
type LoginResponse struct {
	User UserResponse `json:"user"`
}

type LoginResponseWrapper = APIResponse[LoginResponse]

// Login lockout: failed attempts per username before it is refused for the window.
const (
	LoginFailLimit  = 10
	LoginFailWindow = 15 * time.Minute
)
