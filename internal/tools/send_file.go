package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// SendFileTool delivers files from workspace to the user in chat
type SendFileTool struct {
	workspaceDir string
}

func NewSendFileTool(workspaceDir string) *SendFileTool {
	if workspaceDir == "" {
		workspaceDir = "workspace"
	}
	_ = os.MkdirAll(workspaceDir, 0755)
	return &SendFileTool{workspaceDir: workspaceDir}
}

func (t *SendFileTool) Name() string {
	return "send_file"
}

func (t *SendFileTool) Description() string {
	return "Delivers a file from the workspace to the user (e.g. data spreadsheets, CSV, Excel, PDF, text, images, charts, code, zip, or binary files). Always use this tool when the user asks you to send or provide a file, or when you have generated a file for the user."
}

func (t *SendFileTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path": map[string]any{
				"type":        "string",
				"description": "Relative file path or filename in workspace (e.g. 'report.csv', 'chart.png', 'data.json')",
			},
			"caption": map[string]any{
				"type":        "string",
				"description": "Optional title, description, or summary of the file contents for the user",
			},
		},
		"required": []string{"path"},
	}
}

type sendFileArgs struct {
	Path    string `json:"path"`
	Caption string `json:"caption,omitempty"`
}

type SendFileResult struct {
	Success       bool   `json:"success"`
	FilePath      string `json:"file_path"`
	FileName      string `json:"file_name"`
	SizeBytes     int64  `json:"size_bytes"`
	FormattedSize string `json:"formatted_size"`
	Caption       string `json:"caption,omitempty"`
}

func (t *SendFileTool) resolvePath(relPath string) (string, error) {
	relPath = filepath.Clean(relPath)
	if !filepath.IsLocal(relPath) {
		return "", errors.New("access denied: path outside workspace")
	}
	return filepath.Join(t.workspaceDir, relPath), nil
}

func formatBytes(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(b)/float64(div), "KMGTPE"[exp])
}

func (t *SendFileTool) Execute(ctx context.Context, rawArgs json.RawMessage) (any, error) {
	var args sendFileArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}

	if strings.TrimSpace(args.Path) == "" {
		return nil, errors.New("file path cannot be empty")
	}

	targetPath, err := t.resolvePath(args.Path)
	if err != nil {
		return nil, err
	}

	root, err := os.OpenRoot(t.workspaceDir)
	if err != nil {
		return nil, fmt.Errorf("cannot open workspace: %w", err)
	}
	defer root.Close()
	info, err := root.Stat(filepath.Clean(args.Path))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("file '%s' does not exist in workspace. Please write or generate the file first using run_code or file_ops", args.Path)
		}
		return nil, fmt.Errorf("cannot access file '%s': %w", args.Path, err)
	}

	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("path '%s' is not a regular file", args.Path)
	}

	fileName := filepath.Base(targetPath)
	sizeBytes := info.Size()

	return SendFileResult{
		Success:       true,
		FilePath:      targetPath,
		FileName:      fileName,
		SizeBytes:     sizeBytes,
		FormattedSize: formatBytes(sizeBytes),
		Caption:       strings.TrimSpace(args.Caption),
	}, nil
}
