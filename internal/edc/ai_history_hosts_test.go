package edc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const aiHistoryGroupSessionJSON = `{"schema_version":1,"status":"ok","tool":{"name":"edc","version":"0.60.0"},"session":{"id":"abcdef12-0000","tool":"claude","project":"alpha","cwd":"/work/alpha","file":"/home/u/.claude/projects/x/abcdef12-0000.jsonl","started":"2026-12-01T01:00:00Z","last":"2026-12-01T02:00:00Z","size_bytes":2048,"lines":40},"summary":{},"findings":[FINDINGS]}`

func aiHistoryGroupSession(level string) string {
	finding := `{"kind":"parallel","level":"` + level + `","text":"serial tool steps","evidence":[],"next":[]}`
	return strings.Replace(aiHistoryGroupSessionJSON, "FINDINGS", finding, 1)
}

const aiHistoryGroupAbsentJSON = `{"schema_version":1,"status":"error","tool":{"name":"edc","version":"0.60.0"},"error":{"code":"unknown_session","text":"No session record has an ID that starts with \"abcdef12\".","cause":"","next":[]}}`

func aiHistoryGroupInventory(t *testing.T, names ...string) string {
	t.Helper()
	var text strings.Builder
	text.WriteString("hosts:\n")
	for _, name := range names {
		text.WriteString("  - name: " + name + "\n")
	}
	text.WriteString("groups:\n  all: [" + strings.Join(names, ", ") + "]\n")
	path := filepath.Join(t.TempDir(), "inventory.yaml")
	if err := os.WriteFile(path, []byte(text.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

type aiHistoryGroupFake struct {
	mu       sync.Mutex
	commands map[string][]string
	reply    func(target, command string) remoteCapture
}

func (fake *aiHistoryGroupFake) install(t *testing.T) {
	t.Helper()
	previous := aiHistoryRemote
	aiHistoryRemote = func(ctx context.Context, target, command string, timeout time.Duration) remoteCapture {
		fake.mu.Lock()
		if fake.commands == nil {
			fake.commands = map[string][]string{}
		}
		fake.commands[target] = append(fake.commands[target], command)
		fake.mu.Unlock()
		return fake.reply(target, command)
	}
	t.Cleanup(func() { aiHistoryRemote = previous })
}

func runAIHistoryGroup(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = runAIHistoryWithIO(args, &out, &errOut, t.TempDir(), t.TempDir(), aiHistoryListNow, "v1")
	return code, out.String(), errOut.String()
}

func aiHistoryGroupFailure(exit int, stderr string) remoteCapture {
	return remoteCapture{Stderr: stderr, ExitCode: exit, Err: errors.New("exit"), Duration: 5 * time.Millisecond}
}

func TestAIHistoryGroupReportsEveryHostState(t *testing.T) {
	names := []string{"h-ok", "h-absent", "h-old", "h-missing", "h-down", "h-slow", "h-big", "h-broken"}
	inventory := aiHistoryGroupInventory(t, names...)
	fake := &aiHistoryGroupFake{reply: func(target, command string) remoteCapture {
		switch target {
		case "h-ok":
			return remoteCapture{Stdout: aiHistoryGroupSession("ok") + "\n"}
		case "h-absent":
			return remoteCapture{Stdout: aiHistoryGroupAbsentJSON, ExitCode: 2, Err: errors.New("exit")}
		case "h-old":
			if command == "edc version" {
				return remoteCapture{Stdout: "edc 0.50.0 (schema 1.0)\n"}
			}
			return aiHistoryGroupFailure(2, "사용법: edc ai [--poll 60s]")
		case "h-missing":
			return aiHistoryGroupFailure(127, "sh: edc: command not found")
		case "h-down":
			return aiHistoryGroupFailure(255, "ssh: Could not resolve hostname h-down\nsecond line")
		case "h-slow":
			return remoteCapture{TimedOut: true, ExitCode: -1, Err: errors.New("timeout")}
		case "h-big":
			return remoteCapture{Stdout: aiHistoryGroupSession("ok"), Truncated: true}
		}
		return aiHistoryGroupFailure(1, "panic: boom\ngoroutine 1")
	}}
	fake.install(t)

	code, stdout, stderr := runAIHistoryGroup(t, "abcdef12", "--group", "all", "--inventory", inventory, "--json", "-")
	if code != 0 {
		t.Fatalf("exit %d, want 0 (one host returned a report)\n%s", code, stderr)
	}
	var report struct {
		Status    string `json:"status"`
		Group     string `json:"group"`
		Inventory string `json:"inventory"`
		Hosts     []struct {
			Host       string          `json:"host"`
			Target     string          `json:"target"`
			Status     string          `json:"status"`
			EdcVersion string          `json:"edc_version"`
			Detail     string          `json:"detail"`
			DurationMS int64           `json:"duration_ms"`
			Report     json.RawMessage `json:"report"`
		} `json:"hosts"`
	}
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, stdout)
	}
	if report.Status != "partial" || report.Group != "all" || report.Inventory != inventory || len(report.Hosts) != len(names) {
		t.Fatalf("report header = %+v", report)
	}
	want := map[string]string{"h-ok": "ok", "h-absent": "absent", "h-old": "unsupported", "h-missing": "missing", "h-down": "unreachable", "h-slow": "timeout", "h-big": "truncated", "h-broken": "failed"}
	for index, host := range report.Hosts {
		if host.Host != names[index] || host.Status != want[host.Host] {
			t.Errorf("host %d = %s %s, want %s %s", index, host.Host, host.Status, names[index], want[host.Host])
		}
		if (host.Status == "ok") != (len(host.Report) > 0) {
			t.Errorf("%s: report present = %v for status %s", host.Host, len(host.Report) > 0, host.Status)
		}
		if host.Status == "ok" && host.DurationMS != 0 {
			t.Errorf("ok host duration = %d, want the fake's 0", host.DurationMS)
		}
		switch host.Host {
		case "h-old":
			if host.EdcVersion != "0.50.0" {
				t.Errorf("h-old edc_version = %q", host.EdcVersion)
			}
		case "h-down":
			if host.Detail != "ssh: Could not resolve hostname h-down" {
				t.Errorf("h-down detail = %q", host.Detail)
			}
		case "h-broken":
			if host.Detail != "panic: boom" {
				t.Errorf("h-broken detail = %q", host.Detail)
			}
		case "h-big":
			if len(host.Report) != 0 {
				t.Error("a truncated output was parsed")
			}
		}
	}
	if count := len(fake.commands["h-old"]); count != 2 {
		t.Errorf("h-old ran %d commands, want the history call and one edc version", count)
	}
	if count := len(fake.commands["h-ok"]); count != 1 {
		t.Errorf("h-ok ran %d commands, want 1", count)
	}
}

func TestAIHistoryGroupQuotesTheRemoteCommand(t *testing.T) {
	inventory := aiHistoryGroupInventory(t, "alpha")
	fake := &aiHistoryGroupFake{reply: func(target, command string) remoteCapture {
		return remoteCapture{Stdout: aiHistoryGroupSession("ok")}
	}}
	fake.install(t)
	project := "my 'proj; rm -rf x"
	code, _, stderr := runAIHistoryGroup(t, "abcdef12", "--project", project, "--check", "all", "--since", "3d", "--partial", "--group", "all", "--inventory", inventory, "--json", "-")
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, stderr)
	}
	commands := fake.commands["alpha"]
	if len(commands) != 1 {
		t.Fatalf("commands = %q", commands)
	}
	words := []string{"edc", "ai", "history", "abcdef12", "--check=all", "--partial=true", "--project=" + project, "--since=3d", "--json", "-"}
	for index, word := range words {
		words[index] = quoteLocalShellWord(word)
	}
	if want := strings.Join(words, " "); commands[0] != want {
		t.Errorf("remote command = %s\nwant            %s", commands[0], want)
	}
	if strings.Contains(commands[0], "--group") || strings.Contains(commands[0], "--inventory") || strings.Contains(commands[0], project) {
		t.Errorf("remote command leaks an unquoted or local-only word: %s", commands[0])
	}
}

