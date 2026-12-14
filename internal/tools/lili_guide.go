package tools

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"syscall"

	"github.com/google/uuid"
	"github.com/onionj/lili-agent/docs"
	"github.com/onionj/lili-agent/prompts"
)

const (
	liliGuideDir         = "skills/lili-agent"
	liliGuidePath        = liliGuideDir + "/SKILL.md"
	localLiliGuidePrefix = "lili-agent-local-"
	guideMarker          = "\n<!-- lili-bundled-sha256: "
	// The unmarked guide shipped with releases through v0.0.12.
	legacyGuideDigest = "78255b89cd8c04618bb39d7640c472b34a65fd58bc24827ab733877e3b64e42c"
)

func markBundledGuide(content string) string {
	return fmt.Sprintf("%s%s%x -->\n", content, guideMarker, sha256.Sum256([]byte(content)))
}

func isBundledGuide(content string) bool {
	if before, _, ok := strings.Cut(content, guideMarker); ok {
		return markBundledGuide(before) == content
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(content))) == legacyGuideDigest
}

// InstallLiliGuide publishes the current built-in guide at its reserved path.
// A customized guide and its companion files move together to a local skill.
func (t *FileOpsTool) InstallLiliGuide() error {
	root, err := os.OpenRoot(t.workspaceDir)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.MkdirAll("skills", 0755); err != nil {
		return err
	}
	skills, err := openWorkspaceDirectory(root, "skills")
	if err != nil {
		return err
	}
	defer skills.Close()

	const dir = "lili-agent"
	const guide = dir + "/SKILL.md"
	if err := skills.MkdirAll(dir, 0755); err != nil {
		return err
	}
	skillDir, err := openWorkspaceDirectory(skills, dir)
	if err != nil {
		return err
	}
	skillDir.Close()

	files := []struct{ path, content string }{
		{guide, string(prompts.LiliSkill)},
		{dir + "/browser.md", docs.BrowserGuide},
	}
	// Archive the whole skill before updating either file if a user edited one.
	custom := false
	for _, file := range files {
		raw, err := readBundledGuide(skills, file.path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if errors.Is(err, errNonregularLiliGuide) {
			return nil
		}
		if err != nil {
			return err
		}
		if !isBundledGuide(raw) {
			custom = true
		}
	}
	if custom {
		archived := localLiliGuidePrefix + uuid.NewString()
		if _, err := skills.Lstat(archived); !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("cannot reserve local Lili skill path %s", archived)
		}
		if err := skills.Rename(dir, archived); err != nil {
			return err
		}
		if err := skills.Mkdir(dir, 0755); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
	}
	for _, file := range files {
		if err := installGuideFile(skills, file.path, markBundledGuide(file.content)); err != nil {
			return err
		}
	}
	return nil
}

func installGuideFile(skills *os.Root, guide, next string) error {
	current, err := readBundledGuide(skills, guide)
	missing := errors.Is(err, fs.ErrNotExist)
	if !missing && (err != nil || current == next || !isBundledGuide(current)) {
		return err
	}
	staging := ".lili-guide-" + uuid.NewString()
	file, err := skills.OpenFile(staging, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return err
	}
	defer skills.Remove(staging)
	_, writeErr := file.WriteString(next)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	if missing {
		return publishLiliGuide(skills, staging, guide)
	}

	// Respect an edit that appeared while the replacement was being prepared.
	seen, err := readBundledGuide(skills, guide)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errNonregularLiliGuide) {
		return nil
	}
	if err != nil || seen != current {
		return err
	}
	return skills.Rename(staging, guide)
}

func publishLiliGuide(skills *os.Root, staging, guide string) error {
	err := skills.Link(staging, guide)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	return err
}

var errNonregularLiliGuide = errors.New("reserved Lili skill is not a regular file")

func readBundledGuide(root *os.Root, guide string) (string, error) {
	info, err := root.Lstat(guide)
	const maxSize = 128 << 10
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errNonregularLiliGuide
	}
	if info.Size() > maxSize {
		return "", nil
	}

	file, err := root.OpenFile(guide, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return "", err
	}
	if !os.SameFile(info, opened) {
		return "", errors.New("Lili skill changed while opening it")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxSize+1))
	return string(data), err
}
