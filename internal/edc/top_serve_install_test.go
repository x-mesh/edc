package edc

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// topServeFakeHost는 실제 systemctl·launchctl 대신 부른 명령을 적고, launchd에 job이 올라가 있는지만 흉내 낸다.
type topServeFakeHost struct {
	calls    []string
	loaded   bool
	gui      bool
	state    string
	failStep string
	answer   bool
	asked    int
	dialErr  error
}

func (fake *topServeFakeHost) host(t *testing.T, goos string) (topServeInstallHost, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	directory := t.TempDir()
	var stdout, stderr bytes.Buffer
	host := topServeInstallHost{goos: goos, uid: 501, executable: "/usr/local/bin/edc", systemd: true,
		servicePath: filepath.Join(directory, "service", "edc-top-serve"), stateDir: filepath.Join(directory, "state"),
		logPath: filepath.Join(directory, "logs", "top-serve.log"), stdout: &stdout, stderr: &stderr, sleep: func(time.Duration) {},
		dial: func(string) error { return fake.dialErr },
		confirm: func(detail, question string) (bool, error) {
			fake.asked++
			return fake.answer, nil
		},
		run: func(ctx context.Context, name string, args ...string) (string, error) {
			call := strings.Join(append([]string{filepath.Base(name)}, args...), " ")
			fake.calls = append(fake.calls, call)
			if fake.failStep != "" && strings.HasPrefix(call, fake.failStep) {
				return "unit failed", errors.New("exit status 1")
			}
			switch {
			case strings.HasPrefix(call, "systemctl show"):
				return fake.state, nil
			case call == "launchctl print gui/501":
				if !fake.gui {
					return "", errors.New("exit status 113")
				}
				return "", nil
			case strings.HasPrefix(call, "launchctl print gui/501/"):
				if !fake.loaded {
					return "", errors.New("exit status 113")
				}
				return "state = " + fake.state, nil
			case strings.HasPrefix(call, "launchctl bootout"):
				fake.loaded = false
			case strings.HasPrefix(call, "launchctl bootstrap"):
				fake.loaded = true
			}
			return "", nil
		}}
	host.euid = 501
	if goos == "linux" {
		// 실제 Linux host에는 /etc/systemd/system이 늘 있다.
		host.euid = 0
		if err := os.MkdirAll(filepath.Dir(host.servicePath), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return host, &stdout, &stderr
}

func topServeInstallArgs(directory string, extra ...string) []string {
	return append([]string{"--token-file", filepath.Join(directory, "config", "top-serve.token")}, extra...)
}

func TestTopServeUnitQuotesEveryValue(t *testing.T) {
	unit := topServeUnit([]string{"/opt/edc/bin/edc", "--name", `web 1 "a" 50% $HOME \x`})
	want := `ExecStart="/opt/edc/bin/edc" "--name" "web 1 \"a\" 50%% $$HOME \\x"`
	if !strings.Contains(unit, want+"\n") {
		t.Fatalf("unit:\n%s\nwant line %s", unit, want)
	}
	for _, line := range []string{"Restart=on-failure", "RestartPreventExitStatus=2", "WantedBy=multi-user.target"} {
		if !strings.Contains(unit, line+"\n") {
			t.Errorf("unit has no %s", line)
		}
	}
}

func TestTopServePlistEscapesValues(t *testing.T) {
	plist := topServePlist([]string{"/Users/a b/edc", "--name", "a<b&c"}, "/Users/a b/Library/Logs/edc/top-serve.log")
	for _, want := range []string{"<string>/Users/a b/edc</string>", "<string>a&lt;b&amp;c</string>", "<key>SuccessfulExit</key>\n\t\t<false/>", "<string>" + topServeLaunchdLabel + "</string>"} {
		if !strings.Contains(plist, want) {
			t.Errorf("plist has no %q:\n%s", want, plist)
		}
	}
}

func TestTopServeInstallDryRunChangesNothing(t *testing.T) {
	fake := &topServeFakeHost{}
	host, stdout, _ := fake.host(t, "linux")
	host.euid = 1000
	directory := t.TempDir()
	if code := runTopServeInstall(topServeInstallArgs(directory, "-n", "--name", "web-1"), host); code != 0 {
		t.Fatalf("exit %d", code)
	}
	for _, want := range []string{"ExecStart=\"/usr/local/bin/edc\" \"top\" \"serve\" \"--listen\" \":9797\"", "\"--write\" \"" + filepath.Join(host.stateDir, "top.db") + "\"", "\"--name\" \"web-1\"", "a new token"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("dry run output has no %q:\n%s", want, stdout)
		}
	}
	for _, path := range []string{host.servicePath, host.stateDir, filepath.Join(directory, "config")} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s exists after -n: %v", path, err)
		}
	}
	if len(fake.calls) != 0 || fake.asked != 0 {
		t.Fatalf("dry run ran %v and asked %d times", fake.calls, fake.asked)
	}
}

