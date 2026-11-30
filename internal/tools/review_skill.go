package tools

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"unicode/utf8"

	"github.com/google/uuid"
	"gopkg.in/yaml.v3"
)

const (
	reviewSkillGuide     = "SKILL.md"
	reviewSkillFileSize  = 24 << 10
	reviewSkillReadSize  = 48 << 10
	reviewSkillPatchSize = 4 << 10
	reviewSkillMaxFiles  = 8
	reviewSkillMaxEdits  = 4
)

// ReviewSkillFile is the exact snapshot of a file shown to a background review.
type ReviewSkillFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// ReviewSkillEdit replaces one unique substring or creates a new Markdown file.
type ReviewSkillEdit struct {
	Path   string `json:"path"`
	Before string `json:"before,omitempty"`
	After  string `json:"after"`
}

func reviewSkillName(name string) bool {
	return skillSlug.MatchString(name) && !strings.EqualFold(name, "lili-agent")
}

func reviewSkillReference(name string) bool {
	return strings.HasSuffix(name, ".md") && skillSlug.MatchString(strings.TrimSuffix(name, ".md"))
}

// ReviewSkill reads a bounded snapshot of a workspace skill's Markdown files.
// The caller selects the skill from previously used workspace skill paths.
func (t *FileOpsTool) ReviewSkill(name string) ([]ReviewSkillFile, error) {
	if !reviewSkillName(name) {
		return nil, errors.New("skill is unavailable for background review")
	}
	workspace, err := os.OpenRoot(t.workspaceDir)
	if err != nil {
		return nil, err
	}
	defer workspace.Close()
	skills, err := openReviewDirectory(workspace, "skills")
	if err != nil {
		return nil, err
	}
	defer skills.Close()
	skill, err := openReviewDirectory(skills, name)
	if err != nil {
		return nil, err
	}
	defer skill.Close()
	guide, _, err := readReviewSkillFile(skill, reviewSkillGuide)
	if err != nil {
		return nil, err
	}
	files := []ReviewSkillFile{{Path: reviewSkillGuide, Content: guide}}
	refs, err := openReviewDirectory(skill, "references")
	if err != nil {
		return files, nil
	}
	defer refs.Close()
	dir, err := refs.Open(".")
	if err != nil {
		return files, nil
	}
	defer dir.Close()
	entries, err := dir.ReadDir(64)
	if err != nil && !errors.Is(err, io.EOF) {
		return files, nil
	}
	slices.SortFunc(entries, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	size := len(guide)
	for _, entry := range entries {
		if len(files) == reviewSkillMaxFiles {
			break
		}
		if !reviewSkillReference(entry.Name()) {
			continue
		}
		content, _, err := readReviewSkillFile(refs, entry.Name())
		if err == nil && size+len(content) <= reviewSkillReadSize {
			files = append(files, ReviewSkillFile{Path: "references/" + entry.Name(), Content: content})
			size += len(content)
		}
	}
	return files, nil
}

var reviewSkillWriteMu sync.Mutex

type reviewSkillWrite struct {
	path   string
	before string
	after  string
	create bool
}

// ApplyReviewSkill validates the entire batch before writing. The returned
// paths identify files published before any filesystem error or cancellation.
func (t *FileOpsTool) ApplyReviewSkill(ctx context.Context, name string, baseline []ReviewSkillFile, changes []ReviewSkillEdit) ([]string, error) {
	if !reviewSkillName(name) || len(changes) == 0 || len(changes) > reviewSkillMaxEdits {
		return nil, errors.New("invalid skill or number of edits")
	}
	writes, err := planReviewSkillWrites(name, baseline, changes)
	if err != nil {
		return nil, err
	}

	reviewSkillWriteMu.Lock()
	defer reviewSkillWriteMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	workspace, err := os.OpenRoot(t.workspaceDir)
	if err != nil {
		return nil, err
	}
	defer workspace.Close()
	skills, err := openReviewDirectory(workspace, "skills")
	if errors.Is(err, fs.ErrNotExist) && len(baseline) == 0 {
		if err = workspace.Mkdir("skills", 0755); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		skills, err = openReviewDirectory(workspace, "skills")
	}
	if err != nil {
		return nil, err
	}
	defer skills.Close()
	if len(baseline) == 0 {
		// Reserve a new directory exclusively. An existing local skill or a
		// directory prepared by the operator must never be repurposed.
		if err := skills.Mkdir(name, 0755); err != nil {
			return nil, err
		}
	}
	skill, err := openReviewDirectory(skills, name)
	if err != nil {
		return nil, err
	}
	defer skill.Close()

	var refs *os.Root
	defer func() {
		if refs != nil {
			refs.Close()
		}
	}()
	for _, write := range writes {
		if write.path != reviewSkillGuide {
			refs, err = openReviewDirectory(skill, "references")
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
			break
		}
	}
	for _, write := range writes {
		dir := skill
		if write.path != reviewSkillGuide {
			dir = refs
		}
		if _, err := checkReviewSkillWrite(dir, write); err != nil {
			return nil, err
		}
	}

	var published []string
	for _, write := range writes {
		if err := ctx.Err(); err != nil {
			return published, err
		}
		dir := skill
		if write.path != reviewSkillGuide {
			if refs == nil {
				if err := skill.Mkdir("references", 0755); err != nil && !errors.Is(err, fs.ErrExist) {
					return published, err
				}
				refs, err = openReviewDirectory(skill, "references")
				if err != nil {
					return published, err
				}
			}
			dir = refs
		}
		if err := publishReviewSkillWrite(ctx, dir, write); err != nil {
			return published, err
		}
		published = append(published, write.path)
	}
	return published, nil
}

func planReviewSkillWrites(name string, baseline []ReviewSkillFile, changes []ReviewSkillEdit) ([]reviewSkillWrite, error) {
	if len(baseline) > reviewSkillMaxFiles {
		return nil, errors.New("too many files in skill snapshot")
	}
	oldFiles := make(map[string]string, len(baseline))
	for _, file := range baseline {
		if !validReviewSkillText(file.Content) {
			return nil, errors.New("invalid skill file snapshot")
		}
		oldFiles[file.Path] = file.Content
	}
	if _, hasGuide := oldFiles[reviewSkillGuide]; len(baseline) != 0 && !hasGuide {
		return nil, errors.New("missing skill guide snapshot")
	}
	written := make(map[string]bool, len(changes))
	writes := make([]reviewSkillWrite, 0, len(changes))
	for _, edit := range changes {
		if edit.Path != reviewSkillGuide {
			dir, file, _ := strings.Cut(edit.Path, "/")
			if dir != "references" || !reviewSkillReference(file) {
				return nil, errors.New("skill edits require SKILL.md or a Markdown reference")
			}
		}
		// Reject duplicate destinations even on case-insensitive filesystems.
		key := strings.ToLower(edit.Path)
		if written[key] {
			return nil, errors.New("multiple edits target the same file")
		}
		written[key] = true
		old, exists := oldFiles[edit.Path]
		if len(edit.Before) > reviewSkillPatchSize || len(edit.After) > reviewSkillFileSize {
			return nil, errors.New("skill edit is too large")
		}
		next := edit.After
		if exists {
			if edit.Path == reviewSkillGuide && strings.TrimSpace(edit.Before) == strings.TrimSpace(old) {
				return nil, errors.New("background review can only patch an existing skill guide")
			}
			index := strings.Index(old, edit.Before)
			if edit.Before == "" || index < 0 || strings.Contains(old[index+1:], edit.Before) || edit.Before == edit.After {
				return nil, errors.New("existing skill file requires a unique exact replacement")
			}
			next = old[:index] + edit.After + old[index+len(edit.Before):]
		} else if edit.Before != "" {
			return nil, errors.New("skill edit has no matching file snapshot")
		}
		if !validReviewSkillText(next) || strings.TrimSpace(next) == "" {
			return nil, errors.New("skill edit must leave bounded Markdown text")
		}
		if edit.Path == reviewSkillGuide && (!exists || validNewReviewSkill(name, old)) && !validNewReviewSkill(name, next) {
			return nil, errors.New("skill guide requires valid name and description front matter and a body")
		}
		writes = append(writes, reviewSkillWrite{path: edit.Path, before: old, after: next, create: !exists})
	}
	if len(baseline) == 0 && !written["skill.md"] {
		return nil, errors.New("a new skill requires SKILL.md")
	}
	// Publish references before their links become visible in the guide.
	slices.SortStableFunc(writes, func(a, b reviewSkillWrite) int {
		return strings.Compare(strings.ToLower(a.path), strings.ToLower(b.path))
	})
	return writes, nil
}

func validNewReviewSkill(name, content string) bool {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	if !strings.HasPrefix(content, "---\n") {
		return false
	}
	front, body, found := strings.Cut(content[4:], "\n---\n")
	if !found || strings.TrimSpace(body) == "" {
		return false
	}
	var fields map[string]yaml.Node
	if err := yaml.Unmarshal([]byte(front), &fields); err != nil {
		return false
	}
	slug, description := fields["name"], fields["description"]
	return slug.Tag == "!!str" && slug.Value == name && description.Tag == "!!str" && strings.TrimSpace(description.Value) != ""
}

func openReviewDirectory(parent *os.Root, name string) (*os.Root, error) {
	info, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("skill path must be a real directory")
	}
	dir, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	opened, err := dir.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		dir.Close()
		return nil, errors.New("skill directory changed while opening it")
	}
	return dir, nil
}

