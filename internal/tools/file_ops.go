package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/onionj/lili-agent/internal/embedding"
	"github.com/onionj/lili-agent/internal/safety"
)

type FileOpsTool struct {
	vectors      *embedding.Service
	workspaceDir string
	hostAccess   bool
	safety       *safety.Manager
}

func NewHostFileOpsTool(workspaceDir string, manager *safety.Manager) *FileOpsTool {
	tool := NewFileOpsTool(workspaceDir)
	tool.hostAccess = true
	tool.safety = manager
	return tool
}

func NewFileOpsTool(workspaceDir string) *FileOpsTool {
	if workspaceDir == "" {
		workspaceDir = "workspace"
	}
	_ = os.MkdirAll(workspaceDir, 0755)
	return &FileOpsTool{workspaceDir: workspaceDir}
}

func (t *FileOpsTool) SetVectorSearch(service *embedding.Service) { t.vectors = service }
func (t *FileOpsTool) skillChanged(path string) {
	if t.vectors == nil {
		return
	}
	if filepath.IsAbs(path) {
		var err error
		path, err = filepath.Rel(t.workspaceDir, path)
		if err != nil {
			return
		}
	}
	path = filepath.ToSlash(filepath.Clean(path))
	if path == "skills" || strings.HasPrefix(path, "skills/") {
		t.vectors.Changed(embedding.Skills, "")
	}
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
	const search = " Search workspace skills by name and description with search_skills."
	if t.hostAccess {
		return "Read, write, or list files. Relative paths are confined to the workspace. Absolute paths can access the filesystem available to Lili. To edit a file, read its full contents and use write directly. Delete a single file, symbolic link, or empty directory only at the user's explicit request. Deleting an external path requires approval when Safety is enabled." + search
	}
	return "Read, write, or list workspace files. Delete a file, symbolic link, or empty directory only when the user explicitly requests its removal." + search
}

func (t *FileOpsTool) Parameters() map[string]any {
	pathDescription := "Relative file or directory path in workspace"
	if t.hostAccess {
		pathDescription = "Relative workspace path or absolute filesystem path"
	}
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"action": map[string]any{
				"type":        "string",
				"enum":        []string{"read", "write", "list", "delete", "search_skills"},
				"description": "Use delete for a single explicitly requested path. Deleting a symbolic link removes the link itself.",
			},
			"path": map[string]any{
				"type":        "string",
				"description": pathDescription,
			},
			"query": map[string]any{"type": "string", "description": "Workflow keywords for search_skills. Omit path for this action."},
			"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 5, "description": "Skill matches to return. Defaults to 3."},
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
	Query       string `json:"query"`
	Limit       int    `json:"limit"`
	OffsetBytes int64  `json:"offset_bytes"`
	LimitBytes  int    `json:"limit_bytes"`
}

func (t *FileOpsTool) Execute(ctx context.Context, rawArgs json.RawMessage) (any, error) {
	var args fileOpsArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	if args.Action == "search_skills" {
		if args.Path != "" {
			return nil, errors.New("search_skills uses query without a path")
		}
		matches, err := t.SearchSkills(ctx, args.Query, args.Limit)
		if err != nil {
			return nil, err
		}
		return map[string]any{"skills": matches}, nil
	}

	path := filepath.Clean(args.Path)
	if args.Action == "write" || args.Action == "delete" {
		relative := path
		if filepath.IsAbs(path) {
			workspace, err := filepath.Abs(t.workspaceDir)
			if err != nil {
				return nil, err
			}
			relative, err = filepath.Rel(workspace, path)
			if err != nil {
				return nil, err
			}
		}
		reserved := strings.ToLower(filepath.ToSlash(relative))
		if reserved == liliGuideDir || strings.HasPrefix(reserved, liliGuideDir+"/") {
			return nil, errors.New("the built-in Lili guide is managed by the release; create a separate skill under skills/<name>/SKILL.md for local instructions")
		}
	}

	stat, open, mkdir, remove, readDir := os.Stat, os.OpenFile, os.MkdirAll, os.Remove, os.ReadDir
	if t.hostAccess && args.Action == "delete" && filepath.IsAbs(path) {
		workspace, err := filepath.Abs(t.workspaceDir)
		if err != nil {
			return nil, fmt.Errorf("resolve workspace: %w", err)
		}
		if relative, err := filepath.Rel(workspace, path); err == nil && filepath.IsLocal(relative) {
			path = relative
		}
	}
	if filepath.IsLocal(path) {
		root, err := os.OpenRoot(t.workspaceDir)
		if err != nil {
			return nil, fmt.Errorf("failed to open workspace: %w", err)
		}
		defer root.Close()
		stat, open, mkdir, remove = root.Stat, root.OpenFile, root.MkdirAll, root.Remove
		readDir = func(path string) ([]os.DirEntry, error) {
			return fs.ReadDir(root.FS(), filepath.ToSlash(path))
		}
	} else if !t.hostAccess || !filepath.IsAbs(path) {
		return nil, errors.New("access denied: path outside workspace")
	}

	switch args.Action {
	case "read":
		info, err := stat(path)
		if err != nil {
			return nil, fmt.Errorf("failed to stat file: %w", err)
		}
		if !info.Mode().IsRegular() {
			return nil, errors.New("only regular files can be read")
		}
		file, err := open(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			return nil, fmt.Errorf("failed to open file: %w", err)
		}
		defer file.Close()
		info, err = file.Stat()
		if err != nil {
			return nil, fmt.Errorf("failed to stat opened file: %w", err)
		}
		if !info.Mode().IsRegular() {
			return nil, errors.New("only regular files can be read")
		}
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
		dir := filepath.Dir(path)
		if err := mkdir(dir, 0755); err != nil {
			return nil, fmt.Errorf("failed to create parent directories: %w", err)
		}
		info, err := stat(path)
		if err == nil && !info.Mode().IsRegular() {
			return nil, errors.New("only regular files can be written")
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("failed to stat file: %w", err)
		}
		file, err := open(path, os.O_WRONLY|os.O_CREATE|syscall.O_NONBLOCK, 0644)
		if err != nil {
			return nil, fmt.Errorf("failed to open file: %w", err)
		}
		if err := writeRegularFile(file, args.Content); err != nil {
			return nil, fmt.Errorf("failed to write file: %w", err)
		}
		t.skillChanged(path)
		return map[string]any{
			"path":    args.Path,
			"bytes":   len(args.Content),
			"success": true,
		}, nil

	case "delete":
		if path == "." {
			return nil, errors.New("cannot delete the workspace root")
		}
		if strings.Contains("/"+filepath.ToSlash(args.Path)+"/", "/../") {
			return nil, errors.New("delete requires a path without parent components")
		}
		if filepath.IsAbs(path) {
			return t.deleteHostPath(ctx, path)
		}
		if !filepath.IsAbs(args.Path) {
			path = args.Path
		}
		if err := remove(path); err != nil {
			return nil, fmt.Errorf("failed to delete workspace entry: %w", err)
		}
		t.skillChanged(path)
		return map[string]any{"path": args.Path, "success": true}, nil

	case "list":
		entries, err := readDir(path)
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
		return nil, fmt.Errorf("unknown file action %q", args.Action)
	}
}

func writeRegularFile(file *os.File, content string) (err error) {
	defer func() { err = errors.Join(err, file.Close()) }()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("only regular files can be written")
	}
	if err := file.Truncate(0); err != nil {
		return err
	}
	_, err = file.WriteString(content)
	return err
}
