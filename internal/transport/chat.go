package transport

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/onionj/lili-agent/internal/agent"
	"github.com/onionj/lili-agent/internal/attachments"
	"github.com/onionj/lili-agent/internal/safety"
)

type ReceiveFile func(context.Context) (attachments.Received, error)

// ReceiveAttachments rolls back the batch when any part cannot be persisted.
func ReceiveAttachments(ctx context.Context, workspace string, files []ReceiveFile) ([]attachments.Received, error) {
	if len(files) > attachments.MaxFiles {
		return nil, attachments.ErrTooMany
	}
	var received []attachments.Received
	for _, read := range files {
		item, err := read(ctx)
		if err != nil {
			attachments.Remove(workspace, received)
			return nil, err
		}
		received = append(received, item)
	}
	return received, nil
}

type Chat struct {
	Agent  *agent.Agent
	Safety *safety.Manager
}

type ChatEvent struct {
	agent.AgentEvent
	Output   agent.ChatOutput
	Approval *safety.ApprovalRequest
}

func (c Chat) Run(ctx context.Context, sessionID, text string, input attachments.TurnInput, emit func(ChatEvent) error) (*agent.AgentResponse, error) {
	if len(input.Files) > 0 {
		ctx = attachments.WithTurn(ctx, input)
	}
	if emit == nil {
		return c.Agent.Process(ctx, sessionID, text)
	}
	return c.Agent.ProcessStream(ctx, sessionID, text, func(event agent.AgentEvent) error {
		out := event.Output()
		result := ChatEvent{AgentEvent: event, Output: out}
		if out.ApprovalID != "" && c.Safety != nil {
			if req, ok := c.Safety.Get(out.ApprovalID); ok && req.Status == safety.StatusPending &&
				req.Execution.Session == sessionID && req.ToolName == event.ToolName && !req.Execution.Web {
				result.Approval = req
			}
		}
		return emit(result)
	})
}

// DeliverFiles opens only workspace files and passes a verified handle to the adapter.
func DeliverFiles(ctx context.Context, workspace string, response *agent.AgentResponse, send func(*os.File, os.FileInfo, *agent.ChatFile) error, onError func(error)) {
	for _, file := range response.Files() {
		if ctx.Err() != nil {
			return
		}
		err := DeliverFile(workspace, file.WorkspacePath, func(handle *os.File, info os.FileInfo) error { return send(handle, info, file) })
		if err != nil && ctx.Err() == nil {
			onError(err)
		}
	}
}

func DeliverFile(workspace, path string, send func(*os.File, os.FileInfo) error) error {
	path = filepath.Clean(path)
	if path == "." || !filepath.IsLocal(path) {
		return fmt.Errorf("invalid workspace file path")
	}
	if workspace == "" {
		workspace = "workspace"
	}
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := root.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("workspace upload requires a regular file")
	}
	file, err := root.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("workspace upload requires a regular file")
	}
	return send(file, info)
}

// InlineSVG finds raw diagrams in an assistant reply for clients that deliver
// them as separate media. The replacement controls their in-chat presentation.
var inlineSVG = regexp.MustCompile(`(?s)<svg\b.*?</svg>`)

func InlineSVG(text string) []string { return inlineSVG.FindAllString(text, -1) }

func ReplaceInlineSVG(text string, render func(string) string) string {
	return inlineSVG.ReplaceAllStringFunc(text, render)
}
