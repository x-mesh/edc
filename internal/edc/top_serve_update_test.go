package edc

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// topServeUpdateTarget는 update가 바꾼 파일이다. macOS의 임시 디렉터리는 symlink 아래에 있어 update처럼 실제 경로로 푼다.
func topServeUpdateTarget(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "edc")
	if err := os.WriteFile(path, []byte("new"), 0o755); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func topServeWriteService(t *testing.T, host topServeInstallHost, binary string) {
	t.Helper()
	args := []string{binary, "top", "serve", "--listen", ":9797", "--name", `web "1" 50% $HOME`}
	content := topServeUnit(args)
	if host.goos == "darwin" {
		content = topServePlist(args, host.logPath)
	}
	if err := os.MkdirAll(filepath.Dir(host.servicePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(host.servicePath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// install이 쓴 unit과 plist에서 인자를 그대로 되읽는다. 따옴표, %, $, &, < 가 든 값도 같다.
func TestTopServeServiceArgsRoundTrip(t *testing.T) {
	args := []string{"/opt/my edc/edc", "top", "serve", "--name", `web "1" 50% $HOME \x a<b&c`}
	var line string
	for _, text := range strings.Split(topServeUnit(args), "\n") {
		if rest, found := strings.CutPrefix(text, "ExecStart="); found {
			line = rest
		}
	}
	if got, ok := topServeUnitArgs(line); !ok || !slices.Equal(got, args) {
		t.Fatalf("unit: %q %v", got, ok)
	}
	if got, ok := topServePlistArgs([]byte(topServePlist(args, "/tmp/log"))); !ok || !slices.Equal(got, args) {
		t.Fatalf("plist: %q %v", got, ok)
	}
	for _, broken := range []string{"", "/usr/bin/edc top", `"/usr/bin/edc`} {
		if got, ok := topServeUnitArgs(broken); ok {
			t.Errorf("%q read as %q", broken, got)
		}
	}
}

func TestTopServeAfterUpdateRestartsLinuxService(t *testing.T) {
	fake := &topServeFakeHost{state: "active"}
	host, stdout, stderr := fake.host(t, "linux")
	target := topServeUpdateTarget(t)
	topServeWriteService(t, host, target)
	host.afterUpdate(target, "")
	if !slices.Contains(fake.calls, "systemctl restart "+topServeUnitName) || !strings.Contains(stdout.String(), T("cli.update.serve_restarted", topServeUnitName)) {
		t.Fatalf("calls %v\nstdout %s\nstderr %s", fake.calls, stdout, stderr)
	}
}

// root가 아니면 sudo -n으로 다시 시작한다. 암호가 필요해 실패하면 명령을 안내한다.
func TestTopServeAfterUpdateUsesSudoWithoutPrompt(t *testing.T) {
	fake := &topServeFakeHost{state: "active"}
	host, stdout, _ := fake.host(t, "linux")
	host.euid = 1000
	target := topServeUpdateTarget(t)
	topServeWriteService(t, host, target)
	host.afterUpdate(target, "/usr/bin/sudo")
	if !slices.Contains(fake.calls, "sudo -n systemctl restart "+topServeUnitName) || !strings.Contains(stdout.String(), T("cli.update.serve_restarted", topServeUnitName)) {
		t.Fatalf("calls %v\nstdout %s", fake.calls, stdout)
	}

	fake = &topServeFakeHost{state: "active", failStep: "sudo -n"}
	host, stdout, stderr := fake.host(t, "linux")
	host.euid = 1000
	topServeWriteService(t, host, target)
	host.afterUpdate(target, "/usr/bin/sudo")
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), "sudo systemctl restart "+topServeUnitName) {
		t.Fatalf("stdout %s\nstderr %s", stdout, stderr)
	}
}

func TestTopServeAfterUpdateRestartsLaunchAgent(t *testing.T) {
	fake := &topServeFakeHost{state: "running", loaded: true}
	host, stdout, stderr := fake.host(t, "darwin")
	target := topServeUpdateTarget(t)
	topServeWriteService(t, host, target)
	host.afterUpdate(target, "")
	if !slices.Contains(fake.calls, "launchctl kickstart -k gui/501/"+topServeLaunchdLabel) || !strings.Contains(stdout.String(), T("cli.update.serve_restarted", topServeLaunchdLabel)) {
		t.Fatalf("calls %v\nstdout %s\nstderr %s", fake.calls, stdout, stderr)
	}
}

// 다시 시작했는데 port가 열리지 않으면 성공이라 하지 않는다.
func TestTopServeAfterUpdateReportsAFailedStart(t *testing.T) {
	fake := &topServeFakeHost{state: "active", dialErr: os.ErrDeadlineExceeded}
	host, stdout, stderr := fake.host(t, "linux")
	target := topServeUpdateTarget(t)
	topServeWriteService(t, host, target)
	host.afterUpdate(target, "")
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), "systemctl restart "+topServeUnitName) || !strings.Contains(stderr.String(), "journalctl") {
		t.Fatalf("stdout %s\nstderr %s", stdout, stderr)
	}
}