func TestTopServeInstallLinuxWritesStartsAndChecks(t *testing.T) {
	fake := &topServeFakeHost{state: "active"}
	host, stdout, stderr := fake.host(t, "linux")
	directory := t.TempDir()
	if code := runTopServeInstall(topServeInstallArgs(directory, "--yes", "--record-top", "5", "-w"), host); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	unit, err := os.ReadFile(host.servicePath)
	if err != nil {
		t.Fatal(err)
	}
	tokenPath := filepath.Join(directory, "config", "top-serve.token")
	for _, want := range []string{"\"--token-file\" \"" + tokenPath + "\"", "\"--write\" \"" + filepath.Join(host.stateDir, "top.db") + "\"", "\"--record-top\" \"5\""} {
		if !strings.Contains(string(unit), want) {
			t.Errorf("unit has no %s:\n%s", want, unit)
		}
	}
	if _, err := readTopServeToken(tokenPath); err != nil {
		t.Fatalf("created token: %v", err)
	}
	if info, err := os.Stat(host.stateDir); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("state directory: %v %v", info, err)
	}
	want := "systemctl daemon-reload|systemctl enable edc-top-serve.service|systemctl restart edc-top-serve.service|systemctl show -p ActiveState --value edc-top-serve.service"
	if got := strings.Join(fake.calls, "|"); got != want {
		t.Fatalf("calls = %s", got)
	}
	if fake.asked != 0 || !strings.Contains(stdout.String(), "new token in "+tokenPath) {
		t.Fatalf("asked %d, stdout %s", fake.asked, stdout)
	}
}

func TestTopServeInstallKeepsAnExistingToken(t *testing.T) {
	fake := &topServeFakeHost{state: "active"}
	host, _, stderr := fake.host(t, "linux")
	directory := t.TempDir()
	tokenPath := filepath.Join(directory, "config", "top-serve.token")
	os.MkdirAll(filepath.Dir(tokenPath), 0o700)
	if err := os.WriteFile(tokenPath, []byte("shared-token-0123456789\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := runTopServeInstall(topServeInstallArgs(directory, "--yes"), host); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if data, _ := os.ReadFile(tokenPath); string(data) != "shared-token-0123456789\n" {
		t.Fatalf("token changed to %q", data)
	}
}

func TestTopServeInstallRefusesWithoutChanges(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*topServeInstallHost, *topServeFakeHost, string)
		args  []string
		code  int
	}{
		{"declined", func(*topServeInstallHost, *topServeFakeHost, string) {}, nil, 4},
		{"not root", func(host *topServeInstallHost, _ *topServeFakeHost, _ string) { host.euid = 1000 }, nil, 3},
		{"no systemd", func(host *topServeInstallHost, _ *topServeFakeHost, _ string) { host.systemd = false }, nil, 2},
		{"other OS", func(host *topServeInstallHost, _ *topServeFakeHost, _ string) { host.goos = "freebsd" }, nil, 2},
		{"bad option", func(*topServeInstallHost, *topServeFakeHost, string) {}, []string{"--record-top", "500"}, 2},
		{"line break", func(*topServeInstallHost, *topServeFakeHost, string) {}, []string{"--name", "a\nExecStartPre=/bin/sh"}, 2},
		{"loose token", func(_ *topServeInstallHost, _ *topServeFakeHost, directory string) {
			os.MkdirAll(filepath.Join(directory, "config"), 0o700)
			token := filepath.Join(directory, "config", "top-serve.token")
			os.WriteFile(token, []byte("loose-token-0123456789"), 0o600)
			// umask가 077이면 WriteFile에 0644를 주어도 0600이 된다.
			os.Chmod(token, 0o644)
		}, nil, 2},
		{"extra argument", func(*topServeInstallHost, *topServeFakeHost, string) {}, []string{"now"}, 2},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			fake := &topServeFakeHost{state: "active"}
			host, _, _ := fake.host(t, "linux")
			directory := t.TempDir()
			test.setup(&host, fake, directory)
			if code := runTopServeInstall(topServeInstallArgs(directory, test.args...), host); code != test.code {
				t.Fatalf("exit %d, want %d", code, test.code)
			}
			for _, path := range []string{host.servicePath, host.stateDir} {
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("%s exists: %v", path, err)
				}
			}
			if len(fake.calls) != 0 {
				t.Errorf("ran %v", fake.calls)
			}
		})
	}
}

