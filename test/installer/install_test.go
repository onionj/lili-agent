//go:build darwin || linux

package installer_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestListFreshHost(t *testing.T) {
	f := setup(t)
	require.Equal(t, "No Lili instances found.", strings.TrimSpace(f.run("", "--instances")))
	write(t, f.state+"/list-units-fails", "", 0600)
	f.run("Could not list systemd units", "--instances")
}

func TestConfigureCannotUninstall(t *testing.T) {
	f := setup(t)
	f.install()
	log := f.interactive([]string{"--configure", "--uninstall"}, nil, 1)
	require.Contains(t, log, "--configure cannot be combined with --uninstall")
	require.FileExists(t, f.home+"/lili-agent")
	require.FileExists(t, f.state+"/lili-agent.service.active")
}

func TestAccessModePreservesCustomSettings(t *testing.T) {
	f := setup(t)
	f.install()
	unit, config := f.home+"/lili-agent.service", f.home+"/.env"
	original := read(t, config)
	require.Contains(t, original, "LILI_ACCESS_MODE=host\n")
	host := read(t, unit)
	for _, line := range []string{"User=root\nGroup=root\n", "NoNewPrivileges=false\n", "PrivateTmp=false\nProtectSystem=false\nProtectHome=false\n"} {
		require.Contains(t, host, line)
	}
	require.Equal(t, "root", strings.TrimSpace(read(t, f.home+"/data/.mock-owner")))
	custom := strings.Replace(host, "RestartSec=5", "RestartSec=9", 1)
	write(t, unit, custom, 0644)
	f.install()
	require.Equal(t, custom, read(t, unit))
	f.install("--access", "isolated")
	isolated := read(t, unit)
	for _, line := range []string{"User=lili-agent\nGroup=lili-agent\n", "NoNewPrivileges=true\n", "PrivateTmp=true\nProtectSystem=strict\nProtectHome=true\n", "RestartSec=9\n"} {
		require.Contains(t, isolated, line)
	}
	wantEnv := strings.Replace(original, "LILI_ACCESS_MODE=host\n", "LILI_ACCESS_MODE=isolated\n", 1)
	require.Equal(t, wantEnv, read(t, config))
	require.Equal(t, "lili-agent", strings.TrimSpace(read(t, f.home+"/data/.mock-owner")))
	f.install()
	require.Equal(t, isolated, read(t, unit))
	require.Equal(t, wantEnv, read(t, config))
	f.install("--access", "host")
	require.Contains(t, read(t, unit), "User=root\nGroup=root\n")
	require.Equal(t, original, read(t, config))
	f.reject("Choose isolated or host", "--access", "root")
}

func TestExplicitAccessChangeForOlderUnits(t *testing.T) {
	f := setup(t)
	f.install()
	unit := f.home + "/lili-agent.service"
	old := strings.Replace(read(t, unit), "User=root\nGroup=root", "User=lili-agent\nGroup=lili-agent", 1)
	write(t, unit, old, 0644)
	write(t, f.home+"/data/.mock-owner", "lili-agent\n", 0644)
	f.install()
	require.Equal(t, old, read(t, unit))
	require.Contains(t, read(t, f.home+"/.env"), "LILI_ACCESS_MODE=isolated\n")
	f.install("--access", "host")
	require.Contains(t, read(t, unit), "User=root\nGroup=root\n")
	require.Equal(t, "root", strings.TrimSpace(read(t, f.home+"/data/.mock-owner")))
	write(t, f.state+"/mounts", f.home+"/data/workspace\n", 0600)
	f.reject("before changing access mode.", "--access", "isolated")
	require.Contains(t, read(t, unit), "User=root\nGroup=root\n")
	require.FileExists(t, f.state+"/lili-agent.service.active")
}

func prompts(values map[string]string) []answer {
	var script []answer
	for _, prompt := range []string{"SERVER_ADDRESS [", "CAPTCHA_ENABLED [", "ROUTER_BASE_URL [", "ROUTER_MODEL [", "ROUTER_API_KEY [", "TELEGRAM_BOT_TOKEN [", "Telegram admin user IDs", "TELEGRAM_PROXY_URL [", "Enable HTTPS with Certbot?"} {
		script = append(script, answer{prompt, values[prompt]})
	}
	if values["Enable HTTPS with Certbot?"] != "y" {
		script = append(script, answer{"Panel URL [", values["Panel URL ["]})
	}
	return script
}

