"""Exercise the standalone systemd installer without root or a running systemd."""

import os
from pathlib import Path
import pty
import select
import shutil
import subprocess
import tempfile
import unittest

SOURCE = Path(__file__).resolve().parents[2] / "scripts" / "install.sh"


class InstallerTest(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name).resolve()
        self.opt = self.root / "opt"
        self.default = self.opt / "lili"
        self.state = self.root / "systemd"
        self.state.mkdir()
        self.bin = self.root / "bin"
        self.bin.mkdir()
        self.env = {**os.environ, "PATH": f"{self.bin}:{os.environ['PATH']}",
                    "STATE": str(self.state)}
        self.installer = self.root / "install.sh"
        script = SOURCE.read_text()
        # Keep the shipped script free of environment-controlled root overrides.
        script = (script.replace("registry=/opt/lili-agent-instances", f"registry={self.root}/registry")
                  .replace("default_dir=/opt/lili", f"default_dir={self.default}")
                  .replace("/run/systemd/system", str(self.state))
                  .replace("$EUID == 0", f"$EUID == {os.geteuid()}")
                  .replace("/etc/letsencrypt/live", str(self.root / "lineages"))
                  .replace('while [[ $path != / ]]', f'while [[ $path != {self.root} ]]')
                  .replace("|/tmp/*)", ")")
                  .replace("exec 8<>/dev/tty", "exec 8<&0"))
        self.installer.write_text(script)
        self.binary = self.root / "release"
        self.binary.write_text("#!/bin/sh\nexit 0\n")
        self.binary.chmod(0o755)
        for name in ["uname", "flock", "sleep", "useradd"]:
            self.mock(name, "echo Linux" if name == "uname" else ":")
        self.mock("getent", "exit 2")
        self.mock("runuser", 'shift 3; exec "$@"')
        self.mock("ss", 'if [ -f "$STATE/listeners" ]; then cat "$STATE/listeners"; fi')
        self.mock("findmnt", 'if [ -f "$STATE/mounts" ]; then cat "$STATE/mounts"; fi')
        self.mock("find", '''
directory=$2
while [ "$1" != chown ]; do shift; done
owner=$4
printf '%s\\n' "${owner%:*}" > "$directory/.mock-owner"''')
        self.mock("systemctl", '''
case "$1" in
list-unit-files)
    [ ! -f "$STATE/list-units-fails" ] || exit 1
    pattern=${2:-}
    set -- "$STATE"/*.service
    if [ "$pattern" = 'lili-agent*.service' ]; then
        [ -f "$1" ] || exit 1
    else
        echo 'ssh.service enabled enabled'
    fi
    for file; do [ ! -f "$file" ] || basename "$file"; done ;;
show) if [ -f "$STATE/$2" ]; then
    case "${3:-}" in --property=WorkingDirectory) dirname "$(cat "$STATE/$2")" ;; *) cat "$STATE/$2" ;; esac
fi ;;
enable) printf '%s\\n' "$2" > "$STATE/${2##*/}" ;;
restart) touch "$STATE/$2.active" ;;
status) test -f "$STATE/$2.active" ;;
is-active) test -f "$STATE/$3.active" ;;
stop) rm -f "$STATE/$2.active" ;;
disable) rm -f "$STATE/$2" ;;
daemon-reload) : ;;
*) exit 1 ;;
esac''')
        # Reproduce only user/group metadata; perform real permission, file
        # content, symlink, rename, and directory checks on the temporary tree.
        stat = shutil.which("gstat") or shutil.which("stat")
        install = shutil.which("ginstall") or shutil.which("install")
        self.mock("stat", f'''
case "$2" in
%u) echo 0 ;;
%U) cat "$4/.mock-owner" ;;
*) exec {stat} "$@" ;;
esac''')
        self.mock("install", f'''
args=()
owner=
while (($#)); do
    case "$1" in
       -o) owner=$2; shift 2 ;;
       -g) shift 2 ;;
       *) args+=("$1"); shift ;;
    esac
done
{install} "${{args[@]}}"
if [[ -n $owner && ( $owner != root || ${{args[${{#args[@]}}-1]}} == */data ) ]]; then
    printf '%s\\n' "$owner" > "${{args[${{#args[@]}}-1]}}/.mock-owner"
fi''', bash=True)
        for tool in ["mv", "realpath"]:
            native = shutil.which("g" + tool) or shutil.which(tool)
            (self.bin / tool).symlink_to(native)

    def mock(self, command, code, bash=False):
        path = self.bin / command
        path.write_text(("#!/usr/bin/env bash\n" if bash else "#!/bin/sh\n") + "set -eu\n" + code + "\n")
        path.chmod(0o755)

    def run_script(self, *args, error=None):
        result = subprocess.run(["bash", str(self.installer), "--non-interactive", *map(str, args)],
                                env=self.env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        if error:
            self.assertNotEqual(result.returncode, 0, result.stdout)
            self.assertIn(error, result.stdout)
        else:
            self.assertEqual(result.returncode, 0, result.stdout)
        return result.stdout

    def install(self, *args, **kwargs):
        return self.run_script("--binary", self.binary, *args, **kwargs)

    def interactive(self, args, answers, exit_code=0):
        pid, fd = pty.fork()
        if pid == 0:
            os.execvpe("bash", ["bash", str(self.installer), *map(str, args)], self.env)
        transcript = bytearray()
        consumed = 0
        try:
            for prompt, response in answers:
                while prompt.encode() not in transcript[consumed:]:
                    self.assertTrue(select.select([fd], [], [], 10)[0], "Missing prompt " + prompt)
                    data = os.read(fd, 4096)
                    self.assertTrue(data, transcript.decode())
                    transcript.extend(data)
                consumed = len(transcript)
                os.write(fd, response.encode() + b"\n")
            while select.select([fd], [], [], 10)[0]:
                try:
                    chunk = os.read(fd, 4096)
                except OSError:
                    break
                if not chunk:
                    break
                transcript.extend(chunk)
        finally:
            os.close(fd)
            _, status = os.waitpid(pid, 0)
            self.assertEqual(os.waitstatus_to_exitcode(status), exit_code, transcript.decode())
        return transcript.decode()

    def test_list_instances_on_fresh_host(self):
        self.assertEqual(self.run_script("--instances").strip(), "No Lili instances found.")
        (self.state / "list-units-fails").touch()
        self.run_script("--instances", error="Could not list systemd units.")

    def test_configure_cannot_be_combined_with_uninstall(self):
        self.install()
        output = self.interactive(["--configure", "--uninstall"], [], exit_code=1)
        self.assertIn("--configure cannot be combined with --uninstall", output)
        self.assertTrue((self.default / "lili-agent").is_file())
        self.assertTrue((self.state / "lili-agent.service.active").is_file())

    def test_access_mode_updates_runtime_policy_and_preserves_other_settings(self):
        self.install()
        unit = self.default / "lili-agent.service"
        config = self.default / ".env"
        original_env = config.read_bytes()
        self.assertIn(b"LILI_ACCESS_MODE=host\n", original_env)
        host_unit = unit.read_text()
        self.assertIn("User=root\nGroup=root\n", host_unit)
        self.assertIn("NoNewPrivileges=false\n", host_unit)
        self.assertIn("PrivateTmp=false\nProtectSystem=false\nProtectHome=false\n", host_unit)
        self.assertEqual((self.default / "data/.mock-owner").read_text().strip(), "root")

        unit.write_text(host_unit.replace("RestartSec=5", "RestartSec=9"))
        customized = unit.read_bytes()
        self.install()
        self.assertEqual(unit.read_bytes(), customized)

        self.install("--access", "isolated")
        isolated = unit.read_text()
        self.assertIn("User=lili-agent\nGroup=lili-agent\n", isolated)
        self.assertIn("NoNewPrivileges=true\n", isolated)
        self.assertIn("PrivateTmp=true\nProtectSystem=strict\nProtectHome=true\n", isolated)
        self.assertIn("RestartSec=9\n", isolated)
        self.assertEqual(config.read_bytes(), original_env.replace(b"LILI_ACCESS_MODE=host\n", b"LILI_ACCESS_MODE=isolated\n"))
        self.assertEqual((self.default / "data/.mock-owner").read_text().strip(), "lili-agent")
        self.install()
        self.assertEqual(unit.read_text(), isolated)
        self.assertIn(b"LILI_ACCESS_MODE=isolated\n", config.read_bytes())
        self.install("--access", "host")
        self.assertIn("User=root\nGroup=root\n", unit.read_text())
        self.assertEqual(config.read_bytes(), original_env)
        self.install("--access", "root", error="Choose isolated or host")

    def test_access_change_preserves_legacy_unit_until_explicit_selection(self):
        self.install()
        unit = self.default / "lili-agent.service"
        old = unit.read_text().replace("User=root\nGroup=root", "User=lili-agent\nGroup=lili-agent")
        unit.write_text(old)
        (self.default / "data/.mock-owner").write_text("lili-agent\n")
        self.install()
        self.assertEqual(unit.read_text(), old)
        self.assertIn(b"LILI_ACCESS_MODE=isolated\n", (self.default / ".env").read_bytes())
        self.install("--access", "host")
        self.assertIn("User=root\nGroup=root\n", unit.read_text())
        self.assertEqual((self.default / "data/.mock-owner").read_text().strip(), "root")

        (self.state / "mounts").write_text(str(self.default / "data/workspace") + "\n")
        self.install("--access", "isolated", error="before changing access mode.")
        self.assertIn("User=root\nGroup=root\n", unit.read_text())
        self.assertTrue((self.state / "lili-agent.service.active").is_file())

    def test_sole_named_instance_keeps_listen_address(self):
        self.install("--instance", "work", "--port", "9876")
        config = self.opt / "lili-work" / ".env"
        before = config.read_bytes()
        self.binary.write_text("#!/bin/sh\n# updated\nexit 0\n")
        self.interactive(["--binary", self.binary], [("Instance name [work]", "")])
        self.assertEqual(config.read_bytes(), before)
        self.assertIn(b"SERVER_ADDRESS=127.0.0.1:9876", before)
        self.assertEqual((config.parent / "lili-agent").read_bytes(), self.binary.read_bytes())
        self.assertFalse(self.default.exists())
        self.interactive(["--configure"], [
            ("Instance name [work]", ""),
            ("SERVER_ADDRESS [127.0.0.1:9876, Enter keeps it]", ""),
            ("CAPTCHA_ENABLED [true, Enter keeps it]", ""),
            ("ROUTER_BASE_URL [", ""), ("ROUTER_MODEL [", ""), ("ROUTER_API_KEY [", ""),
            ("TELEGRAM_BOT_TOKEN [", ""), ("Telegram admin user IDs", ""),
            ("Enable HTTPS with Certbot?", ""), ("Access mode [host]", ""),
        ])
        self.assertEqual(config.read_bytes(), before)

    def test_named_access_switch_preserves_env_order(self):
        self.install("--instance", "work", "--port", "9876")
        config = self.opt / "lili-work" / ".env"
        with config.open("ab") as output:
            output.write(b"# Keep this final comment in place.\n")
        before = config.read_bytes()
        self.install("--instance", "work", "--access", "isolated")
        self.assertEqual(config.read_bytes(), before.replace(
            b"LILI_ACCESS_MODE=host\n", b"LILI_ACCESS_MODE=isolated\n"))
        self.install("--instance", "work", "--access", "host")
        self.assertEqual(config.read_bytes(), before)

    def test_independent_lifecycle(self):
        self.install()
        original = (self.default / ".env").read_bytes()
        custom = self.root / "srv/second"
        self.install("--instance", "work", "--install-dir", custom)
        cfg = custom / ".env"
        self.assertIn("SERVER_ADDRESS=127.0.0.1:8086", cfg.read_text())
        self.assertIn(f"LILI_DATA_DIR={custom}/data", cfg.read_text())
        self.assertEqual(cfg.stat().st_mode & 0o777, 0o600)
        generated = {}
        for key, pattern in [
            ("INITIAL_ADMIN_PASS", "[0-9a-f]{32}"),
            ("JWT_SECRET", "[0-9a-f]{64}"),
            ("SWAGGER_USER", "docs-[0-9a-f]{16}"),
            ("SWAGGER_PASSWORD", "[0-9a-f]{32}"),
        ]:
            first = next(line for line in original.decode().splitlines() if line.startswith(f"{key}="))
            second = next(line for line in cfg.read_text().splitlines() if line.startswith(f"{key}="))
            self.assertRegex(first, rf"^{key}={pattern}$")
            self.assertRegex(second, rf"^{key}={pattern}$")
            self.assertNotEqual(first, second)
            generated[key] = second
        unit = (custom / "lili-agent-work.service").read_text()
        for line in ["User=root", f"EnvironmentFile={cfg}", f"WorkingDirectory={custom}"]:
            self.assertIn(line, unit)
        self.assertIn(str(custom), self.run_script("--instances"))
        self.assertIn(str(cfg), self.run_script("--instance", "work", "--status"))
        self.install("--instance", "work", "--port", "8085", error="reserved")
        self.binary.write_text("#!/bin/sh\n# v2\nexit 0\n")
        cfg.chmod(0o644)
        self.install("--instance", "work", "--port", "9001")
        self.assertEqual(cfg.stat().st_mode & 0o777, 0o600)
        self.assertIn("9001", cfg.read_text())
        for assignment in generated.values():
            self.assertIn(assignment, cfg.read_text().splitlines())
        self.assertEqual((custom / "lili-agent.previous").read_text(), "#!/bin/sh\nexit 0\n")
        self.assertIn("8086", next(custom.glob(".env.before-configure.*")).read_text())
        self.run_script("--instance", "work", "--uninstall")
        self.assertTrue(cfg.is_file())
        self.assertIn("retained", self.run_script("--instances"))
        self.install("--instance", "work")
        self.assertEqual((self.default / ".env").read_bytes(), original)

    def test_unsafe_inputs(self):
        self.install("--instance", "../a", error="Choose a name")
        self.install("--port", "65536", error="Invalid --port")
        bad = self.root / "existing"
        bad.mkdir()
        (bad / "keep").touch()
        self.install("--install-dir", bad, error="empty installation")
        link = self.root / "symlink"
        link.symlink_to(bad)
        self.install("--install-dir", link / "child", error="Symlink directory")
        bad.chmod(0o777)
        self.install("--install-dir", bad / "child", error="writable directory")
        (self.state / "listeners").write_text("LISTEN 0 16 127.0.0.1:9999 0.0.0.0:*\n")
        self.install("--port", "9999", error="in use")
        self.install()
        self.install("--instance", "a", "--install-dir", self.default / "child", error="overlaps")
        self.install("--install-dir", self.root / "other", error="Existing instance uses")
        (self.state / "lili-agent-external.service").write_text(str(bad / "keep"))
        self.assertIn("lili-agent-external.service  unmanaged", self.run_script("--instances"))
        self.install("--instance", "external", error="Migrate it explicitly")
        (self.state / "lili-agent.service").write_text(str(bad / "keep"))
        self.run_script("--uninstall", error="Migrate it explicitly")

    def test_import(self):
        sample = self.root / "import.env"
        sample.write_text("TELEGRAM_BOT_TOKEN=secret\nTELEGRAM_ALLOWED_USERS=@name\n")
        self.install("--config-file", sample, error="positive numeric")
        sample.write_text("DB_PATH=/elsewhere/shared/lili.db\n")
        self.install("--instance", "work", "--config-file", sample, error="DB_PATH must point inside")
        sample.write_text("SERVER_ADDRESS=localhost:8111\nTELEGRAM_BOT_TOKEN=123:abcdefghijklmnopqrstuv\nTELEGRAM_ALLOWED_USERS=11,22\n# comment\n")
        self.install("--config-file", sample)
        imported = (self.default / ".env").read_text()
        self.assertTrue(imported.startswith(sample.read_text()))
        self.assertRegex(imported, r"JWT_SECRET=[0-9a-f]{64}")
        signing_key = next(line for line in imported.splitlines() if line.startswith("JWT_SECRET="))
        self.install("--config-file", sample, error="already exists")
        self.install("--instance", "work", "--config-file", sample, "--port", "9000", error="already assigned")
        sample.write_text(signing_key + "\n")
        self.install("--instance", "work", "--config-file", sample, "--port", "9000", error="JWT signing key is already assigned")
        sample.write_text("TELEGRAM_BOT_TOKEN=bad\nTELEGRAM_ALLOWED_USERS=7\n")
        log = self.install("--instance", "work", "--config-file", sample, error="Invalid Telegram bot token")
        self.assertNotIn("=bad", log)
        sample.write_text("TELEGRAM_BOT_TOKEN=123:abcdefghijklmnopqrstuv\nTELEGRAM_ALLOWED_USERS=9223372036854775808\n")
        self.install("--instance", "work", "--config-file", sample, error="positive numeric")
        sample.write_text("ROUTER_BASE_URL=http://router.example/v1\nROUTER_API_KEY=test-api-secret\n")
        log = self.install("--instance", "work", "--config-file", sample, error="Use HTTPS")
        self.assertNotIn("test-api-secret", log)
        sample.write_text('OTHER="multiline\nvalue"\n')
        self.install("--instance", "work", "--config-file", sample, error="single-line")

    def test_first_install_with_https(self):
        self.mock("chown", ":")
        lineage = self.root / "lineages" / "lili-panel-panel.example.org"
        lineage.mkdir(parents=True)
        (lineage / "fullchain.pem").write_text("test certificate")
        (lineage / "privkey.pem").write_text("test key")
        self.mock("certbot", 'echo "$@" > "$STATE/certbot"')
        self.mock("curl", 'echo "$@" > "$STATE/https-check"')
        self.interactive(["--binary", self.binary], [
            ("Initial admin username [", ""),
            ("SERVER_ADDRESS [", "127.0.0.1:8443"), ("CAPTCHA_ENABLED [", ""),
            ("ROUTER_BASE_URL [", ""), ("ROUTER_MODEL [", ""), ("ROUTER_API_KEY [", ""),
            ("TELEGRAM_BOT_TOKEN [", ""), ("Telegram admin user IDs", ""),
            ("Enable HTTPS with Certbot?", "y"), ("Public DNS hostname:", "panel.example.org"),
            ("Certbot account email:", "owner@example.org"), ("Access mode [host]", "")])
        cfg = (self.default / ".env").read_text()
        self.assertEqual([line for line in cfg.splitlines() if line.startswith("SERVER_ADDRESS=")][-1],
                         "SERVER_ADDRESS=127.0.0.1:8443")
        self.assertIn("HOST_URL=https://panel.example.org:8443", cfg)
        hook = self.default / "enable-tls.sh"
        self.assertIn(f"--deploy-hook {hook} --tls-only --instance default --deploy",
                      (self.state / "certbot").read_text())
        self.assertIn("https://panel.example.org:8443/login", (self.state / "https-check").read_text())
        self.assertTrue(hook.is_file())

    def test_interactive_setup_and_revision(self):
        settings = [("SERVER_ADDRESS [", ""), ("CAPTCHA_ENABLED [", ""),
                    ("ROUTER_BASE_URL [", "http://127.0.0.1:20128/v1"), ("ROUTER_MODEL [", "model-one"),
                    ("ROUTER_API_KEY [", "private-api"), ("TELEGRAM_BOT_TOKEN [", "123:private-bot-test-secret"),
                    ("Telegram admin user IDs", "12,34"), ("Enable HTTPS with Certbot?", ""),
                    ("Access mode [host]", "")]
        log = self.interactive(["--binary", self.binary],
                               [("Initial admin username [", "owner")] + settings[:-1] +
                               [("Access mode [host]", "isolated")])
        self.assertIn("No Lili instances found.", log)
        self.assertNotIn("Instance name [", log)
        cfg = self.default / ".env"
        initial = cfg.read_text()
        self.assertIn("INITIAL_ADMIN_USER=owner", initial)
        self.assertIn("TELEGRAM_ALLOWED_USERS=12,34", initial)
        self.assertIn("ROUTER_API_KEY=private-api", initial)
        self.assertIn("# Lili access: isolated", (self.default / "lili-agent.service").read_text())
        self.assertNotIn("private-api", log)
        self.assertNotIn("123:private-bot-test-secret", log)
        edits = [(prompt.replace("Access mode [host]", "Access mode [isolated]"),
                  "model-two" if "ROUTER_MODEL" in prompt else "") for prompt, _ in settings]
        log = self.interactive(["--instance", "default", "--configure"], edits)
        self.assertIn("ROUTER_MODEL=model-two", cfg.read_text())
        self.assertRegex(cfg.read_text(), r"LILI_REV_ROUTER_MODEL=[0-9a-f]{32}")
        self.assertNotIn("LILI_REV_ROUTER_API_KEY", cfg.read_text())
        self.assertNotIn("private-api", log)
        self.assertEqual(next(self.default.glob(".env.before-configure.*")).read_text(), initial)
        self.assertIn("# Lili access: isolated", (self.default / "lili-agent.service").read_text())
        updated = cfg.read_bytes()
        log = self.interactive(["--binary", self.binary], [("Instance name [", "default")])
        self.assertIn("default  " + str(self.default), log)
        self.assertEqual(cfg.read_bytes(), updated)
        new_settings = [(prompt, "") for prompt, _ in settings]
        self.interactive(["--binary", self.binary],
                         [("Instance name [", "work"), ("Initial admin username [", "")] + new_settings)
        self.assertTrue((self.opt / "lili-work" / ".env").is_file())
        self.assertEqual(cfg.read_bytes(), updated)


if __name__ == "__main__":
    unittest.main()
