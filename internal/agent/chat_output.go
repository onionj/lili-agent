package agent

import (
	"encoding/json"
	"path/filepath"
	"strings"

	"github.com/onionj/lili-agent/internal/tools"
)

// ChatOutput describes user-facing content from a tool in a live turn or its saved transcript.
type ChatOutput struct {
	File       *ChatFile
	Board      *tools.WhiteboardResult
	ApprovalID string
}

type ChatFile struct {
	tools.SendFileResult
	WorkspacePath string
}

func (f ChatFile) IsImage() bool {
	switch strings.ToLower(filepath.Ext(f.FileName)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		return true
	}
	return false
}

func (r ToolExecutionRecord) Output() ChatOutput {
	switch r.Name {
	case "send_file":
		var file tools.SendFileResult
		if json.Unmarshal([]byte(r.Result), &file) == nil && file.Success && file.FileName != "" {
			var args struct{ Path string }
			// Historical cards can be displayed even when original arguments are absent.
			if err := json.Unmarshal([]byte(r.Arguments), &args); err != nil {
				args.Path = ""
			}
			return ChatOutput{File: &ChatFile{file, args.Path}}
		}
	case "whiteboard":
		var b tools.WhiteboardResult
		if json.Unmarshal([]byte(r.Result), &b) == nil && (b.Title != "" || b.SVGContent != "" || len(b.Slides) > 0 || b.FilePath != "") {
			return ChatOutput{Board: &b}
		}
	case "file_ops", "run_code":
		var a struct {
			Status string
			ID     string `json:"approval_request_id"`
		}
		if json.Unmarshal([]byte(r.Result), &a) == nil && a.Status == "requires_user_approval" {
			return ChatOutput{ApprovalID: a.ID}
		}
	}
	return ChatOutput{}
}

func (e AgentEvent) Output() ChatOutput {
	if e.Type != EventToolResult {
		return ChatOutput{}
	}
	return (ToolExecutionRecord{Name: e.ToolName, Arguments: e.ToolArgs, Result: e.ToolResult}).Output()
}

func (r *AgentResponse) Files() []*ChatFile {
	var files []*ChatFile
	for _, call := range r.ToolCalls {
		if file := call.Output().File; file != nil {
			files = append(files, file)
		}
	}
	return files
}
