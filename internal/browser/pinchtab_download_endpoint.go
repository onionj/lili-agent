package browser

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

var errLocalChromeUnavailable = errors.New("local managed Chrome connection unavailable")

type localPinchTabConfig struct {
	Server   struct{ Bind, Port, Token string }
	Browser  struct{ RemoteDebuggingPort int }
	Profiles struct{ BaseDir string }
	Security struct {
		AllowDownload    bool
		DownloadMaxBytes int64
	}
}

func readLocalPinchTabConfig(f *os.File, dst any) error {
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return errLocalChromeUnavailable
	}
	return json.NewDecoder(io.LimitReader(f, 128<<10)).Decode(dst)
}

func (a ptAPI) localProfilesDir() (string, string, error) {
	u, err := url.Parse(a.base)
	if err != nil || u.Scheme != "http" {
		return "", "", errLocalChromeUnavailable
	}
	addr, err := netip.ParseAddr(u.Hostname())
	if u.Hostname() != "localhost" && (err != nil || !addr.IsLoopback()) {
		return "", "", errLocalChromeUnavailable
	}
	if dir := os.Getenv("LILI_PINCHTAB_PROFILES_DIR"); filepath.IsAbs(dir) {
		return dir, u.Port(), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", "", errLocalChromeUnavailable
	}
	base := filepath.Join(home, ".config", "lili-pinchtab")
	f, err := os.Open(filepath.Join(base, "config.json"))
	if err != nil {
		return "", "", errLocalChromeUnavailable
	}
	var cfg localPinchTabConfig
	if readLocalPinchTabConfig(f, &cfg) != nil || cfg.Server.Port != u.Port() || !filepath.IsAbs(cfg.Profiles.BaseDir) {
		return "", "", errLocalChromeUnavailable
	}
	key, err := os.ReadFile(filepath.Join(base, "token"))
	if err != nil || strings.TrimSpace(string(key)) != a.token {
		return "", "", errLocalChromeUnavailable
	}
	return cfg.Profiles.BaseDir, u.Port(), nil
}

func (a ptAPI) localChrome(ctx context.Context, instance string) (string, string, localPinchTabConfig, error) {
	var cfg localPinchTabConfig
	dir, serverPort, err := a.localProfilesDir()
	if err != nil || !remoteID.MatchString(instance) {
		return "", "", cfg, errLocalChromeUnavailable
	}
	var meta struct {
		ProfileID, Port, Status string
		Attached                bool
	}
	if err := a.call(ctx, "/instances/"+instance, nil, &meta); err != nil {
		return "", "", cfg, err
	}
	if meta.Attached || meta.Status != "running" || !remoteID.MatchString(meta.ProfileID) {
		return "", "", cfg, errLocalChromeUnavailable
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", "", cfg, errLocalChromeUnavailable
	}
	defer root.Close()
	f, err := root.Open(filepath.Join(meta.ProfileID, ".pinchtab-state", "config.json"))
	if err != nil {
		return "", "", cfg, errLocalChromeUnavailable
	}
	if readLocalPinchTabConfig(f, &cfg) != nil || cfg.Server.Token != a.token ||
		cfg.Server.Bind != "127.0.0.1" || cfg.Server.Port != meta.Port || cfg.Server.Port == serverPort ||
		cfg.Browser.RemoteDebuggingPort < 1 || cfg.Browser.RemoteDebuggingPort > 65535 {
		return "", "", cfg, errLocalChromeUnavailable
	}
	host := net.JoinHostPort("127.0.0.1", strconv.Itoa(cfg.Browser.RemoteDebuggingPort))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+host+"/json/version", nil)
	if err != nil {
		return "", "", cfg, errLocalChromeUnavailable
	}
	res, err := a.http.Do(req)
	if err != nil {
		return "", "", cfg, errLocalChromeUnavailable
	}
	defer res.Body.Close()
	var version struct{ WebSocketDebuggerURL string }
	if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, 8192)).Decode(&version) != nil {
		return "", "", cfg, errLocalChromeUnavailable
	}
	u, err := url.Parse(version.WebSocketDebuggerURL)
	if err != nil || u.Scheme != "ws" || u.Host != host || u.User != nil || u.RawQuery != "" ||
		u.Fragment != "" || !strings.HasPrefix(u.Path, "/devtools/browser/") ||
		!validDownloadGUID(strings.TrimPrefix(u.Path, "/devtools/browser/")) {
		return "", "", cfg, errLocalChromeUnavailable
	}
	return u.String(), filepath.Join(dir, meta.ProfileID, ".pinchtab-state"), cfg, nil
}

func (a ptAPI) downloadSocket(ctx context.Context, instance string, limit int64) (string, string, int64, error) {
	endpoint, spool, cfg, err := a.localChrome(ctx, instance)
	if errors.Is(err, errLocalChromeUnavailable) || err == nil && !cfg.Security.AllowDownload {
		return "", "", 0, errButtonDownloadUnavailable
	}
	if err != nil {
		return "", "", 0, err
	}
	if cfg.Security.DownloadMaxBytes > 0 {
		limit = min(limit, cfg.Security.DownloadMaxBytes)
	}
	return endpoint, spool, limit, nil
}