func TestAIHistoryGroupExitCodes(t *testing.T) {
	inventory := aiHistoryGroupInventory(t, "alpha", "beta")
	cases := []struct {
		name  string
		args  []string
		reply func(target, command string) remoteCapture
		want  int
	}{
		{"every host reports without a fail finding", nil, func(target, command string) remoteCapture {
			return remoteCapture{Stdout: aiHistoryGroupSession("warn")}
		}, 0},
		{"a report has a fail finding", nil, func(target, command string) remoteCapture {
			if target == "beta" {
				return remoteCapture{Stdout: aiHistoryGroupSession("fail"), ExitCode: 1, Err: errors.New("exit")}
			}
			return aiHistoryGroupFailure(255, "ssh failed")
		}, 1},
		{"no host returned a report", nil, func(target, command string) remoteCapture {
			return aiHistoryGroupFailure(255, "ssh failed")
		}, 2},
		{"a named session is absent on every host", []string{"abcdef12"}, func(target, command string) remoteCapture {
			return remoteCapture{Stdout: aiHistoryGroupAbsentJSON, ExitCode: 2, Err: errors.New("exit")}
		}, 2},
		{"a named session is absent on one host", []string{"abcdef12"}, func(target, command string) remoteCapture {
			if target == "alpha" {
				return remoteCapture{Stdout: aiHistoryGroupAbsentJSON, ExitCode: 2, Err: errors.New("exit")}
			}
			return remoteCapture{Stdout: aiHistoryGroupSession("ok")}
		}, 0},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			(&aiHistoryGroupFake{reply: test.reply}).install(t)
			args := append(append([]string{}, test.args...), "--group", "all", "--inventory", inventory, "--json", "-")
			if code, stdout, stderr := runAIHistoryGroup(t, args...); code != test.want {
				t.Errorf("exit %d, want %d\n%s\n%s", code, test.want, stdout, stderr)
			}
		})
	}
}

