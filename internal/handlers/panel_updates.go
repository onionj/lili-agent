package handlers

import (
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
)

func (h *WebHandler) PanelUpdates(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	seconds, err := strconv.Atoi(c.DefaultQuery("timeout", "0"))
	if err != nil || seconds < 0 || seconds > 30 {
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}
	page, err := h.agent.GetSessionStore().Updates.Poll(c.Request.Context(), c.Query("cursor"), time.Duration(seconds)*time.Second)
	if err != nil {
		c.Status(http.StatusServiceUnavailable)
		return
	}
	c.JSON(http.StatusOK, page)
}
