//go:build darwin || linux

package installer_test

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/stretchr/testify/require"
)

type fixture struct {
	t                                      *testing.T
	root, home, state, bin, binary, script string
	env                                    []string
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(data)
}
func write(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, []byte(content), mode))
}
func nativeTool(t *testing.T, name string) string {
	t.Helper()
	if path, err := exec.LookPath("g" + name); err == nil {
		return path
	}
	path, err := exec.LookPath(name)
	require.NoError(t, err)
	return path
}

func setup(t *testing.T) *fixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	f := &fixture{t: t, root: root, home: filepath.Join(root, "opt/lili"), state: filepath.Join(root, "systemd"), bin: filepath.Join(root, "bin"), binary: filepath.Join(root, "release"), script: filepath.Join(root, "install.sh")}
	for _, dir := range []string{f.state, f.bin} {
		require.NoError(t, os.Mkdir(dir, 0755))
	}
	// Redirect host paths only in the temporary copy. Fail if an installer change
	// prevents substitution, before running any system-management command.
	script := read(t, "../../scripts/install.sh")
	for _, pair := range [][2]string{
		{"registry=/opt/lili-agent-instances", "registry=" + root + "/registry"},
		{"default_dir=/opt/lili", "default_dir=" + f.home},
		{"/run/systemd/system", f.state},
		{"$EUID == 0", fmt.Sprintf("$EUID == %d", os.Geteuid())},
		{"/etc/letsencrypt/live", root + "/lineages"},
		{"while [[ $path != / ]]", "while [[ $path != " + root + " ]]"},
		{"|/tmp/*)", ")"},
	} {
		require.Contains(t, script, pair[0])
		script = strings.ReplaceAll(script, pair[0], pair[1])
	}
	write(t, f.script, script, 0700)
	write(t, f.binary, "#!/bin/sh\nexit 0\n", 0755)
	f.env = append(os.Environ(), "PATH="+f.bin+":"+os.Getenv("PATH"), "STATE="+f.state, "REAL_STAT="+nativeTool(t, "stat"), "REAL_INSTALL="+nativeTool(t, "install"))
	for _, tool := range []string{"stat", "install", "systemctl", "find"} {
		write(t, filepath.Join(f.bin, tool), read(t, filepath.Join("testdata", tool)), 0755)
	}
	for tool, body := range map[string]string{"uname": "echo Linux", "flock": ":", "sleep": ":", "useradd": ":", "getent": "exit 2", "runuser": `shift 3; exec "$@"`, "ss": `if [ -f "$STATE/listeners" ]; then cat "$STATE/listeners"; fi`, "findmnt": `if [ -f "$STATE/mounts" ]; then cat "$STATE/mounts"; fi`} {
		f.mock(tool, body)
	}
	for _, tool := range []string{"mv", "realpath"} {
		require.NoError(t, os.Symlink(nativeTool(t, tool), filepath.Join(f.bin, tool)))
	}
	return f
}
func (f *fixture) mock(tool, body string) {
	write(f.t, filepath.Join(f.bin, tool), "#!/bin/sh\nset -eu\n"+body+"\n", 0755)
}
func (f *fixture) command(args ...string) (*exec.Cmd, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(f.t.Context(), 45*time.Second)
	cmd := exec.CommandContext(ctx, "bash", append([]string{f.script}, args...)...)
	cmd.Env = f.env
	return cmd, cancel
}
func (f *fixture) run(wantError string, args ...string) string {
	f.t.Helper()
	cmd, cancel := f.command(append([]string{"--non-interactive"}, args...)...)
	defer cancel()
	output, err := cmd.CombinedOutput()
	if wantError == "" {
		require.NoError(f.t, err, "%s", output)
	} else {
		require.Error(f.t, err)
		require.Contains(f.t, string(output), wantError)
	}
	return string(output)
}
func (f *fixture) install(args ...string) string {
	f.t.Helper()
	return f.run("", append([]string{"--binary", f.binary}, args...)...)
}
func (f *fixture) reject(message string, args ...string) string {
	f.t.Helper()
	return f.run(message, append([]string{"--binary", f.binary}, args...)...)
}

type answer struct{ prompt, value string }

func (f *fixture) interactive(args []string, answers []answer, status int) string {
	f.t.Helper()
	cmd, cancel := f.command(args...)
	defer cancel()
	terminal, err := pty.Start(cmd)
	require.NoError(f.t, err)
	defer terminal.Close()
	defer func() {
		cancel()
		if cmd.ProcessState == nil {
			_ = cmd.Wait()
		}
	}()
	reader := bufio.NewReader(terminal)
	var log bytes.Buffer
	for _, a := range answers {
		start := log.Len()
		for !bytes.HasSuffix(log.Bytes()[start:], []byte(a.prompt)) {
			b, err := reader.ReadByte()
			require.NoError(f.t, err, "waiting for %q: %s", a.prompt, log.String())
			log.WriteByte(b)
		}
		_, err := fmt.Fprintln(terminal, a.value)
		require.NoError(f.t, err)
	}
	// PTYs may report EIO instead of EOF when the child exits.
	_, _ = io.Copy(&log, reader)
	_ = cmd.Wait()
	require.Equal(f.t, status, cmd.ProcessState.ExitCode(), log.String())
	return log.String()
}