func TestNamedInstanceKeepsListenAddress(t *testing.T) {
	f := setup(t)
	f.install("--instance", "work", "--port", "9876")
	home := f.root + "/opt/lili-work"
	before := read(t, home+"/.env")
	write(t, f.binary, "#!/bin/sh\n# updated\nexit 0\n", 0755)
	f.interactive([]string{"--binary", f.binary}, []answer{{"Instance name [work]", ""}}, 0)
	require.Equal(t, before, read(t, home+"/.env"))
	require.Contains(t, before, "SERVER_ADDRESS=127.0.0.1:9876")
	require.Equal(t, read(t, f.binary), read(t, home+"/lili-agent"))
	require.NoDirExists(t, f.home)
	answers := prompts(nil)
	answers[0].prompt = "SERVER_ADDRESS [127.0.0.1:9876, Enter keeps it]"
	answers[1].prompt = "CAPTCHA_ENABLED [true, Enter keeps it]"
	answers = append([]answer{{"Instance name [work]", ""}}, answers...)
	f.interactive([]string{"--configure"}, append(answers, answer{"Access mode [host]", ""}), 0)
	require.Equal(t, before, read(t, home+"/.env"))
}

func TestNamedAccessSwitchPreservesEnvOrder(t *testing.T) {
	f := setup(t)
	f.install("--instance", "work", "--port", "9876")
	config := f.root + "/opt/lili-work/.env"
	before := read(t, config) + "# Keep this final comment in place.\n"
	write(t, config, before, 0600)
	f.install("--instance", "work", "--access", "isolated")
	require.Equal(t, strings.Replace(before, "LILI_ACCESS_MODE=host\n", "LILI_ACCESS_MODE=isolated\n", 1), read(t, config))
	f.install("--instance", "work", "--access", "host")
	require.Equal(t, before, read(t, config))
}

func backupEnv(t *testing.T, dir string) string {
	t.Helper()
	matches, err := filepath.Glob(dir + "/.env.before-configure.*")
	require.NoError(t, err)
	require.NotEmpty(t, matches)
	return read(t, matches[0])
}
func TestIndependentLifecycle(t *testing.T) {
	f := setup(t)
	f.install()
	original := read(t, f.home+"/.env")
	custom := f.root + "/srv/second"
	f.install("--instance", "work", "--install-dir", custom)
	cfg := custom + "/.env"
	second := read(t, cfg)
	require.Contains(t, second, "SERVER_ADDRESS=127.0.0.1:8086")
	require.Contains(t, second, "LILI_DATA_DIR="+custom+"/data")
	checkMode := func() {
		info, err := os.Stat(cfg)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0600), info.Mode().Perm())
	}
	checkMode()
	var generated []string
	for key, pattern := range map[string]string{"INITIAL_ADMIN_PASS": "[0-9a-f]{32}", "JWT_SECRET": "[0-9a-f]{64}", "SWAGGER_USER": "docs-[0-9a-f]{16}", "SWAGGER_PASSWORD": "[0-9a-f]{32}"} {
		re := regexp.MustCompile("(?m)^" + key + "=" + pattern + "$")
		a, b := re.FindString(original), re.FindString(second)
		require.NotEmpty(t, a)
		require.NotEmpty(t, b)
		require.NotEqual(t, a, b)
		generated = append(generated, b)
	}
	unit := read(t, custom+"/lili-agent-work.service")
	for _, line := range []string{"User=root", "EnvironmentFile=" + cfg, "WorkingDirectory=" + custom} {
		require.Contains(t, unit, line)
	}
	require.Contains(t, f.run("", "--instances"), custom)
	require.Contains(t, f.run("", "--instance", "work", "--status"), cfg)
	f.reject("reserved", "--instance", "work", "--port", "8085")
	write(t, f.binary, "#!/bin/sh\n# v2\nexit 0\n", 0755)
	require.NoError(t, os.Chmod(cfg, 0644))
	f.install("--instance", "work", "--port", "9001")
	checkMode()
	updated := read(t, cfg)
	require.Contains(t, updated, "SERVER_ADDRESS=127.0.0.1:9001")
	for _, line := range generated {
		require.Contains(t, strings.Split(updated, "\n"), line)
	}
	require.Equal(t, "#!/bin/sh\nexit 0\n", read(t, custom+"/lili-agent.previous"))
	require.Contains(t, backupEnv(t, custom), "8086")
	f.run("", "--instance", "work", "--uninstall")
	require.FileExists(t, cfg)
	require.Contains(t, f.run("", "--instances"), "retained")
	f.install("--instance", "work")
	require.Equal(t, original, read(t, f.home+"/.env"))
}

