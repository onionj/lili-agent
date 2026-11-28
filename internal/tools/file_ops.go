package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/onionj/lili-agent/prompts"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

type FileOpsTool struct {
	workspaceDir string
}

func NewFileOpsTool(workspaceDir string) *FileOpsTool {
	if workspaceDir == "" {
		workspaceDir = "workspace"
	}
	_ = os.MkdirAll(workspaceDir, 0755)
	return &FileOpsTool{workspaceDir: workspaceDir}
}

func (t *FileOpsTool) InstallLiliGuide() error {
	root, err := os.OpenRoot(t.workspaceDir)
	if err != nil {
		return err
	}
	defer root.Close()
	const dir = "skills/lili-agent"
	if err = root.MkdirAll(dir, 0755); err != nil {
		return err
	}
	file, err := root.OpenFile(dir+"/SKILL.md", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = file.Write(prompts.LiliSkill)
	return errors.Join(err, file.Close())
}

func (t *FileOpsTool) Name() string {
	return "file_ops"
}

// SkillPaths returns only bounded, conventional guide names for discovery.
// Guide contents are loaded on demand through the normal workspace read tool.
func (t *FileOpsTool) SkillPaths() []string {
	root, err := os.OpenRoot(t.workspaceDir)
	if err != nil {
		return nil
	}
	defer root.Close()
	entries, err := fs.ReadDir(root.FS(), "skills")
	if err != nil {
		return nil
	}
	var paths []string
	for _, entry := range entries {
		if !entry.IsDir() || !skillSlug.MatchString(entry.Name()) {
			continue
		}
		path := "skills/" + entry.Name() + "/SKILL.md"
		if info, err := root.Lstat(path); err == nil && info.Mode().IsRegular() {
			paths = append(paths, path)
			if len(paths) == 32 {
				break
			}
		}
	}
	return paths
}

var skillSlug = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N}\p{M}_-]{0,63}$`)

func (t *FileOpsTool) Description() string {
	return "Read, write, or list workspace files. Delete a file, symbolic link, or empty directory only when the user explicitly requests its removal."
}

func (t *FileOpsTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"action": map[string]any{
				"type":        "string",
				"enum":        []string{"read", "write", "list", "delete"},
				"description": "Use delete for a single explicitly requested path. Deleting a symbolic link removes the link itself.",
			},
			"path": map[string]any{
				"type":        "string",
				"description": "Relative file or directory path in workspace",
			},
			"offset_bytes": map[string]any{
				"type":        "integer",
				"minimum":     0,
				"description": "Byte offset to read from. Use next_offset_bytes to continue a partial read.",
			},
			"limit_bytes": map[string]any{
				"type":        "integer",
				"minimum":     4,
				"maximum":     65536,
				"description": "Maximum bytes for a page of text, from 4 to 65536.",
			},
			"content": map[string]any{
				"type":        "string",
				"description": "Content to write when action is 'write'",
			},
		},
		"required": []string{"action"},
	}
}

type fileOpsArgs struct {
	Action      string `json:"action"`
	Path        string `json:"path"`
	Content     string `json:"content"`
	OffsetBytes int64  `json:"offset_bytes"`
	LimitBytes  int    `json:"limit_bytes"`
}

func (t *FileOpsTool) Execute(ctx context.Context, rawArgs json.RawMessage) (any, error) {
	var args fileOpsArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}

	relative := filepath.Clean(args.Path)
	if !filepath.IsLocal(relative) {
		return nil, errors.New("access denied: path outside workspace")
	}
	root, err := os.OpenRoot(t.workspaceDir)
	if err != nil {
		return nil, fmt.Errorf("failed to open workspace: %w", err)
	}
	defer root.Close()

	switch args.Action {
	case "read":
		info, err := root.Stat(relative)
		if err != nil {
			return nil, fmt.Errorf("failed to stat file: %w", err)
		}
		if !info.Mode().IsRegular() {
			return nil, errors.New("only regular files can be read")
		}
		file, err := root.Open(relative)
		if err != nil {
			return nil, fmt.Errorf("failed to open file: %w", err)
		}
		defer file.Close()
		const fullReadLimit = 1 << 20
		if args.OffsetBytes < 0 || args.OffsetBytes > info.Size() ||
			(args.LimitBytes != 0 && (args.LimitBytes < 4 || args.LimitBytes > 65536)) {
			return nil, errors.New("invalid file read offset or page size")
		}
		limit := args.LimitBytes
		if limit == 0 {
			limit = fullReadLimit
			if info.Size() > fullReadLimit || args.OffsetBytes > 0 {
				limit = 16384
			}
		}
		data, err := io.ReadAll(io.NewSectionReader(file, args.OffsetBytes, int64(limit)+1))
		if err != nil {
			return nil, fmt.Errorf("failed to read file: %w", err)
		}
		result := map[string]any{"path": args.Path}
		if len(data) > limit {
			// Avoid splitting a multi-byte character when continuing a text file.
			end := limit
			for end > 0 && !utf8.RuneStart(data[end]) && limit-end < utf8.UTFMax {
				end--
			}
			if end == 0 || limit-end == utf8.UTFMax {
				end = limit
			}
			data = data[:end]
			result["next_offset_bytes"] = args.OffsetBytes + int64(end)
		}
		result["content"] = string(data)
		return result, nil

	case "write":
		dir := filepath.Dir(relative)
		if err := root.MkdirAll(dir, 0755); err != nil {
			return nil, fmt.Errorf("failed to create parent directories: %w", err)
		}
		if err := root.WriteFile(relative, []byte(args.Content), 0644); err != nil {
			return nil, fmt.Errorf("failed to write file: %w", err)
		}
		return map[string]any{
			"path":    args.Path,
			"bytes":   len(args.Content),
			"success": true,
		}, nil

	case "delete":
		if relative == "." {
			return nil, errors.New("cannot delete the workspace root")
		}
		if strings.Contains("/"+filepath.ToSlash(args.Path)+"/", "/../") {
			return nil, errors.New("delete requires a workspace path without parent components")
		}
		if err := root.Remove(args.Path); err != nil {
			return nil, fmt.Errorf("failed to delete workspace entry: %w", err)
		}
		return map[string]any{"path": args.Path, "success": true}, nil

	case "list":
		entries, err := fs.ReadDir(root.FS(), filepath.ToSlash(relative))
		if err != nil {
			return nil, fmt.Errorf("failed to list directory: %w", err)
		}
		var files []string
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() {
				name += "/"
			}
			files = append(files, name)
		}
		return map[string]any{
			"directory": args.Path,
			"entries":   files,
		}, nil

	default:
		return nil, fmt.Errorf("unknown action '%s', choose read, write, list, or delete", args.Action)
	}
}
