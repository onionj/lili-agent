package testutil

import (
	"bytes"
	"encoding/json"
	"net/http"

	"github.com/onionj/lili-agent/internal/types"
)

// Login runs login and returns the session cookies and status code
func Login(baseURL, username, password string) ([]*http.Cookie, int, error) {
	resp, err := http.Get(baseURL + "/api/v1/captcha")
	if err != nil {
		return nil, 0, err
	}
	var cap struct {
		Data types.CaptchaResponse `json:"data"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&cap)
	resp.Body.Close()

	body, _ := json.Marshal(types.LoginRequest{
		Username:      username,
		Password:      password,
		CaptchaID:     cap.Data.ID,
		CaptchaAnswer: "test",
	})
	resp, err = http.Post(baseURL+"/api/v1/auth/login", "application/json", bytes.NewReader(body))
	if err != nil {
		return nil, 0, err
	}
	resp.Body.Close()
	return resp.Cookies(), resp.StatusCode, nil
}

// Authorize logs in and attaches the session cookies to req
func Authorize(req *http.Request, baseURL, username, password string) {
	cookies, _, err := Login(baseURL, username, password)
	if err != nil {
		return
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
}