func TestUnsafeInstallationInputs(t *testing.T) {
	f := setup(t)
	f.reject("Choose a name", "--instance", "../a")
	f.reject("Invalid --port", "--port", "65536")
	bad := f.root + "/existing"
	require.NoError(t, os.Mkdir(bad, 0755))
	write(t, bad+"/keep", "", 0600)
	f.reject("empty installation", "--install-dir", bad)
	link := f.root + "/symlink"
	require.NoError(t, os.Symlink(bad, link))
	f.reject("Symlink directory", "--install-dir", link+"/child")
	require.NoError(t, os.Chmod(bad, 0777))
	f.reject("writable directory", "--install-dir", bad+"/child")
	write(t, f.state+"/listeners", "LISTEN 0 16 127.0.0.1:9999 0.0.0.0:*\n", 0600)
	f.reject("in use", "--port", "9999")
	f.install()
	f.reject("overlaps", "--instance", "a", "--install-dir", f.home+"/child")
	f.reject("Existing instance uses", "--install-dir", f.root+"/other")
	write(t, f.state+"/lili-agent-external.service", bad+"/keep", 0600)
	require.Contains(t, f.run("", "--instances"), "lili-agent-external.service  unmanaged")
	f.reject("Migrate it explicitly", "--instance", "external")
	write(t, f.state+"/lili-agent.service", bad+"/keep", 0600)
	f.run("Migrate it explicitly", "--uninstall")
}

func TestImportConfiguration(t *testing.T) {
	f := setup(t)
	sample := f.root + "/import.env"
	put := func(s string) { write(t, sample, s, 0600) }
	put("TELEGRAM_BOT_TOKEN=secret\nTELEGRAM_ALLOWED_USERS=@name\n")
	f.reject("positive numeric", "--config-file", sample)
	put("DB_PATH=/elsewhere/shared/lili.db\n")
	f.reject("DB_PATH must point inside", "--instance", "work", "--config-file", sample)
	put("SERVER_ADDRESS=localhost:8111\nTELEGRAM_BOT_TOKEN=123:abcdefghijklmnopqrstuv\nTELEGRAM_ALLOWED_USERS=11,22\n# comment\n")
	f.install("--config-file", sample)
	imported := read(t, f.home+"/.env")
	require.True(t, strings.HasPrefix(imported, read(t, sample)))
	key := regexp.MustCompile("(?m)^JWT_SECRET=[0-9a-f]{64}$").FindString(imported)
	require.NotEmpty(t, key)
	f.reject("already exists", "--config-file", sample)
	other := []string{"--instance", "work", "--config-file", sample, "--port", "9000"}
	f.reject("already assigned", other...)
	put(key + "\n")
	f.reject("JWT signing key is already assigned", other...)
	put("TELEGRAM_BOT_TOKEN=bad\nTELEGRAM_ALLOWED_USERS=7\n")
	require.NotContains(t, f.reject("Invalid Telegram bot token", other...), "=bad")
	put("TELEGRAM_BOT_TOKEN=123:abcdefghijklmnopqrstuv\nTELEGRAM_ALLOWED_USERS=9223372036854775808\n")
	f.reject("positive numeric", other...)
	put("ROUTER_BASE_URL=http://router.example/v1\nROUTER_API_KEY=test-api-secret\n")
	require.NotContains(t, f.reject("Use HTTPS", other...), "test-api-secret")
	put("OTHER=\"multiline\nvalue\"\n")
	f.reject("single-line", other...)
}

