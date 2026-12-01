package tools

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/onionj/lili-agent/prompts"
	"github.com/stretchr/testify/require"
)

// Exercise the actual commands shipped to the model. Only the Linux host and
// release download are simulated; both shell invocations execute as written.
func TestLiliSystemdUpdateGuide(t *testing.T) {
	_, section, ok := strings.Cut(string(prompts.LiliSkill), "## Update a systemd installation")
	require.True(t, ok)
	_, block, ok := strings.Cut(section, "```bash\n")
	require.True(t, ok)
	script, _, ok := strings.Cut(block, "\n```")
	require.True(t, ok)
	for _, tc := range []struct {
		name, instance, group, version string
		handoff, success               bool
	}{
		{"default", "", "lili-agent.service", "v1.2.3", true, true},
		{"named", "work", "lili-agent-work.service", "v1.2.3", true, true},
		{"wrong instance", "work", "lili-agent-other.service", "v1.2.3", false, false},
		{"wrong running version", "", "lili-agent.service", "v1.2.2", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			file := func(name, content string) {
				require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0700))
			}
			file("cgroup", "0::/system.slice/"+tc.group+"\n")
			file("systemctl", `#!/bin/bash
case "$1:$3" in
is-active:*) exit 0 ;;
show:--property=ControlGroup) echo "/system.slice/$2" ;;
show:--property=MainPID) echo 123 ;;
*) exit 1 ;;
esac`)
			file("systemd-run", `#!/bin/bash
set -eu
[[ $1 == "--unit=lili-update-$EXPECTED" && $2 == --collect && $3 == --property=Type=exec && $4 == --property=PrivateTmp=yes ]] || exit 1
touch "$FIXTURE/handoff"
shift 4
exec "$@"`)
			file("curl", `#!/bin/bash
set -eu
if [[ ${!#} == https://github.com/onionj/lili-agent/releases/latest ]]; then echo https://github.com/onionj/lili-agent/releases/tag/v1.2.3; exit; fi
[[ " $* " == *" https://github.com/onionj/lili-agent/releases/download/v1.2.3/install.sh -o "* ]] || exit 1
cp "$FIXTURE/installer" "${!#}"`)
			file("installer", `#!/bin/bash
[[ $# == 5 && $1 == --instance && $2 == "$EXPECTED" && $3 == --version && $4 == v1.2.3 && $5 == --non-interactive ]]`)
			file("exe", "#!/bin/sh\necho 'lili-agent version "+tc.version+"'\n")
			proc := strings.NewReplacer("/run/lili-update.XXXXXXXX", `"$FIXTURE"/worker.XXXXXXXX`, "/proc/self/cgroup", `"$FIXTURE/cgroup"`, "/proc/$pid/exe", "$FIXTURE/exe", "$EUID == 0", "$EUID == "+strconv.Itoa(os.Geteuid()))
			cmd := exec.Command("bash", "-c", proc.Replace(script))
			expected := tc.instance
			if expected == "" {
				expected = "default"
			}
			cmd.Env = append(os.Environ(), "TMPDIR="+dir, "PATH="+dir+":"+os.Getenv("PATH"), "FIXTURE="+dir, "EXPECTED="+expected, "LILI_INSTANCE_NAME="+tc.instance)
			output, err := cmd.CombinedOutput()
			if tc.success {
				require.NoError(t, err, string(output))
				require.Contains(t, string(output), "Verified "+tc.group+" running v1.2.3")
			} else {
				require.Error(t, err)
				require.NotContains(t, string(output), "Verified")
			}
			if tc.handoff {
				require.FileExists(t, filepath.Join(dir, "handoff"))
			} else {
				require.NoFileExists(t, filepath.Join(dir, "handoff"))
			}
		})
	}
}