func TestTopServeInstallReportsAServiceThatDoesNotStay(t *testing.T) {
	for _, test := range []struct {
		name    string
		state   string
		dialErr error
	}{{"exited", "failed", nil}, {"port never opens", "active", errors.New("refused")}} {
		t.Run(test.name, func(t *testing.T) {
			fake := &topServeFakeHost{state: test.state, dialErr: test.dialErr}
			host, _, stderr := fake.host(t, "linux")
			if code := runTopServeInstall(topServeInstallArgs(t.TempDir(), "--yes"), host); code != 1 {
				t.Fatalf("exit %d", code)
			}
			if !strings.Contains(stderr.String(), "journalctl -u edc-top-serve.service") {
				t.Fatalf("stderr = %s", stderr)
			}
		})
	}
}

func TestTopServeInstallStopsAtAFailedStep(t *testing.T) {
	fake := &topServeFakeHost{state: "active", failStep: "systemctl enable"}
	host, _, stderr := fake.host(t, "linux")
	if code := runTopServeInstall(topServeInstallArgs(t.TempDir(), "--yes"), host); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if got := strings.Join(fake.calls, "|"); got != "systemctl daemon-reload|systemctl enable edc-top-serve.service" || !strings.Contains(stderr.String(), "unit failed") {
		t.Fatalf("calls %s, stderr %s", got, stderr)
	}
}

func TestTopServeInstallDarwinReplacesALoadedAgent(t *testing.T) {
	fake := &topServeFakeHost{gui: true, loaded: true, state: "running", answer: true}
	host, _, stderr := fake.host(t, "darwin")
	if code := runTopServeInstall(topServeInstallArgs(t.TempDir()), host); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	target := "gui/501/" + topServeLaunchdLabel
	want := "launchctl print gui/501|launchctl print " + target + "|launchctl bootout " + target + "|launchctl print " + target +
		"|launchctl bootstrap gui/501 " + host.servicePath + "|launchctl print " + target
	if got := strings.Join(fake.calls, "|"); got != want {
		t.Fatalf("calls =\n%s\nwant\n%s", got, want)
	}
	if fake.asked != 1 {
		t.Fatalf("asked %d", fake.asked)
	}
	if _, err := os.Stat(filepath.Dir(host.logPath)); err != nil {
		t.Fatal(err)
	}
}

