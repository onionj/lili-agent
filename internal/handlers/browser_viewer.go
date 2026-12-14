package handlers

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/onionj/lili-agent/internal/browser"
	"github.com/onionj/lili-agent/internal/locale"
	"github.com/onionj/lili-agent/internal/settings"
	"github.com/onionj/lili-agent/web/templates"
)

func (h *WebHandler) SetBrowser(client *browser.Client) { h.browser = client }

// Only the session ID crosses the sign-in flow. The redirect path is fixed.
func viewerReturn(id string) string {
	if !browser.ValidViewerSession(id) {
		return "/"
	}
	return "/browser?session_id=" + url.QueryEscape(id)
}

func (h *WebHandler) registerViewerRoutes(r *gin.Engine) {
	g := r.Group("/browser")
	g.Use(func(c *gin.Context) {
		c.Header("Cache-Control", "private, no-store")
		c.Header("Referrer-Policy", "no-referrer")
		c.Header("X-Frame-Options", "DENY")
		c.Header("Cross-Origin-Resource-Policy", "same-origin")
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' blob:; font-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	}, h.LangMiddleware(), h.WebAuthMiddleware(), h.viewerGuard)
	g.GET("", func(c *gin.Context) {
		renderTempl(c, http.StatusOK, templates.BrowserViewer(c.Query("session_id"), false))
	})
	g.GET("/embed", func(c *gin.Context) {
		c.Header("X-Frame-Options", "SAMEORIGIN")
		c.Header("Content-Security-Policy", strings.Replace(c.Writer.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'", "frame-ancestors 'self'", 1))
		renderTempl(c, http.StatusOK, templates.BrowserViewer(c.Query("session_id"), true))
	})
	g.GET("/state", func(c *gin.Context) {
		state, err := h.browser.State(c.Request.Context(), c.Query("session_id"))
		if err != nil {
			viewerWorkerError(c, err)
			return
		}
		c.JSON(http.StatusOK, state)
	})
	g.GET("/stream", func(c *gin.Context) {
		gen := c.Query("generation")
		if gen == "" || len(gen) > 256 {
			c.Status(http.StatusBadRequest)
			return
		}
		started := false
		err := h.browser.StreamFrames(c.Request.Context(), c.Query("session_id"), gen, func(update browser.ViewerUpdate) error {
			if !started {
				c.Header("Content-Type", "text/event-stream")
				c.Header("X-Accel-Buffering", "no")
				started = true
			}
			var err error
			if update.Pointer != nil {
				data, _ := json.Marshal(update.Pointer)
				_, err = fmt.Fprintf(c.Writer, "event: pointer\ndata: %s\n\n", data)
			} else {
				_, err = fmt.Fprintf(c.Writer, "data: %s\n\n", base64.StdEncoding.EncodeToString(update.JPEG))
			}
			if err != nil {
				return err
			}
			c.Writer.Flush()
			return nil
		})
		if !started && err != nil {
			viewerWorkerError(c, err)
		}
	})
	g.GET("/frame", func(c *gin.Context) {
		gen := c.Query("generation")
		if gen == "" || len(gen) > 256 {
			c.Status(http.StatusBadRequest)
			return
		}
		frame, err := h.browser.Frame(c.Request.Context(), c.Query("session_id"), gen)
		if err != nil {
			viewerWorkerError(c, err)
			return
		}
		c.Data(http.StatusOK, "image/jpeg", frame)
	})
	g.POST("/input", func(c *gin.Context) {
		var input browser.Input
		if !viewerJSON(c, &input) {
			return
		}
		if input.Generation == "" {
			c.Status(http.StatusBadRequest)
			return
		}
		editing, err := h.browser.Input(c.Request.Context(), c.Query("session_id"), input)
		if err != nil {
			viewerWorkerError(c, err)
			return
		}
		if input.Action == "click" {
			c.JSON(http.StatusOK, gin.H{"editing": editing})
			return
		}
		c.Status(http.StatusNoContent)
	})
	g.POST("/control", func(c *gin.Context) {
		var input browser.Control
		if !viewerJSON(c, &input) {
			return
		}
		switch input.Action {
		case "forget_login":
			// A chat can forget its saved profile after its live browser has expired.
		case "close_job_view", "set_idle", "take", "resume", "save_login", "switch_tab", "close_tab", "new_tab", "navigate":
			if input.Generation == "" || ((input.Action == "switch_tab" || input.Action == "close_tab") && input.Tab == "") || (input.Action == "navigate" && (input.URL == "" || len(input.URL) > 4000)) {
				c.Status(http.StatusBadRequest)
				return
			}
		default:
			c.Status(http.StatusBadRequest)
			return
		}
		state, err := h.browser.Control(c.Request.Context(), c.Query("session_id"), input)
		if err != nil {
			viewerWorkerError(c, err)
			return
		}
		c.JSON(http.StatusOK, state)
	})
}

func (h *WebHandler) viewerGuard(c *gin.Context) {
	// Cross-site top-level navigation to the viewer is how a Telegram link opens.
	// Every frame, state request and input must originate in the panel.
	page := c.Request.Method == http.MethodGet && c.Request.URL.Path == "/browser"
	if !webSafetyAdmin(c) || (!page && !sameViewerOrigin(c.Request)) {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	if !browser.ValidViewerSession(c.Query("session_id")) {
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}
	if !h.browser.Enabled() {
		c.AbortWithStatus(http.StatusNotFound)
	}
}

func sameViewerOrigin(r *http.Request) bool {
	site := r.Header.Get("Sec-Fetch-Site")
	if site != "" && site != "same-origin" {
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return r.Method == http.MethodGet || site == "same-origin"
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || !strings.EqualFold(u.Host, r.Host) {
		return false
	}
	if site == "same-origin" {
		return u.Scheme == "http" || u.Scheme == "https"
	}
	if r.TLS != nil {
		return u.Scheme == "https"
	}
	return u.Scheme == "http"
}

func viewerJSON(c *gin.Context, dst any) bool {
	media, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if err != nil || media != "application/json" {
		c.Status(http.StatusUnsupportedMediaType)
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil || dec.Decode(new(any)) != io.EOF {
		c.Status(http.StatusBadRequest)
		return false
	}
	return true
}

func viewerWorkerError(c *gin.Context, err error) {
	status := http.StatusServiceUnavailable
	var remote *browser.Error
	if errors.As(err, &remote) {
		switch remote.Status {
		case 400, 404, 409, 429:
			status = remote.Status
		}
	}
	c.Status(status)
}

func (h *WebHandler) browserSettingsPage(c *gin.Context) {
	if h.settingsStore == nil {
		c.Status(http.StatusServiceUnavailable)
		return
	}
	renderTempl(c, http.StatusOK, templates.BrowserSettingsPage(h.settingsStore.Get().BrowserSettings))
}

func (h *WebHandler) browserSettingsSave(c *gin.Context) {
	if !webSafetyAdmin(c) || !sameViewerOrigin(c.Request) {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	if h.settingsStore == nil {
		c.Status(http.StatusServiceUnavailable)
		return
	}
	raw, provided := c.GetPostForm("browser_url")
	previous, hasPrevious := c.GetPostForm("previous_browser_url")
	if !provided || !hasPrevious {
		c.Status(http.StatusBadRequest)
		return
	}
	message := locale.WebSystemSettingsSavedAndAppliedSuccessfully
	err := h.settingsStore.Patch(c.Request.Context(), func(st *settings.Settings) error {
		if previous != st.BrowserURL {
			message = locale.BrowserConfigStale
			return errors.New("browser endpoint changed")
		}
		message = locale.BrowserConfigInvalid
		if err := st.SetBrowserURL(raw); err != nil {
			return err
		}
		if token := c.PostForm("browser_token"); token != "" {
			st.BrowserToken = token
		}
		if raw, ok := c.GetPostForm("browser_idle_minutes"); ok {
			minutes, err := strconv.Atoi(raw)
			if err != nil || !browser.ValidIdleMinutes(minutes) {
				message = locale.BrowserIdleInvalid
				return errors.New("invalid browser idle timeout")
			}
			st.BrowserIdleMinutes = minutes
		}
		st.BrowserEnabled = c.PostForm("browser_enabled") == "true"
		return st.BrowserSettings.Validate()
	})
	if err == nil {
		message = locale.WebSystemSettingsSavedAndAppliedSuccessfully
	}
	c.Header("Cache-Control", "no-store")
	renderTempl(c, http.StatusOK, templates.BrowserConnectionForm(h.settingsStore.Get().BrowserSettings, message, err != nil))
}

func (h *WebHandler) browserSessions(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	if !webSafetyAdmin(c) || !sameViewerOrigin(c.Request) {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	if !h.browser.Enabled() {
		c.Status(http.StatusNotFound)
		return
	}
	ctx := c.Request.Context()
	var feedback *locale.Message
	if c.Request.Method == http.MethodPost {
		if c.Request.URL.Path == "/settings/browser/profiles" {
			feedback = h.changeBrowserProfile(c)
		} else if c.Request.URL.Path == "/settings/browser/storage" {
			if err := h.browser.ClearStorage(ctx, c.PostForm("action"), c.PostForm("session"), c.PostForm("site")); err != nil {
				feedback = locale.BrowserStorageFailed
			} else {
				feedback = locale.BrowserStorageCleared
			}
		} else if err := h.browser.Terminate(ctx, c.PostForm("browser_id")); err != nil {
			feedback = locale.BrowserTerminateFailed
		}
	}
	inventory, err := h.browser.ListSessions(ctx)
	titles := make(map[string]string)
	if err == nil && h.agent != nil {
		var ids []string
		for _, row := range inventory.ProfileRows() {
			ids = append(ids, row.Sessions...)
			if browser.ValidChatSession(row.Personal) {
				ids = append(ids, row.Personal)
			}
		}
		chats, _ := h.agent.GetSessionStore().SidebarSessionsByID(ctx, ids)
		for _, chat := range chats {
			titles[chat.ID] = chat.Title
		}
	}
	renderTempl(c, http.StatusOK, templates.BrowserInventory(inventory, titles, err != nil, feedback))
}

func (h *WebHandler) changeBrowserProfile(c *gin.Context) *locale.Message {
	revision, err := strconv.Atoi(c.PostForm("revision"))
	if err != nil {
		return locale.BrowserProfileFailed
	}
	ch := browser.ProfileChange{Revision: revision, Action: c.PostForm("action"), Profile: c.PostForm("profile"),
		Session: c.PostForm("session"), Name: c.PostForm("name"), Color: c.PostForm("color"), Site: c.PostForm("site")}
	if ch.Action == "assign" {
		if ch.Profile == "" || h.agent == nil {
			return locale.BrowserProfileFailed
		}
		if ch.Profile == "personal" {
			ch.Profile = ""
		} else {
			chats, err := h.agent.GetSessionStore().SidebarSessionsByID(c.Request.Context(), []string{ch.Session})
			if err != nil || len(chats) != 1 {
				return locale.BrowserProfileFailed
			}
		}
	}
	if err := h.browser.ChangeProfile(c.Request.Context(), ch); err != nil {
		return locale.BrowserProfileFailed
	}
	if ch.Action == "clear_site" || ch.Action == "clear_profile" {
		return locale.BrowserStorageCleared
	}
	return locale.BrowserProfileSaved
}

func (h *WebHandler) browserProfileChats(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	if !webSafetyAdmin(c) || !sameViewerOrigin(c.Request) {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	if !h.browser.Enabled() || h.agent == nil {
		c.Status(http.StatusNotFound)
		return
	}
	q := strings.TrimSpace(c.Query("q"))
	page, err := h.agent.GetSessionStore().SidebarPage(c.Request.Context(), q, c.Query("before"), false)
	if err != nil {
		c.Status(http.StatusBadRequest)
		return
	}
	renderTempl(c, http.StatusOK, templates.BrowserProfileChats(page, q))
}
