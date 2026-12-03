package handlers

import "github.com/onionj/lili-agent/internal/locale"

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
	fail := func(code int, m *locale.Message) {
		renderTempl(c, code, templates.PanelAccount(name, info.Username, templates.T(ctx, m)))
	}
	if n := utf8.RuneCountInString(name); name == "" || (name != info.Username && (n < 3 || n > 100)) {
		fail(422, locale.PanelAccountUse3100CharactersForTheUsername)
		return
	}
	if n := utf8.RuneCountInString(newPass); newPass != "" && (n < 8 || n > 128) {
		fail(422, locale.PanelAccountUse8128CharactersForTheNewPassword)
		return
	}
	if newPass != c.PostForm("confirm_password") {
		fail(422, locale.PanelAccountTheNewPasswordsDoNotMatch)
		return
	}
	user, err := h.userManager.GetByID(ctx, info.UserID)
	if err != nil {
		c.AbortWithStatus(500)
		return
	}
	current := c.PostForm("current_password")
	if !password.Verify(current, user.PasswordHash) {
		fail(403, locale.PanelAccountCurrentPasswordIsIncorrect)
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
		fail(422, locale.PanelAccountEnterADifferentUsernameOrPassword)
		return
	}
	if err = h.userManager.ChangeCredentials(ctx, user, name, hash); errors.Is(err, sql.ErrNoRows) {
		fail(409, locale.PanelAccountUsernameUnavailableOrAccountChangedReloadAndTry)
		return
	} else if err != nil {
		c.AbortWithStatus(500)
		return
	}
	middleware.ClearTokenCookies(c)
	c.Redirect(http.StatusSeeOther, "/login")
}