func TestAIHistoryGroupTextPrintsOneBlockPerHost(t *testing.T) {
	inventory := aiHistoryGroupInventory(t, "alpha", "beta", "gamma")
	(&aiHistoryGroupFake{reply: func(target, command string) remoteCapture {
		switch target {
		case "alpha":
			return remoteCapture{Stdout: aiHistoryGroupSession("warn")}
		case "beta":
			return aiHistoryGroupFailure(255, "ssh: connect refused")
		}
		return aiHistoryGroupFailure(127, "")
	}}).install(t)
	code, stdout, stderr := runAIHistoryGroup(t, "abcdef12", "--group", "all", "--inventory", inventory)
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, stderr)
	}
	for _, want := range []string{"alpha", "SESSION", "abcdef12", "serial tool steps", "beta", "✗  SSH failed  ssh: connect refused", "gamma", "✗  edc not found"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("text output lacks %q:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, "ACTIVITY") {
		t.Errorf("a remote session view drew an activity chart without a record:\n%s", stdout)
	}
}

func TestAIHistoryGroupRejectsBadInventoryUse(t *testing.T) {
	inventory := aiHistoryGroupInventory(t, "alpha")
	(&aiHistoryGroupFake{reply: func(target, command string) remoteCapture {
		t.Errorf("remote ran %q on %s for a command that must fail first", command, target)
		return remoteCapture{}
	}}).install(t)
	for _, args := range [][]string{
		{"--inventory", inventory},
		{"--group", "all", "--inventory", filepath.Join(t.TempDir(), "missing.yaml")},
		{"--group", "nobody", "--inventory", inventory},
		{"--group", "all", "--inventory", inventory, "--since", "soon"},
	} {
		if code, _, stderr := runAIHistoryGroup(t, args...); code != 2 || stderr == "" {
			t.Errorf("%q: exit %d stderr %q, want 2 with a message", args, code, stderr)
		}
	}
	var out bytes.Buffer
	if code := runAIHistoryWithIO([]string{"--host", "alpha"}, &out, &out, t.TempDir(), t.TempDir(), aiHistoryListNow, "v1"); code != 2 {
		t.Errorf("--host exit %d, want 2 because the flag does not exist", code)
	}
}