func TestTopServeAfterUpdateLeavesOtherCases(t *testing.T) {
	target := topServeUpdateTarget(t)

	// 다른 파일을 실행하는 serve는 다시 시작해도 옛 판이므로, 그 파일을 업데이트하라고 안내한다.
	fake := &topServeFakeHost{state: "active"}
	host, stdout, _ := fake.host(t, "linux")
	topServeWriteService(t, host, "/opt/other/edc")
	host.afterUpdate(target, "")
	if len(fake.calls) != 0 || !strings.Contains(stdout.String(), ": /opt/other/edc update") {
		t.Fatalf("other binary: calls %v, stdout %s", fake.calls, stdout)
	}
	host.euid, stdout = 1000, &bytes.Buffer{}
	host.stdout = stdout
	host.afterUpdate(target, "")
	if !strings.Contains(stdout.String(), "sudo /opt/other/edc update") {
		t.Fatalf("other binary as a user: %s", stdout)
	}

	fake = &topServeFakeHost{state: "inactive"}
	host, stdout, _ = fake.host(t, "linux")
	topServeWriteService(t, host, target)
	host.afterUpdate(target, "")
	if slices.ContainsFunc(fake.calls, func(call string) bool { return strings.Contains(call, "restart") }) || !strings.Contains(stdout.String(), T("cli.update.serve_stopped", topServeUnitName)) {
		t.Fatalf("stopped: calls %v, stdout %s", fake.calls, stdout)
	}

	// serve를 등록하지 않았거나 systemd가 없으면 아무것도 하지 않는다.
	for _, systemd := range []bool{true, false} {
		fake = &topServeFakeHost{state: "active"}
		host, stdout, stderr := fake.host(t, "linux")
		host.systemd = systemd
		if !systemd {
			topServeWriteService(t, host, target)
		}
		host.afterUpdate(target, "")
		if len(fake.calls) != 0 || stdout.Len() != 0 || stderr.Len() != 0 {
			t.Fatalf("systemd %v: calls %v, stdout %s, stderr %s", systemd, fake.calls, stdout, stderr)
		}
	}
}

// 안내하는 업데이트 명령은 공백이나 셸 문자가 있는 경로를 한 단어로 감싼다.
func TestTopServeUpdateCommandQuotesThePath(t *testing.T) {
	host := topServeInstallHost{goos: "linux", euid: 1000}
	for binary, want := range map[string]string{
		"/opt/other/edc":          "sudo /opt/other/edc update",
		"/opt/my tools/edc":       "sudo '/opt/my tools/edc' update",
		"/opt/it's; rm -rf ~/edc": `sudo '/opt/it'"'"'s; rm -rf ~/edc' update`,
	} {
		if got := host.updateCommand(binary); got != want {
			t.Errorf("%q: %q, want %q", binary, got, want)
		}
	}
	host.goos = "darwin"
	if got := host.updateCommand("/Applications/My Tools/edc"); got != "'/Applications/My Tools/edc' update" {
		t.Errorf("darwin: %q", got)
	}
}

// sudo 경로를 받지 못한 일반 사용자는 알려진 경로에서 sudo를 찾고, 없으면 다시 시작하지 않고 명령을 안내한다.
func TestTopServeAfterUpdateFindsSudo(t *testing.T) {
	saved, savedPaths := captureExecutable, captureSudoPaths
	t.Cleanup(func() { captureExecutable, captureSudoPaths = saved, savedPaths })
	captureSudoPaths = []string{"/nonexistent/sudo", "/found/sudo"}
	captureExecutable = func(path string) bool { return path == "/found/sudo" }
	fake := &topServeFakeHost{state: "active"}
	host, stdout, _ := fake.host(t, "linux")
	host.euid = 1000
	target := topServeUpdateTarget(t)
	topServeWriteService(t, host, target)
	host.afterUpdate(target, "")
	if !slices.Contains(fake.calls, "sudo -n systemctl restart "+topServeUnitName) || !strings.Contains(stdout.String(), T("cli.update.serve_restarted", topServeUnitName)) {
		t.Fatalf("found: calls %v stdout %s", fake.calls, stdout)
	}

	captureExecutable = func(string) bool { return false }
	fake = &topServeFakeHost{state: "active"}
	host, stdout, stderr := fake.host(t, "linux")
	host.euid = 1000
	topServeWriteService(t, host, target)
	host.afterUpdate(target, "")
	if slices.ContainsFunc(fake.calls, func(call string) bool { return strings.Contains(call, "restart") }) || stdout.Len() != 0 ||
		!strings.Contains(stderr.String(), "sudo systemctl restart "+topServeUnitName) {
		t.Fatalf("missing: calls %v stdout %s stderr %s", fake.calls, stdout, stderr)
	}
}

// macOS에서 kickstart가 실패하거나 다시 시작한 뒤 port가 열리지 않으면 성공이라 하지 않고 launchctl 명령을 안내한다.
func TestTopServeAfterUpdateReportsLaunchAgentFailures(t *testing.T) {
	target := topServeUpdateTarget(t)
	for name, fake := range map[string]*topServeFakeHost{
		"kickstart": {state: "running", loaded: true, failStep: "launchctl kickstart"},
		"port":      {state: "running", loaded: true, dialErr: os.ErrDeadlineExceeded},
	} {
		host, stdout, stderr := fake.host(t, "darwin")
		topServeWriteService(t, host, target)
		host.afterUpdate(target, "")
		if stdout.Len() != 0 || !strings.Contains(stderr.String(), "launchctl kickstart -k gui/501/"+topServeLaunchdLabel) {
			t.Errorf("%s: stdout %s stderr %s", name, stdout, stderr)
		}
	}
}
