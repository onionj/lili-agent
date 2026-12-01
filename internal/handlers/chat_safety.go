package handlers

import (
	"net/http"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/onionj/lili-agent/internal/safety"
	"github.com/onionj/lili-agent/web/templates"
)

var safetyDecisionOrigin http.CrossOriginProtection

func webSafetyAdmin(c *gin.Context) bool {
	value, _ := c.Get("web_roles")
	roles, _ := value.([]string)
	return slices.Contains(roles, "admin")
}

func (h *WebHandler) webSafetyRequests(c *gin.Context, sessionID string) []*safety.ApprovalRequest {
	if h.safetyMgr == nil || !webSafetyAdmin(c) {
		return nil
	}
	var requests []*safety.ApprovalRequest
	for _, req := range h.safetyMgr.ListPending() {
		if req.Execution.Web && req.Execution.Session == sessionID {
			requests = append(requests, req)
		}
	}
	slices.SortFunc(requests, func(a, b *safety.ApprovalRequest) int {
		if order := a.CreatedAt.Compare(b.CreatedAt); order != 0 {
			return order
		}
		return strings.Compare(a.ID, b.ID)
	})
	return requests
}

func (h *WebHandler) ChatSafetyDecision(c *gin.Context) {
	ctx := c.Request.Context()
	if !webSafetyAdmin(c) || safetyDecisionOrigin.Check(c.Request) != nil {
		c.String(http.StatusForbidden, templates.T(ctx, "This action requires the chat administrator.", "این عملیات به دسترسی مدیر چت نیاز دارد."))
		return
	}
	if h.safetyMgr == nil {
		c.Status(http.StatusServiceUnavailable)
		return
	}

	sessionID, id, decision := c.PostForm("session_id"), c.PostForm("request_id"), c.PostForm("decision")
	if sessionID == "" || id == "" || (decision != "approve" && decision != "reject") {
		c.String(http.StatusBadRequest, templates.T(ctx, "Invalid Safety decision.", "تصمیم Safety نامعتبر است."))
		return
	}
	unavailable := templates.T(ctx, "This request has expired or is no longer pending.", "مهلت درخواست گذشته است یا قبلاً تعیین تکلیف شده است.")
	_, err := h.safetyMgr.DecideWeb(id, sessionID, decision == "approve")
	if err != nil {
		c.String(http.StatusConflict, unavailable)
		return
	}
	c.Status(http.StatusOK)
}
