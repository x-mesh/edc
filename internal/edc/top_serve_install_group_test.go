package edc

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// topServeGroupFake는 원격 호스트를 흉내 낸다. probe는 탐지 결과, serve는 /v1/sample 상태를 차례로 돌려준다.
type topServeGroupFake struct {
	mu       sync.Mutex
	probe    map[string]remoteCapture
	serve    map[string][]string
	install  map[string]remoteCapture
	commands map[string][]string
	uploads  map[string][]string
	ports    []int
	// mkdirErr와 uploadErr는 그 단계가 실패하는 호스트다.
	mkdirErr  map[string]remoteCapture
	uploadErr map[string]remoteCommandResult
}

func newTopServeGroupFake() *topServeGroupFake {
	return &topServeGroupFake{probe: map[string]remoteCapture{}, serve: map[string][]string{}, install: map[string]remoteCapture{},
		commands: map[string][]string{}, uploads: map[string][]string{}, mkdirErr: map[string]remoteCapture{}, uploadErr: map[string]remoteCommandResult{}}
}

func topServeGroupProbeOutput(path, version, config string) remoteCapture {
	return remoteCapture{Stdout: "path=" + path + "\nversion=edc " + version + " (schema 1.0)\nconfig=" + config + "\n"}
}

func (fake *topServeGroupFake) remote() topServeGroupRemote {
	return topServeGroupRemote{
		capture: func(ctx context.Context, target, command string, timeout time.Duration) remoteCapture {
			fake.mu.Lock()
			defer fake.mu.Unlock()
			fake.commands[target] = append(fake.commands[target], command)
			switch {
			case strings.HasPrefix(command, "sh -c "):
				return fake.probe[target]
			case strings.Contains(command, " top serve install "):
				return fake.install[target]
			case strings.Contains(command, "mkdir -p"):
				return fake.mkdirErr[target]
			}
			return remoteCapture{}
		},
		upload: func(ctx context.Context, target, source, destination, mode string, timeout time.Duration) remoteCommandResult {
			fake.mu.Lock()
			defer fake.mu.Unlock()
			fake.uploads[target] = append(fake.uploads[target], source+" -> "+destination+" "+mode)
			return fake.uploadErr[target]
		},
		fetch: func(ctx context.Context, host remoteHost, token string, port int) topGroupResult {
			fake.mu.Lock()
			defer fake.mu.Unlock()
			fake.ports = append(fake.ports, port)
			states := fake.serve[host.Name]
			if len(states) == 0 {
				return topGroupResult{Host: host.Name, State: topGroupStateDown}
			}
			state := states[0]
			if len(states) > 1 {
				fake.serve[host.Name] = states[1:]
			}
			return topGroupResult{Host: host.Name, State: state}
		},
	}
}