func readReviewSkillFile(dir *os.Root, name string) (string, fs.FileMode, error) {
	info, err := dir.Lstat(name)
	if err != nil {
		return "", 0, err
	}
	if !info.Mode().IsRegular() || info.Size() > reviewSkillFileSize {
		return "", 0, errors.New("skill file must be a bounded regular file")
	}
	file, err := dir.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", 0, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) || opened.Sys().(*syscall.Stat_t).Nlink != 1 {
		return "", 0, errors.New("skill file must have one link and stay unchanged while opening it")
	}
	data, err := io.ReadAll(io.LimitReader(file, reviewSkillFileSize+1))
	if err != nil {
		return "", 0, err
	}
	if content := string(data); validReviewSkillText(content) {
		return content, opened.Mode().Perm(), nil
	}
	return "", 0, errors.New("skill file must be bounded UTF-8 text")
}

func validReviewSkillText(content string) bool {
	return len(content) <= reviewSkillFileSize && utf8.ValidString(content) && !strings.ContainsRune(content, 0)
}

func checkReviewSkillWrite(dir *os.Root, write reviewSkillWrite) (fs.FileMode, error) {
	file := filepath.Base(write.path)
	if write.create {
		if dir == nil {
			return 0644, nil
		}
		if _, err := dir.Lstat(file); errors.Is(err, fs.ErrNotExist) {
			return 0644, nil
		} else if err != nil {
			return 0, err
		}
		return 0, errors.New("skill edit cannot overwrite an existing file without a snapshot")
	}
	if dir == nil {
		return 0, fs.ErrNotExist
	}
	current, mode, err := readReviewSkillFile(dir, file)
	if err != nil {
		return 0, err
	}
	if current != write.before {
		return 0, errors.New("skill file changed after review began")
	}
	return mode, nil
}

func publishReviewSkillWrite(ctx context.Context, dir *os.Root, write reviewSkillWrite) error {
	mode, err := checkReviewSkillWrite(dir, write)
	if err != nil {
		return err
	}
	staging := ".lili-review-" + uuid.NewString()
	file, err := dir.OpenFile(staging, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	defer dir.Remove(staging)
	_, writeErr := file.WriteString(write.after)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	if _, err := checkReviewSkillWrite(dir, write); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	name := filepath.Base(write.path)
	if write.create {
		return dir.Link(staging, name)
	}
	return dir.Rename(staging, name)
}
