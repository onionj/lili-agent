package tools

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/google/uuid"
	"github.com/onionj/lili-agent/prompts"
)

const (
	liliGuidePath = "skills/lili-agent/SKILL.md"
	guideMarker   = "\n<!-- lili-bundled-sha256: "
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

// InstallLiliGuide installs updates to the bundled skill and preserves local overrides.
func (t *FileOpsTool) InstallLiliGuide() error {
	root, err := os.OpenRoot(t.workspaceDir)
	if err != nil {
		return err
	}
	defer root.Close()
	dir := filepath.Dir(liliGuidePath)
	if err := root.MkdirAll(dir, 0755); err != nil {
		return err
	}
	next := markBundledGuide(string(prompts.LiliSkill))
	current, err := readBundledGuide(root)
	install := errors.Is(err, fs.ErrNotExist)
	if !install && (err != nil || current == next || !isBundledGuide(current)) {
		return err
	}

	staging := filepath.Join(dir, ".lili-guide-"+uuid.NewString())
	file, err := root.OpenFile(staging, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return err
	}
	defer root.Remove(staging)
	_, writeErr := file.WriteString(next)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	if install {
		if err := root.Link(staging, liliGuidePath); !errors.Is(err, fs.ErrExist) {
			return err
		}
		return nil
	}
	// Skip replacement if the operator edited the skill while staging the update.
	seen, err := readBundledGuide(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil || seen != current {
		return err
	}
	return root.Rename(staging, liliGuidePath)
}

func readBundledGuide(root *os.Root) (string, error) {
	info, err := root.Lstat(liliGuidePath)
	const maxSize = 128 << 10
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxSize {
		return "", err
	}
	file, err := root.OpenFile(liliGuidePath, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return "", err
	}
	data, err := io.ReadAll(io.LimitReader(file, maxSize+1))
	return string(data), err
}