// topServeGroupSetup은 inventory와 token 파일을 만들고 --group 설치에 쓸 인자를 돌려준다.
func topServeGroupSetup(t *testing.T, inventory string) (string, []string) {
	t.Helper()
	directory := t.TempDir()
	inventoryPath := filepath.Join(directory, "inventory.yaml")
	if err := os.WriteFile(inventoryPath, []byte(inventory), 0o600); err != nil {
		t.Fatal(err)
	}
	tokenPath := filepath.Join(directory, "top-serve.token")
	if err := os.WriteFile(tokenPath, []byte("0123456789abcdef0123456789abcdef\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return tokenPath, []string{"--group", "lab", "--inventory", inventoryPath, "--token-file", tokenPath}
}

const topServeGroupInventory = `hosts:
  - name: alpha
    target: root@alpha
  - name: beta
  - name: gamma
  - name: delta
groups:
  lab: [alpha, beta, gamma, delta]
`

func TestTopServeInstallGroupDryRunPlansAndChangesNothing(t *testing.T) {
	fake := newTopServeGroupFake()
	fake.probe["root@alpha"] = topServeGroupProbeOutput("/root/.local/bin/edc", "0.114.2", "/root/.config/edc")
	fake.probe["beta"] = topServeGroupProbeOutput("/Users/me/.local/bin/edc", "0.114.2", "/Users/me/.config/edc")
	fake.serve["beta"] = []string{topGroupStateOK}
	fake.probe["gamma"] = remoteCapture{Stdout: "path=\nconfig=/home/g/.config/edc\n"}
	fake.probe["delta"] = topServeGroupProbeOutput("/usr/local/bin/edc", "0.100.0", "/root/.config/edc")
	host, stdout, _ := (&topServeFakeHost{}).host(t, "darwin")
	host.remote = fake.remote()
	_, args := topServeGroupSetup(t, topServeGroupInventory)

	code := runTopServeInstall(append(args, "-n"), host)

	// gamma에는 edc가 없고 delta의 edc는 install을 모르므로 실제 실행도 실패한다.
	if code != 1 {
		t.Fatalf("code = %d, want 1\n%s", code, stdout)
	}
	if len(fake.uploads) != 0 {
		t.Fatalf("dry run uploaded: %v", fake.uploads)
	}
	for target, commands := range fake.commands {
		for _, command := range commands {
			if !strings.HasPrefix(command, "sh -c ") {
				t.Fatalf("dry run ran %q on %s", command, target)
			}
		}
	}
	for _, want := range []string{"/root/.local/bin/edc 0.114.2", "0.100.0"} {
		if !strings.Contains(stdout.String(), want) {
			t.Fatalf("plan misses %q:\n%s", want, stdout)
		}
	}
}

func TestTopServeGroupProbeDecidesTheAction(t *testing.T) {
	fake := newTopServeGroupFake()
	fake.probe["root@alpha"] = topServeGroupProbeOutput("/root/.local/bin/edc", "0.114.2", "/root/.config/edc")
	fake.probe["beta"] = topServeGroupProbeOutput("/b/edc", "0.114.2", "/b/.config/edc")
	fake.serve["beta"] = []string{topGroupStateOK}
	fake.probe["gamma"] = topServeGroupProbeOutput("/g/edc", "0.114.2", "/g/.config/edc")
	fake.serve["gamma"] = []string{topGroupStateAuth}
	fake.probe["delta"] = remoteCapture{ExitCode: 255, Stderr: "ssh: connect to host delta port 22: Connection refused\n", Err: errors.New("exit status 255")}
	hosts := []remoteHost{{Name: "alpha", Target: "root@alpha"}, {Name: "beta"}, {Name: "gamma"}, {Name: "delta"}}

	rows := topServeGroupProbe(context.Background(), fake.remote(), hosts, 2, "token", 9797, false)

	want := []string{topServeGroupActionInstall, topServeGroupActionSkip, topServeGroupActionInstall, topServeGroupActionBlocked}
	for index, row := range rows {
		if row.action != want[index] {
			t.Fatalf("%s action = %q, want %q", row.host.Name, row.action, want[index])
		}
	}
	if rows[2].detail == "" || !strings.Contains(rows[3].detail, "Connection refused") {
		t.Fatalf("details = %q, %q", rows[2].detail, rows[3].detail)
	}
	// 호스트를 고르면 이미 답하는 serve도 다시 설치한다.
	fake.serve["beta"] = []string{topGroupStateOK}
	rows = topServeGroupProbe(context.Background(), fake.remote(), hosts[1:2], 1, "token", 9797, true)
	if rows[0].action != topServeGroupActionInstall {
		t.Fatalf("reinstall action = %q", rows[0].action)
	}
}

func TestTopServeGroupProbeAllowsADevelopmentBuild(t *testing.T) {
	var row topServeGroupRow
	row.readProbe(remoteCapture{Stdout: "path=/x/edc\nversion=edc dev (schema 1.0)\nconfig=/x/.config/edc\n"})
	if row.action == topServeGroupActionBlocked {
		t.Fatalf("dev build blocked: %s", row.detail)
	}
	row = topServeGroupRow{}
	row.readProbe(remoteCapture{Stdout: "path=/x/edc\nversion=edc 0.114.2 (schema 1.0)\nconfig=.config/edc\n"})
	if row.action != topServeGroupActionBlocked {
		t.Fatal("relative config directory was not blocked")
	}
}

func TestTopServeInstallGroupUploadsInstallsAndVerifies(t *testing.T) {
	fake := newTopServeGroupFake()
	fake.probe["root@alpha"] = topServeGroupProbeOutput("/root/.local/bin/edc", "0.114.2", "/root/.config/edc")
	fake.serve["alpha"] = []string{topGroupStateDown, topGroupStateNotUp, topGroupStateOK}
	fake.probe["beta"] = topServeGroupProbeOutput("/b/edc", "0.114.2", "/b/.config/edc")
	fake.serve["beta"] = []string{topGroupStateOK}
	host, stdout, _ := (&topServeFakeHost{}).host(t, "darwin")
	host.remote = fake.remote()
	tokenPath, args := topServeGroupSetup(t, "hosts:\n  - name: alpha\n    target: root@alpha\n  - name: beta\ngroups:\n  lab: [alpha, beta]\n")

	code := runTopServeInstall(append(args, "--yes", "--retain", "3d"), host)

	if code != 0 {
		t.Fatalf("code = %d\n%s", code, stdout)
	}
	if got := fake.uploads["root@alpha"]; len(got) != 1 || got[0] != tokenPath+" -> /root/.config/edc/top-serve.token.upload 0600" {
		t.Fatalf("uploads = %v", got)
	}
	commands := fake.commands["root@alpha"]
	if len(commands) != 3 || commands[1] != "(umask 077 && mkdir -p '/root/.config/edc')" ||
		!strings.Contains(commands[2], "mv -f '/root/.config/edc/top-serve.token.upload' '/root/.config/edc/top-serve.token'") {
		t.Fatalf("commands = %q", commands)
	}
	want := "'/root/.local/bin/edc' top serve install --yes --token-file '/root/.config/edc/top-serve.token' --retain '3d'"
	if !strings.Contains(commands[2], want) {
		t.Fatalf("install = %q, want %q", commands[2], want)
	}
	// --retain을 주면 다시 설치하려는 뜻이므로 이미 답하는 beta에도 설치한다.
	if len(fake.uploads["beta"]) != 1 {
		t.Fatalf("beta uploads = %v", fake.uploads["beta"])
	}
}

func TestTopServeInstallGroupSkipsRunningServe(t *testing.T) {
	fake := newTopServeGroupFake()
	fake.probe["beta"] = topServeGroupProbeOutput("/b/edc", "0.114.2", "/b/.config/edc")
	fake.serve["beta"] = []string{topGroupStateOK}
	host, stdout, _ := (&topServeFakeHost{answer: true}).host(t, "darwin")
	host.remote = fake.remote()
	_, args := topServeGroupSetup(t, "hosts:\n  - name: beta\ngroups:\n  lab: [beta]\n")

	if code := runTopServeInstall(args, host); code != 0 {
		t.Fatalf("code = %d\n%s", code, stdout)
	}
	if len(fake.uploads) != 0 {
		t.Fatalf("uploads = %v", fake.uploads)
	}
}

func TestTopServeInstallGroupReportsAFailedInstall(t *testing.T) {
	fake := newTopServeGroupFake()
	fake.probe["root@alpha"] = topServeGroupProbeOutput("/root/.local/bin/edc", "0.114.2", "/root/.config/edc")
	fake.install["root@alpha"] = remoteCapture{ExitCode: 3, Stderr: "warning\ninstalling the Linux service needs root\n", Err: errors.New("exit status 3")}
	host, stdout, _ := (&topServeFakeHost{}).host(t, "darwin")
	host.remote = fake.remote()
	_, args := topServeGroupSetup(t, "hosts:\n  - name: alpha\n    target: root@alpha\ngroups:\n  lab: [alpha]\n")

	if code := runTopServeInstall(append(args, "--yes"), host); code != 1 {
		t.Fatalf("code = %d\n%s", code, stdout)
	}
	if !strings.Contains(stdout.String(), "installing the Linux service needs root") {
		t.Fatalf("result misses the cause:\n%s", stdout)
	}
}

func TestTopServeInstallGroupCancelChangesNothing(t *testing.T) {
	fake := newTopServeGroupFake()
	fake.probe["root@alpha"] = topServeGroupProbeOutput("/root/.local/bin/edc", "0.114.2", "/root/.config/edc")
	fakeHost := &topServeFakeHost{answer: false}
	host, _, _ := fakeHost.host(t, "darwin")
	host.remote = fake.remote()
	_, args := topServeGroupSetup(t, "hosts:\n  - name: alpha\n    target: root@alpha\ngroups:\n  lab: [alpha]\n")

	if code := runTopServeInstall(args, host); code != 4 {
		t.Fatalf("code = %d, want 4", code)
	}
	if fakeHost.asked != 1 || len(fake.uploads) != 0 {
		t.Fatalf("asked = %d, uploads = %v", fakeHost.asked, fake.uploads)
	}
}

func TestTopServeInstallGroupRejectsOptions(t *testing.T) {
	cases := map[string][]string{
		"tls":          {"--tls-cert", "/c", "--tls-key", "/k"},
		"write":        {"-w", "/var/db"},
		"name":         {"--name", "web"},
		"unknown host": {"--host", "omega"},
	}
	for name, extra := range cases {
		t.Run(name, func(t *testing.T) {
			fake := newTopServeGroupFake()
			host, _, _ := (&topServeFakeHost{}).host(t, "darwin")
			host.remote = fake.remote()
			_, args := topServeGroupSetup(t, topServeGroupInventory)
			if code := runTopServeInstall(append(args, extra...), host); code != 2 {
				t.Fatalf("code = %d, want 2", code)
			}
			if len(fake.commands) != 0 {
				t.Fatalf("reached hosts: %v", fake.commands)
			}
		})
	}
}

func TestTopServeInstallHostNeedsGroup(t *testing.T) {
	host, _, _ := (&topServeFakeHost{}).host(t, "darwin")
	for _, args := range [][]string{{"--host", "alpha"}, {"--inventory", "/x.yaml"}} {
		if code := runTopServeInstall(args, host); code != 2 {
			t.Fatalf("%v code = %d, want 2", args, code)
		}
	}
}

func TestTopServeInstallGroupNameWithOneHost(t *testing.T) {
	fake := newTopServeGroupFake()
	fake.probe["root@alpha"] = topServeGroupProbeOutput("/root/.local/bin/edc", "0.114.2", "/root/.config/edc")
	fake.serve["alpha"] = []string{topGroupStateDown, topGroupStateOK}
	host, stdout, _ := (&topServeFakeHost{}).host(t, "darwin")
	host.remote = fake.remote()
	_, args := topServeGroupSetup(t, topServeGroupInventory)

	if code := runTopServeInstall(append(args, "--host", "alpha", "--name", "web 1", "--yes"), host); code != 0 {
		t.Fatalf("code = %d\n%s", code, stdout)
	}
	commands := fake.commands["root@alpha"]
	if !strings.Contains(commands[len(commands)-1], " --name 'web 1';") {
		t.Fatalf("install = %q", commands[len(commands)-1])
	}
}

func TestTopServeGroupProbeKeepsAServeThatAnswersDifferently(t *testing.T) {
	fake := newTopServeGroupFake()
	fake.probe["beta"] = topServeGroupProbeOutput("/b/edc", "0.114.2", "/b/.config/edc")
	hosts := []remoteHost{{Name: "beta"}}
	for _, state := range []string{topGroupStateInvalid, topGroupStateSchema} {
		fake.serve["beta"] = []string{state}
		if rows := topServeGroupProbe(context.Background(), fake.remote(), hosts, 1, "token", 9797, false); rows[0].action != topServeGroupActionBlocked {
			t.Fatalf("%s action = %q, want blocked", state, rows[0].action)
		}
		fake.serve["beta"] = []string{state}
		if rows := topServeGroupProbe(context.Background(), fake.remote(), hosts, 1, "token", 9797, true); rows[0].action != topServeGroupActionInstall {
			t.Fatalf("%s with reinstall action = %q, want install", state, rows[0].action)
		}
	}
}

func TestTopServeInstallGroupSeparatesAnUnverifiedInstall(t *testing.T) {
	fake := newTopServeGroupFake()
	fake.probe["root@alpha"] = topServeGroupProbeOutput("/root/.local/bin/edc", "0.114.2", "/root/.config/edc")
	host, stdout, _ := (&topServeFakeHost{}).host(t, "darwin")
	host.remote = fake.remote()
	_, args := topServeGroupSetup(t, "hosts:\n  - name: alpha\n    target: root@alpha\ngroups:\n  lab: [alpha]\n")

	if code := runTopServeInstall(append(args, "--yes"), host); code != 1 {
		t.Fatalf("code = %d, want 1\n%s", code, stdout)
	}
	if !strings.Contains(stdout.String(), T("topserve.install.group.detail.unverified", topGroupStateDown)) {
		t.Fatalf("result does not separate the unverified install:\n%s", stdout)
	}
}

func TestTopServeGroupFlagsStayOnInstall(t *testing.T) {
	host, _, _ := (&topServeFakeHost{}).host(t, "darwin")
	if code := runTopServeUninstall([]string{"--group", "lab"}, host); code != 2 {
		t.Fatalf("uninstall --group code = %d, want 2", code)
	}
}

func TestTopServeInstallGroupReportsAFailedPreparation(t *testing.T) {
	for name, setup := range map[string]func(fake *topServeGroupFake){
		"mkdir": func(fake *topServeGroupFake) {
			fake.mkdirErr["root@alpha"] = remoteCapture{ExitCode: 1, Stderr: "mkdir: Permission denied\n", Err: errors.New("exit status 1")}
		},
		"upload": func(fake *topServeGroupFake) {
			fake.uploadErr["root@alpha"] = remoteCommandResult{ExitCode: 1, Output: "scp: Permission denied\n", Err: errors.New("exit status 1")}
		},
	} {
		t.Run(name, func(t *testing.T) {
			fake := newTopServeGroupFake()
			fake.probe["root@alpha"] = topServeGroupProbeOutput("/root/.local/bin/edc", "0.114.2", "/root/.config/edc")
			setup(fake)
			host, stdout, _ := (&topServeFakeHost{}).host(t, "darwin")
			host.remote = fake.remote()
			_, args := topServeGroupSetup(t, "hosts:\n  - name: alpha\n    target: root@alpha\ngroups:\n  lab: [alpha]\n")

			if code := runTopServeInstall(append(args, "--yes"), host); code != 1 {
				t.Fatalf("code = %d, want 1\n%s", code, stdout)
			}
			if !strings.Contains(stdout.String(), "Permission denied") {
				t.Fatalf("result misses the cause:\n%s", stdout)
			}
			for _, command := range fake.commands["root@alpha"] {
				if strings.Contains(command, " top serve install ") {
					t.Fatalf("install ran after a failed %s", name)
				}
			}
		})
	}
}

func TestTopServeInstallGroupChecksTheListenPort(t *testing.T) {
	fake := newTopServeGroupFake()
	fake.probe["root@alpha"] = topServeGroupProbeOutput("/root/.local/bin/edc", "0.114.2", "/root/.config/edc")
	fake.serve["alpha"] = []string{topGroupStateDown, topGroupStateOK}
	host, stdout, _ := (&topServeFakeHost{}).host(t, "darwin")
	host.remote = fake.remote()
	_, args := topServeGroupSetup(t, "hosts:\n  - name: alpha\n    target: root@alpha\ngroups:\n  lab: [alpha]\n")

	if code := runTopServeInstall(append(args, "--listen", ":9898", "--yes"), host); code != 0 {
		t.Fatalf("code = %d\n%s", code, stdout)
	}
	for _, port := range fake.ports {
		if port != 9898 {
			t.Fatalf("ports = %v, want 9898 only", fake.ports)
		}
	}
	commands := fake.commands["root@alpha"]
	if !strings.Contains(commands[len(commands)-1], " --listen ':9898'") {
		t.Fatalf("install = %q", commands[len(commands)-1])
	}
}

func TestTopServeInstallGroupSelectsARepeatedHostOnce(t *testing.T) {
	fake := newTopServeGroupFake()
	fake.probe["root@alpha"] = topServeGroupProbeOutput("/root/.local/bin/edc", "0.114.2", "/root/.config/edc")
	fake.serve["alpha"] = []string{topGroupStateOK}
	host, stdout, _ := (&topServeFakeHost{}).host(t, "darwin")
	host.remote = fake.remote()
	_, args := topServeGroupSetup(t, topServeGroupInventory)

	if code := runTopServeInstall(append(args, "--host", "alpha, alpha", "--yes"), host); code != 0 {
		t.Fatalf("code = %d\n%s", code, stdout)
	}
	if got := fake.uploads["root@alpha"]; len(got) != 1 {
		t.Fatalf("uploads = %v, want one", got)
	}
}

// 설치 명령을 실제 sh로 돌려, install이 실패하면 token이 이전 상태로 돌아오고 성공하면 새 token이 남는지 본다.
func TestTopServeGroupInstallCommandRestoresTheToken(t *testing.T) {
	for _, test := range []struct {
		name     string
		edc      string
		existing bool
		want     string
	}{
		{"failed install keeps the old token", "false", true, "old"},
		{"failed install removes a token that was not there", "false", false, ""},
		{"install keeps the new token", "true", true, "new"},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			row := &topServeGroupRow{edcPath: "/usr/bin/env", configDir: directory}
			temporary := row.tokenPath() + ".upload"
			if err := os.WriteFile(temporary, []byte("new"), 0o600); err != nil {
				t.Fatal(err)
			}
			if test.existing {
				if err := os.WriteFile(row.tokenPath(), []byte("old"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			// /usr/bin/env는 뒤의 인자를 명령으로 실행하므로, edc 대신 true나 false가 install의 종료 코드를 정한다.
			command := strings.Replace(topServeGroupInstallCommand(row, temporary, ""), "'/usr/bin/env' top serve install", "'/usr/bin/env' "+test.edc+" top serve install", 1)
			_ = exec.Command("sh", "-c", command).Run()
			data, err := os.ReadFile(row.tokenPath())
			if test.want == "" {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("token = %q, %v, want none", data, err)
				}
			} else if string(data) != test.want {
				t.Fatalf("token = %q, want %q", data, test.want)
			}
			if _, err := os.Stat(row.tokenPath() + ".previous"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the backup stayed: %v", err)
			}
		})
	}
}

// inventory의 두 이름이 같은 머신을 가리키면 같은 설정 디렉터리에 동시에 설치하게 된다. 두 번째 이름은 건너뛴다.
func TestTopServeInstallGroupInstallsOneMachineOnce(t *testing.T) {
	fake := newTopServeGroupFake()
	same := topServeGroupProbeOutput("/root/.local/bin/edc", "0.114.2", "/root/.config/edc")
	same.Stdout += "machine=4c4c4544-0042\n"
	fake.probe["root@alpha"] = same
	fake.probe["beta"] = same
	other := topServeGroupProbeOutput("/root/.local/bin/edc", "0.114.2", "/root/.config/edc")
	other.Stdout += "machine=9f1e-other\n"
	fake.probe["gamma"] = other
	// 머신을 알 수 없으면 같은 머신이라고 보지 않는다.
	fake.probe["delta"] = topServeGroupProbeOutput("/root/.local/bin/edc", "0.114.2", "/root/.config/edc")
	fake.serve["alpha"] = []string{topGroupStateDown, topGroupStateOK}
	fake.serve["gamma"] = []string{topGroupStateDown, topGroupStateOK}
	fake.serve["delta"] = []string{topGroupStateDown, topGroupStateOK}
	host, stdout, _ := (&topServeFakeHost{}).host(t, "darwin")
	host.remote = fake.remote()
	_, args := topServeGroupSetup(t, topServeGroupInventory)

	if code := runTopServeInstall(append(args, "--yes"), host); code != 0 {
		t.Fatalf("code = %d\n%s", code, stdout)
	}
	if len(fake.uploads["root@alpha"]) != 1 || len(fake.uploads["beta"]) != 0 || len(fake.uploads["gamma"]) != 1 || len(fake.uploads["delta"]) != 1 {
		t.Fatalf("uploads = %v", fake.uploads)
	}
	if !strings.Contains(stdout.String(), T("topserve.install.group.detail.same_machine", "alpha")) {
		t.Fatalf("output does not name the first host:\n%s", stdout)
	}
}
