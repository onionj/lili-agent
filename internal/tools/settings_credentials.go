package tools

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unicode"

	"github.com/onionj/lili-agent/internal/browser"
	"github.com/onionj/lili-agent/internal/embedding"
	"github.com/onionj/lili-agent/internal/scheduler"
	"github.com/onionj/lili-agent/internal/settings"
)

type credentialSource struct {
	file, urlKey, secretKey string
}

var credentialSources = map[string]credentialSource{
	"browser_token":     {"browser.env", "PINCHTAB_URL", "PINCHTAB_TOKEN"},
	"router_api_key":    {".env", "ROUTER_BASE_URL", "ROUTER_API_KEY"},
	"embedding_api_key": {".env", "EMBEDDING_BASE_URL", "EMBEDDING_API_KEY"},
	"stt_api_key":       {".env", "STT_BASE_URL", "STT_API_KEY"},
}

var errCredentialEndpointMismatch = errors.New("configured endpoint does not match the deployment credential endpoint")

func (t *ManageSettingsTool) importCredential(ctx context.Context, key string) (any, error) {
	if ctx.Value(browserAccessKey{}) != true || scheduler.RunContextFrom(ctx).JobID != "" {
		return nil, errors.New("credential import requires an authorized interactive chat")
	}
	source, ok := credentialSources[key]
	if !ok {
		return nil, errors.New("select a supported credential to import")
	}
	body, err := readCredentialFile(source.file, true)
	if key == "browser_token" && errors.Is(err, os.ErrNotExist) {
		source = credentialSource{".env", "LILI_BROWSER_URL", "LILI_BROWSER_TOKEN"}
		body, err = readCredentialFile(source.file, true)
	}
	if err != nil {
		return nil, errors.New("could not read the deployment credential file as a private regular file")
	}
	values := deploymentValues(string(body))
	secret := values[source.secretKey]
	if secret == "" || strings.ContainsFunc(secret, unicode.IsControl) {
		return nil, errors.New("credential is missing or invalid in the deployment file")
	}

	endpoint := values[source.urlKey]
	if key == "browser_token" {
		if endpoint == "" && source.file == "browser.env" {
			endpoint = pinchtabConfigURL(values["PINCHTAB_CONFIG"])
		}
		endpoint, _ = browser.NormalizeWorkerURL(endpoint)
		if !browser.ValidToken(secret) {
			return nil, errors.New("PinchTab token is invalid in the deployment file")
		}
	} else if !embedding.ValidBaseURL(endpoint) {
		endpoint = ""
	}
	endpoint = strings.TrimRight(endpoint, "/")
	if endpoint == "" {
		return nil, errors.New("the deployment file must identify the endpoint paired with the credential")
	}

	err = t.store.Patch(ctx, func(st *settings.Settings) error {
		var current string
		var target *string
		switch key {
		case "browser_token":
			current, target = st.BrowserURL, &st.BrowserToken
			st.BrowserEnabled = true
		case "router_api_key":
			current, target = st.RouterBaseURL, &st.RouterAPIKey
		case "embedding_api_key":
			current, target = st.EmbeddingBaseURL, &st.EmbeddingAPIKey
		case "stt_api_key":
			current, target = st.STTBaseURL, &st.STTAPIKey
		}
		if strings.TrimRight(current, "/") != endpoint {
			return errCredentialEndpointMismatch
		}
		*target = secret
		return nil
	})
	if err != nil {
		if errors.Is(err, errCredentialEndpointMismatch) {
			return nil, errCredentialEndpointMismatch
		}
		return nil, errors.New("could not save the deployment credential")
	}
	return map[string]any{"status": "success", "credential": key, "credential_set": true}, nil
}

// deploymentValues reads literal assignments without shell execution or expansion.
func deploymentValues(body string) map[string]string {
	values := make(map[string]string)
	for line := range strings.SplitSeq(body, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok || strings.HasPrefix(key, "#") {
			continue
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[0] == value[len(value)-1] {
			value = value[1 : len(value)-1]
		}
		values[key] = value
	}
	return values
}

func pinchtabConfigURL(path string) string {
	if !filepath.IsAbs(path) {
		return ""
	}
	body, err := readCredentialFile(path, false)
	if err != nil {
		return ""
	}
	var config struct {
		Server struct {
			Bind string
			Port json.RawMessage
		}
	}
	if json.Unmarshal(body, &config) != nil {
		return ""
	}
	host := strings.TrimSpace(config.Server.Bind)
	if host == "" || strings.EqualFold(host, "localhost") {
		host = "127.0.0.1"
	}
	addr, err := netip.ParseAddr(host)
	port, portErr := strconv.ParseUint(strings.Trim(string(config.Server.Port), `"`), 10, 16)
	if err != nil || !addr.IsLoopback() || addr.Zone() != "" || portErr != nil || port == 0 {
		return ""
	}
	return "http://" + net.JoinHostPort(addr.String(), strconv.FormatUint(port, 10))
}

func readCredentialFile(path string, private bool) ([]byte, error) {
	const maxSize = 64 << 10
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	uid := int(info.Sys().(*syscall.Stat_t).Uid)
	if !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 ||
		(private && (info.Mode().Perm()&0077 != 0 || (uid != 0 && uid != os.Geteuid()))) {
		return nil, errors.New("invalid credential file permissions or type")
	}
	body, err := io.ReadAll(io.LimitReader(file, maxSize+1))
	if len(body) > maxSize {
		return nil, errors.New("credential file is too large")
	}
	return body, err
}
