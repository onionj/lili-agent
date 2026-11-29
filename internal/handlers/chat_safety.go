package handlers

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/onionj/lili-agent/internal/safety"
	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/pkg/llm"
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
	req, found := h.safetyMgr.Get(id)
	if !found || !req.Execution.Web || req.Execution.Session != sessionID || req.Status != safety.StatusPending {
		c.String(http.StatusConflict, unavailable)
		return
	}
	tool, _ := h.agent.GetToolsRegistry().Get(req.ToolName)
	runner, _ := tool.(*tools.CodeRunnerTool)
	if decision == "approve" && runner == nil {
		c.Status(http.StatusServiceUnavailable)
		return
	}
	req, err := h.safetyMgr.DecideWeb(id, sessionID, decision == "approve")
	if err != nil {
		c.String(http.StatusConflict, unavailable)
		return
	}

	// A decision already accepted by the server survives a browser disconnect.
	ctx = context.WithoutCancel(ctx)
	message := templates.T(ctx, "Command rejected.", "دستور رد شد.")
	if req.Status == safety.StatusApproved {
		output, runErr := runner.ExecuteApproved(ctx, req)
		if runErr != nil {
			message = templates.T(ctx, "The approved command could not run.", "اجرای دستور تأییدشده ممکن نشد.")
		} else if result, ok := output.(tools.CodeExecutionResult); ok {
			message = templates.T(ctx, "The approved command finished.", "اجرای دستور تأییدشده تمام شد.")
			if !result.Success {
				message = templates.T(ctx, "The approved command failed.", "اجرای دستور تأییدشده با خطا روبه‌رو شد.")
			}
			for _, detail := range []string{result.Stdout, result.Stderr, result.ErrorMessage} {
				if detail != "" {
					message += "\n\n" + detail
				}
			}
		}
	}
	storeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := h.agent.GetSessionStore().AddMessage(storeCtx, sessionID, llm.Message{Role: llm.RoleAssistant, Content: message}); err != nil {
		h.logger.Warn("could not store web safety decision", map[string]any{"error": err.Error()})
	}
	c.String(http.StatusOK, "%s", message)
}