func TestFirstInstallWithHTTPS(t *testing.T) {
	f := setup(t)
	f.mock("chown", ":")
	lineage := f.root + "/lineages/lili-panel-panel.example.org"
	require.NoError(t, os.MkdirAll(lineage, 0755))
	write(t, lineage+"/fullchain.pem", "test certificate", 0644)
	write(t, lineage+"/privkey.pem", "test key", 0600)
	f.mock("certbot", `echo "$@" > "$STATE/certbot"`)
	f.mock("curl", `echo "$@" > "$STATE/https-check"`)
	answers := append([]answer{{"Initial admin username [", ""}}, prompts(map[string]string{"SERVER_ADDRESS [": "127.0.0.1:8443", "Enable HTTPS with Certbot?": "y"})...)
	answers = append(answers, answer{"Public DNS hostname:", "panel.example.org"}, answer{"Certbot account email:", "owner@example.org"}, answer{"Access mode [host]", ""})
	f.interactive([]string{"--binary", f.binary}, answers, 0)
	cfg := read(t, f.home+"/.env")
	require.Regexp(t, "(?m)^SERVER_ADDRESS=127\\.0\\.0\\.1:8443$", cfg)
	require.Contains(t, cfg, "HOST_URL=https://panel.example.org:8443")
	hook := f.home + "/enable-tls.sh"
	require.Contains(t, read(t, f.state+"/certbot"), "--deploy-hook "+hook+" --tls-only --instance default --deploy")
	require.Contains(t, read(t, f.state+"/https-check"), "https://panel.example.org:8443/login")
	require.FileExists(t, hook)
}

func TestInteractiveSetupAndRevision(t *testing.T) {
	f := setup(t)
	values := map[string]string{"Panel URL [": "https://panel.example.org", "ROUTER_BASE_URL [": "http://127.0.0.1:20128/v1", "ROUTER_MODEL [": "model-one", "ROUTER_API_KEY [": "private-api", "TELEGRAM_BOT_TOKEN [": "123:private-bot-test-secret", "Telegram admin user IDs": "12,34", "TELEGRAM_PROXY_URL [": "socks5h://127.0.0.1:1080"}
	answers := append([]answer{{"Initial admin username [", "owner"}}, prompts(values)...)
	binary := []string{"--binary", f.binary}
	log := f.interactive(binary, append(answers, answer{"Access mode [host]", "isolated"}), 0)
	require.Contains(t, log, "No Lili instances found.")
	require.NotContains(t, log, "Instance name [")
	cfg := f.home + "/.env"
	initial := read(t, cfg)
	for _, line := range []string{"INITIAL_ADMIN_USER=owner", "TELEGRAM_ALLOWED_USERS=12,34", "TELEGRAM_PROXY_URL=socks5h://127.0.0.1:1080", "ROUTER_API_KEY=private-api"} {
		require.Contains(t, initial, line)
	}
	require.Contains(t, read(t, f.home+"/lili-agent.service"), "# Lili access: isolated")
	require.NotContains(t, log, "private-api")
	require.NotContains(t, log, "123:private-bot-test-secret")
	edits := append(prompts(map[string]string{"ROUTER_MODEL [": "model-two"}), answer{"Access mode [isolated]", ""})
	log = f.interactive([]string{"--instance", "default", "--configure"}, edits, 0)
	updated := read(t, cfg)
	require.Contains(t, updated, "HOST_URL=https://panel.example.org")
	require.Contains(t, updated, "SERVER_ADDRESS=127.0.0.1:8085")
	require.Contains(t, updated, "ROUTER_MODEL=model-two")
	require.Regexp(t, "LILI_REV_ROUTER_MODEL=[0-9a-f]{32}", updated)
	require.NotContains(t, updated, "LILI_REV_ROUTER_API_KEY")
	require.NotContains(t, log, "private-api")
	require.Equal(t, initial, backupEnv(t, f.home))
	require.Contains(t, read(t, f.home+"/lili-agent.service"), "# Lili access: isolated")
	require.Contains(t, f.interactive(binary, []answer{{"Instance name [", "default"}}, 0), "default  "+f.home)
	require.Equal(t, updated, read(t, cfg))
	answers = append([]answer{{"Instance name [", "work"}, {"Initial admin username [", ""}}, prompts(nil)...)
	f.interactive(binary, append(answers, answer{"Access mode [host]", ""}), 0)
	require.FileExists(t, f.root+"/opt/lili-work/.env")
	require.Equal(t, updated, read(t, cfg))
}
