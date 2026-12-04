package transport

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/onionj/lili-agent/internal/locale"
	"github.com/onionj/lili-agent/internal/safety"
	"github.com/onionj/lili-agent/internal/scheduler"
	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/onionj/lili-agent/pkg/logger"
)

// ReportDecision resumes a push adapter's approval flow after its authenticated
// operator decides. Live waiters resume in the original turn instead.
func (c Chat) ReportDecision(ctx context.Context, sessionID, lang string, req *safety.ApprovalRequest, log *logger.Logger) string {
	if req.Execution.Session != sessionID || req.Execution.Web || req.Status == safety.StatusPending {
		return ""
	}
	if req.ToolName == "file_ops" {
		message := locale.SafetyDeleteRejected
		if req.Status == safety.StatusApproved {
			message = locale.SafetyDeleteFailed
			tool, _ := c.Agent.GetToolsRegistry().Get(req.ToolName)
			if files, ok := tool.(*tools.FileOpsTool); ok {
				if _, err := files.ExecuteApproved(scheduler.WithSession(ctx, sessionID), req); err == nil {
					message = locale.SafetyDeleteDone
				} else {
					log.Warn("approved file deletion failed", map[string]any{"error": err.Error()})
				}
			}
		}
		text := locale.Text(lang, message)
		if err := c.Agent.GetSessionStore().AddMessage(ctx, sessionID, llm.Message{Role: llm.RoleAssistant, Content: text}); err != nil {
			log.Warn("could not store Safety decision", map[string]any{"error": err.Error()})
		}
		return text
	}
	notice := fmt.Sprintf("The operator rejected run_code request %s. Leave it stopped.", req.ID)
	if req.Status == safety.StatusApproved {
		ctx = safety.WithApproval(ctx, req.ID)
		args, _ := json.Marshal(map[string]any{"language": req.Execution.Language, "code": req.Command, "timeout_seconds": req.Execution.TimeoutSeconds})
		notice = fmt.Sprintf("The operator approved run_code request %s. Retry once with these exact arguments: %s", req.ID, args)
	}
	resp, err := c.Agent.Process(ctx, sessionID, notice)
	if err != nil {
		return locale.Text(lang, locale.SafetyFollowupFailed)
	}
	return resp.Content
}
