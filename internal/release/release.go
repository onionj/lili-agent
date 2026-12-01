// Package release describes the running binary and checks official Lili releases.
package release

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"runtime/debug"
	"sync"
	"time"

	"golang.org/x/mod/semver"
)

const Repository = "https://github.com/onionj/lili-agent"
const latestURL = "https://api.github.com/repos/onionj/lili-agent/releases/latest"

// Version and Commit are populated by the release build.
var Version = "dev"
var Commit string
var revisionPattern = regexp.MustCompile("^[0-9a-f]{7,64}$")

type Build struct {
	Version, Commit string
	Modified        bool
}

func Current() Build {
	b := Build{Version: Version, Commit: Commit}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			switch setting.Key {
			case "vcs.revision":
				if b.Commit == "" {
					b.Commit = setting.Value
				}
			case "vcs.modified":
				b.Modified = setting.Value == "true"
			}
		}
	}
	if !revisionPattern.MatchString(b.Commit) {
		b.Commit = ""
	}
	return b
}

func (b Build) ShortCommit() string {
	if len(b.Commit) > 8 {
		return b.Commit[:8]
	}
	return b.Commit
}

func (b Build) Status(latest string) string {
	if latest == "" {
		return "unavailable"
	}
	if !semver.IsValid(b.Version) || b.Modified {
		return "development"
	}
	switch semver.Compare(b.Version, latest) {
	case -1:
		return "update"
	case 1:
		return "ahead"
	default:
		return "current"
	}
}

type Checker struct {
	mu       sync.Mutex
	tag      string
	expires  time.Time
	client   *http.Client
	endpoint string
}

func NewChecker() *Checker {
	return &Checker{client: &http.Client{Timeout: 4 * time.Second}, endpoint: latestURL}
}

// Latest coalesces concurrent checks and briefly caches failed attempts.
func (c *Checker) Latest() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Now().Before(c.expires) {
		return c.tag
	}
	tag, err := c.fetch()
	ttl := time.Hour
	if err != nil {
		ttl = time.Minute
	}
	c.tag = tag
	c.expires = time.Now().Add(ttl)
	return tag
}

func (c *Checker) fetch() (string, error) {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, c.endpoint, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "lili-agent-release-check")
	resp, err := c.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("release check: HTTP %d", resp.StatusCode)
	}
	var release struct {
		Tag               string `json:"tag_name"`
		Draft, Prerelease bool
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&release); err != nil {
		return "", err
	}
	if release.Draft || release.Prerelease || !semver.IsValid(release.Tag) || semver.Prerelease(release.Tag) != "" {
		return "", fmt.Errorf("invalid stable release")
	}
	return release.Tag, nil
}