func TestTopServeInstallDarwinNeedsALoginSession(t *testing.T) {
	fake := &topServeFakeHost{answer: true}
	host, _, stderr := fake.host(t, "darwin")
	if code := runTopServeInstall(topServeInstallArgs(t.TempDir()), host); code != 1 || !strings.Contains(stderr.String(), "login session") {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if fake.asked != 0 {
		t.Fatal("asked before checking the session")
	}
	if _, err := os.Lstat(host.servicePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("plist written: %v", err)
	}
	host.euid = 0
	if code := runTopServeInstall(nil, host); code != 3 {
		t.Fatalf("root on macOS: exit %d", code)
	}
}

func TestTopServeInstallNeedsAFixedPort(t *testing.T) {
	for _, listen := range []string{":0", "127.0.0.1:0"} {
		fake := &topServeFakeHost{state: "active"}
		host, _, stderr := fake.host(t, "linux")
		if code := runTopServeInstall(topServeInstallArgs(t.TempDir(), "--yes", "--listen", listen), host); code != 2 || !strings.Contains(stderr.String(), "fixed port") {
			t.Fatalf("%s: exit %d: %s", listen, code, stderr)
		}
		if _, err := os.Lstat(host.servicePath); !errors.Is(err, os.ErrNotExist) || len(fake.calls) != 0 {
			t.Fatalf("%s: unit %v, calls %v", listen, err, fake.calls)
		}
	}
}

func TestTopServeInstallPathsNeedAHome(t *testing.T) {
	for _, home := range []string{"", "relative"} {
		host := topServeInstallHost{goos: "darwin"}
		if err := host.setPaths(home); err == nil {
			t.Fatalf("home %q: paths %q %q", home, host.servicePath, host.stateDir)
		}
	}
	host := topServeInstallHost{goos: "darwin"}
	if err := host.setPaths("/Users/a"); err != nil || host.servicePath != "/Users/a/Library/LaunchAgents/"+topServeLaunchdLabel+".plist" {
		t.Fatalf("%v %s", err, host.servicePath)
	}
	host = topServeInstallHost{goos: "linux"}
	if err := host.setPaths(""); err != nil || host.stateDir != "/var/lib/edc" {
		t.Fatalf("linux without home: %v %s", err, host.stateDir)
	}
}

func TestTopServeUninstallDarwin(t *testing.T) {
	for _, loaded := range []bool{true, false} {
		fake := &topServeFakeHost{loaded: loaded}
		host, _, stderr := fake.host(t, "darwin")
		os.MkdirAll(filepath.Dir(host.servicePath), 0o755)
		os.WriteFile(host.servicePath, []byte("<plist/>\n"), 0o644)
		if code := runTopServeUninstall([]string{"--yes"}, host); code != 0 {
			t.Fatalf("loaded %v: exit %d: %s", loaded, code, stderr)
		}
		target := "launchctl print gui/501/" + topServeLaunchdLabel
		want := target
		if loaded {
			want = target + "|launchctl bootout gui/501/" + topServeLaunchdLabel + "|" + target
		}
		if got := strings.Join(fake.calls, "|"); got != want {
			t.Fatalf("loaded %v: calls %s", loaded, got)
		}
		if _, err := os.Lstat(host.servicePath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("plist left: %v", err)
		}
	}
}

func TestTopServeUninstall(t *testing.T) {
	fake := &topServeFakeHost{state: "active"}
	host, stdout, _ := fake.host(t, "linux")
	if code := runTopServeUninstall([]string{"--yes"}, host); code != 0 || !strings.Contains(stdout.String(), "is not installed") || len(fake.calls) != 0 {
		t.Fatalf("nothing installed: exit %d, %s, %v", code, stdout, fake.calls)
	}
	os.MkdirAll(filepath.Dir(host.servicePath), 0o755)
	os.WriteFile(host.servicePath, []byte("[Unit]\n"), 0o644)
	if code := runTopServeUninstall([]string{"-n"}, host); code != 0 || len(fake.calls) != 0 {
		t.Fatalf("dry run: exit %d, %v", code, fake.calls)
	}
	if code := runTopServeUninstall(nil, host); code != 4 {
		t.Fatalf("declined: exit %d", code)
	}
	if code := runTopServeUninstall([]string{"--yes"}, host); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if got := strings.Join(fake.calls, "|"); got != "systemctl disable --now edc-top-serve.service|systemctl daemon-reload" {
		t.Fatalf("calls = %s", got)
	}
	if _, err := os.Lstat(host.servicePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unit left: %v", err)
	}
}

func TestTopServeLocalAddress(t *testing.T) {
	for listen, want := range map[string]string{":9797": "127.0.0.1:9797", "0.0.0.0:80": "127.0.0.1:80", "[::]:9797": "[::1]:9797", "10.0.0.5:9797": "10.0.0.5:9797"} {
		if got, err := topServeLocalAddress(listen); err != nil || got != want {
			t.Errorf("%s: %s %v, want %s", listen, got, err, want)
		}
	}
}
