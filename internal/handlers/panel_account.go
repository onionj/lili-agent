package handlers

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/onionj/lili-agent/internal/middleware"
	"github.com/onionj/lili-agent/pkg/password"
	"github.com/onionj/lili-agent/web/templates"
)

func (h *WebHandler) PanelAccount(c *gin.Context) {
	info, ok := middleware.GetAuthInfo(c)
	if !ok {
		c.AbortWithStatus(http.StatusUnauthorized)
		return
	}
	ctx := c.Request.Context()
	c.Header("Cache-Control", "no-store")
	if c.Request.Method == http.MethodGet {
		renderTempl(c, http.StatusOK, templates.PanelAccount(info.Username, info.Username, ""))
		return
	}
	name := strings.TrimSpace(c.PostForm("username"))
	newPass := c.PostForm("new_password")
	fail := func(code int, en, fa string) {
		renderTempl(c, code, templates.PanelAccount(name, info.Username, templates.T(ctx, en, fa)))
	}
	if n := utf8.RuneCountInString(name); name == "" || (name != info.Username && (n < 3 || n > 100)) {
		fail(422, "Use 3–100 characters for the username.", "نام کاربری باید بین ۳ تا ۱۰۰ نویسه باشد.")
		return
	}
	if n := utf8.RuneCountInString(newPass); newPass != "" && (n < 8 || n > 128) {
		fail(422, "Use 8–128 characters for the new password.", "رمز جدید باید بین ۸ تا ۱۲۸ نویسه باشد.")
		return
	}
	if newPass != c.PostForm("confirm_password") {
		fail(422, "The new passwords do not match.", "رمز جدید و تکرار آن یکسان نیستند.")
		return
	}
	user, err := h.userManager.GetByID(ctx, info.UserID)
	if err != nil {
		c.AbortWithStatus(500)
		return
	}
	current := c.PostForm("current_password")
	if !password.Verify(current, user.PasswordHash) {
		fail(403, "Current password is incorrect.", "رمز عبور فعلی اشتباه است.")
		return
	}
	hash := user.PasswordHash
	if newPass != "" && newPass != current {
		hash, err = password.Hash(newPass)
		if err != nil {
			c.AbortWithStatus(500)
			return
		}
	}
	if name == user.Username && hash == user.PasswordHash {
		fail(422, "Enter a different username or password.", "نام کاربری یا رمز جدیدی وارد کنید.")
		return
	}
	if err = h.userManager.ChangeCredentials(ctx, user, name, hash); errors.Is(err, sql.ErrNoRows) {
		fail(409, "Username unavailable or account changed. Reload and try again.", "نام کاربری در دسترس نیست یا حساب تغییر کرده است. صفحه را دوباره باز کنید.")
		return
	} else if err != nil {
		c.AbortWithStatus(500)
		return
	}
	middleware.ClearTokenCookies(c)
	c.Redirect(http.StatusSeeOther, "/login")
}
