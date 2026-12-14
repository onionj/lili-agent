package tools

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/onionj/lili-agent/internal/embedding"
	"github.com/onionj/lili-agent/internal/memoryindex"
	"gopkg.in/yaml.v3"
)

type SkillMatch struct {
	MatchedBy   string `json:"matched_by,omitempty"`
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
	var hits []embedding.Hit
	var profile embedding.Client
	if t.vectors != nil {
		hits, profile, _ = t.vectors.Search(ctx, embedding.Filter{Collection: embedding.Skills}, query, limit)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	candidates := make(map[string]SkillMatch, len(hits))
	for _, hit := range hits {
		candidates[hit.ID] = SkillMatch{}
	}
	items, _, err := t.skillPage(ctx, query, limit, 0, func(skill SkillMatch) {
		if _, ok := candidates[skill.Path]; ok {
			candidates[skill.Path] = skill
		}
	})
	if err != nil {
		return nil, err
	}
	var semantic []SkillMatch
	for _, hit := range hits {
		skill := candidates[hit.ID]
		if skill.Path != "" && bytes.Equal(profile.Digest(skill.embeddingText()), hit.Digest) {
			semantic = append(semantic, skillSummary(skill))
		}
	}
	return embedding.Fuse(items, semantic, limit, func(x SkillMatch) string { return x.Path }, func(x *SkillMatch, via string) { x.MatchedBy = via }), nil
}

// SkillPage returns the page and the full count of installed or matching skills.
// If the offset is past the end, it returns the last page.
func (t *FileOpsTool) SkillPage(ctx context.Context, query string, limit, offset int) ([]SkillMatch, int, error) {
	return t.skillPage(ctx, query, limit, offset, nil)
}

func (t *FileOpsTool) skillPage(ctx context.Context, query string, limit, offset int, visit func(SkillMatch)) ([]SkillMatch, int, error) {
	limit = max(1, limit)
	offset = max(0, offset)
	matches := make([]SkillMatch, 0, limit)
	terms := memoryindex.Terms(query)
	if visit == nil && query != "" && len(terms) == 0 {
		return matches, 0, nil
	}
	type rankedMatch struct {
		SkillMatch
		matched int
		inName  int
	}
	var ranked []rankedMatch
	err := t.visitSkills(ctx, func(candidate SkillMatch) error {
		if visit != nil {
			visit(candidate)
		}
		if query == "" {
			ranked = append(ranked, rankedMatch{SkillMatch: candidate})
			return nil
		}
		names := memoryindex.Terms(candidate.Name + " " + path.Base(path.Dir(candidate.Path)))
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
		return nil
	})
	if err != nil {
		return nil, 0, err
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
	dir, err := openWorkspaceDirectory(skills, slug)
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
	if name := fields["name"]; name.Tag == "!!str" && skillSlug.MatchString(name.Value) && !strings.HasPrefix(slug, localLiliGuidePrefix) {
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

func (skill SkillMatch) embeddingText() string { return skill.Name + "\n" + skill.Description }
func (t *FileOpsTool) SkillDocuments(ctx context.Context, yield func(embedding.Document) error) error {
	return t.visitSkills(ctx, func(skill SkillMatch) error {
		return yield(embedding.Document{ID: skill.Path, Text: skill.embeddingText()})
	})
}
func (t *FileOpsTool) visitSkills(ctx context.Context, visit func(SkillMatch) error) error {
	workspace, err := os.OpenRoot(t.workspaceDir)
	if err != nil {
		return fmt.Errorf("open workspace for skill search: %w", err)
	}
	defer workspace.Close()
	skills, err := openWorkspaceDirectory(workspace, "skills")
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open skills directory: %w", err)
	}
	defer skills.Close()
	entries, err := fs.ReadDir(skills.FS(), ".")
	if err != nil {
		return fmt.Errorf("list skills for search: %w", err)
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !entry.IsDir() || !skillSlug.MatchString(entry.Name()) {
			continue
		}
		candidate, ok := readSkillMatch(skills, entry.Name())
		if !ok {
			continue
		}
		if err := visit(candidate); err != nil {
			return err
		}
	}
	return nil
}
