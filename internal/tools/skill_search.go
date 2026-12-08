package tools

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/onionj/lili-agent/internal/memoryindex"
	"gopkg.in/yaml.v3"
)

type SkillMatch struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Path        string `json:"path"`
}

func (t *FileOpsTool) SearchSkills(ctx context.Context, query string, limit int) ([]SkillMatch, error) {
	query = strings.TrimSpace(query)
	if query == "" || utf8.RuneCountInString(query) > 200 {
		return nil, errors.New("skill search needs a query of 1 to 200 characters")
	}
	if limit < 0 || limit > 5 {
		return nil, errors.New("skill search limit must be between 1 and 5")
	}
	if limit == 0 {
		limit = 3
	}
	items, _, err := t.SkillPage(ctx, query, limit, 0)
	return items, err
}

// SkillPage returns the page and the full count of installed or matching skills.
// If the offset is past the end, it returns the last page.
func (t *FileOpsTool) SkillPage(ctx context.Context, query string, limit, offset int) ([]SkillMatch, int, error) {
	limit = max(1, limit)
	offset = max(0, offset)
	matches := make([]SkillMatch, 0, limit)
	terms := memoryindex.Terms(query)
	if query != "" && len(terms) == 0 {
		return matches, 0, nil
	}
	workspace, err := os.OpenRoot(t.workspaceDir)
	if err != nil {
		return nil, 0, fmt.Errorf("open workspace for skill search: %w", err)
	}
	defer workspace.Close()
	skills, err := openReviewDirectory(workspace, "skills")
	if errors.Is(err, fs.ErrNotExist) {
		return matches, 0, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("open skills directory: %w", err)
	}
	defer skills.Close()
	entries, err := fs.ReadDir(skills.FS(), ".")
	if err != nil {
		return nil, 0, fmt.Errorf("list skills for search: %w", err)
	}
	type rankedMatch struct {
		SkillMatch
		matched int
		inName  int
	}
	var ranked []rankedMatch
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		if !entry.IsDir() || !skillSlug.MatchString(entry.Name()) {
			continue
		}
		candidate, ok := readSkillMatch(skills, entry.Name())
		if !ok {
			continue
		}
		if query == "" {
			ranked = append(ranked, rankedMatch{SkillMatch: candidate})
			continue
		}
		names := memoryindex.Terms(candidate.Name + " " + entry.Name())
		description := memoryindex.Terms(candidate.Description)
		hit := rankedMatch{SkillMatch: candidate}
		for _, term := range terms {
			if slices.Contains(names, term) {
				hit.inName++
				hit.matched++
			} else if slices.Contains(description, term) {
				hit.matched++
			}
		}
		if hit.matched > 0 {
			ranked = append(ranked, hit)
		}
	}
	if query != "" {
		slices.SortFunc(ranked, func(a, b rankedMatch) int {
			if order := cmp.Compare(b.matched, a.matched); order != 0 {
				return order
			}
			if order := cmp.Compare(b.inName, a.inName); order != 0 {
				return order
			}
			return cmp.Compare(a.Path, b.Path)
		})
	}
	total := len(ranked)
	start := min(offset, max(0, total-1)/limit*limit)
	for _, hit := range ranked[start : start+min(limit, len(ranked)-start)] {
		matches = append(matches, skillSummary(hit.SkillMatch))
	}
	return matches, total, nil
}

func skillSummary(match SkillMatch) SkillMatch {
	description := []rune(match.Description)
	if len(description) > 240 {
		match.Description = string(description[:239]) + "…"
	}
	return match
}

func readSkillMatch(skills *os.Root, slug string) (SkillMatch, bool) {
	var match SkillMatch
	dir, err := openReviewDirectory(skills, slug)
	if err != nil {
		return match, false
	}
	defer dir.Close()
	const guide = "SKILL.md"
	info, err := dir.Lstat(guide)
	if err != nil || !info.Mode().IsRegular() {
		return match, false
	}
	file, err := dir.OpenFile(guide, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return match, false
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) || opened.Sys().(*syscall.Stat_t).Nlink != 1 {
		return match, false
	}
	data, err := io.ReadAll(io.LimitReader(file, 8<<10))
	if err != nil {
		return match, false
	}
	match = SkillMatch{Name: slug, Path: "skills/" + slug + "/" + guide}
	fields, _, ok := parseSkillFrontMatter(string(data))
	if !ok {
		return match, true
	}
	if name := fields["name"]; name.Tag == "!!str" && skillSlug.MatchString(name.Value) {
		match.Name = name.Value
	}
	if description := fields["description"]; description.Tag == "!!str" {
		match.Description = strings.Join(strings.Fields(description.Value), " ")
	}
	return match, true
}

func parseSkillFrontMatter(content string) (map[string]yaml.Node, string, bool) {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	if !strings.HasPrefix(content, "---\n") {
		return nil, "", false
	}
	front, body, found := strings.Cut(content[4:], "\n---\n")
	if !found {
		return nil, "", false
	}
	var fields map[string]yaml.Node
	if err := yaml.Unmarshal([]byte(front), &fields); err != nil {
		return nil, "", false
	}
	return fields, body, true
}
