package edc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type aiHistoryCommandResult struct {
	code   int
	stdout string
	stderr string
}

func runAIHistoryCommand(t *testing.T, tree aiHistoryListTree, args ...string) aiHistoryCommandResult {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := runAIHistoryWithIO(args, &stdout, &stderr, tree.claude, tree.codex, aiHistoryListNow, "v1")
	return aiHistoryCommandResult{code, stdout.String(), stderr.String()}
}

func (result aiHistoryCommandResult) object(t *testing.T) map[string]any {
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal([]byte(result.stdout), &object); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, result.stdout)
	}
	return object
}

func aiHistoryCommandFailLines(id string) []string {
	lines := aiHistoryListClaudeLines(id, "/work/alpha", "cli", 2, 0)
	for index := range 3 {
		lines = append(lines,
			fmt.Sprintf(`{"type":"assistant","timestamp":"2026-12-01T02:%02d:00Z","message":{"id":"f%d","content":[{"type":"tool_use","id":"ft%d","name":"Bash","input":{"command":"x"}}]}}`, index*2, index, index),
			fmt.Sprintf(`{"type":"user","timestamp":"2026-12-01T02:%02d:30Z","message":{"content":[{"type":"tool_result","tool_use_id":"ft%d","is_error":true,"content":"boom %d"}]}}`, index*2, index, index+10))
	}
	return lines
}

func aiHistoryCommandTree(t *testing.T) aiHistoryListTree {
	t.Helper()
	tree := aiHistoryListSeed(t)
	tree.claudeFile(t, "-work-alpha", "ffaa1111-failing", 30*time.Minute, aiHistoryCommandFailLines("ffaa1111-failing")...)
	return tree
}

func TestAIHistoryCommandListJSON(t *testing.T) {
	tree := aiHistoryListSeed(t)
	result := runAIHistoryCommand(t, tree, "--json", "-")
	if result.code != 0 {
		t.Fatalf("exit %d, stderr %q", result.code, result.stderr)
	}
	object := result.object(t)
	summary := object["summary"].(map[string]any)
	hidden := object["hidden"].(map[string]any)
	tool := object["tool"].(map[string]any)
	if object["schema_version"] != 1.0 || object["status"] != "ok" || tool["name"] != "edc" || tool["version"] != "v1" {
		t.Fatalf("header %v", object)
	}
	if summary["sessions"] != 3.0 || summary["claude"] != 2.0 || summary["codex"] != 1.0 || hidden["automated"] != 2.0 || hidden["probe"] != 1.0 {
		t.Fatalf("summary %v hidden %v", summary, hidden)
	}
	if findings, ok := object["findings"].([]any); !ok || len(findings) != 0 {
		t.Fatalf("findings %v, want an empty array", object["findings"])
	}
	rows := object["sessions"].([]any)
	if len(rows) != 3 || rows[0].(map[string]any)["id"] != "bbbbbbbb-2222" || rows[0].(map[string]any)["wait_ms"] == nil {
		t.Fatalf("sessions %v", rows)
	}
	if _, ok := object["since"].(string); !ok {
		t.Fatalf("since %v", object["since"])
	}
}

func TestAIHistoryCommandListFilters(t *testing.T) {
	tree := aiHistoryListSeed(t)
	result := runAIHistoryCommand(t, tree, "--tool", "codex", "--all", "--json", "-")
	summary := result.object(t)["summary"].(map[string]any)
	if result.code != 0 || summary["sessions"] != 2.0 || summary["claude"] != 0.0 {
		t.Fatalf("exit %d summary %v", result.code, summary)
	}
	result = runAIHistoryCommand(t, tree, "--since", "30m", "--json", "-")
	if got := result.object(t)["summary"].(map[string]any)["sessions"]; got != 0.0 {
		t.Fatalf("sessions in the last 30m = %v, want 0", got)
	}
	result = runAIHistoryCommand(t, tree, "--project", "beta")
	if result.code != 0 || !strings.Contains(result.stdout, "bbbbbbbb  claude  beta") {
		t.Fatalf("plain list %q", result.stdout)
	}
}

func TestAIHistoryCommandSessionJSON(t *testing.T) {
	tree := aiHistoryCommandTree(t)
	result := runAIHistoryCommand(t, tree, "bbbbbbbb", "--json", "-")
	if result.code != 0 {
		t.Fatalf("exit %d, stderr %q", result.code, result.stderr)
	}
	object := result.object(t)
	session := object["session"].(map[string]any)
	summary := object["summary"].(map[string]any)
	findings := object["findings"].([]any)
	if session["id"] != "bbbbbbbb-2222" || session["tool"] != "claude" || session["project"] != "beta" || session["cwd"] != "/work/beta" || session["lines"] != 8.0 {
		t.Fatalf("session %v", session)
	}
	if summary["turns"] != 2.0 || summary["tool_calls"] != 6.0 || len(findings) != 4 {
		t.Fatalf("summary %v findings %d", summary, len(findings))
	}
	if _, ok := object["steps"]; ok {
		t.Fatalf("steps appear without --check: %v", object["steps"])
	}
	if _, ok := object["turn"]; ok {
		t.Fatal("turn appears without --turn")
	}
}

func TestAIHistoryCommandCheckKinds(t *testing.T) {
	tree := aiHistoryCommandTree(t)
	for _, kind := range []string{"parallel", "waits", "failures", "events"} {
		result := runAIHistoryCommand(t, tree, "bbbbbbbb", "--check", kind, "--json", "-")
		object := result.object(t)
		findings := object["findings"].([]any)
		if result.code != 0 || len(findings) != 1 || findings[0].(map[string]any)["kind"] != kind {
			t.Fatalf("%s: exit %d findings %v", kind, result.code, findings)
		}
		steps := object["steps"].([]any)
		if len(steps) != 6 {
			t.Fatalf("%s: steps %v, want the 6 tool steps", kind, steps)
		}
		first := steps[0].(map[string]any)
		for _, key := range []string{"line", "turn", "step", "calls", "tools", "wait_ms"} {
			if _, ok := first[key]; !ok {
				t.Fatalf("%s: step %v lacks %s", kind, first, key)
			}
		}
	}
	result := runAIHistoryCommand(t, tree, "bbbbbbbb", "--check", "all", "--json", "-")
	if got := len(result.object(t)["findings"].([]any)); got != 4 {
		t.Fatalf("--check all findings %d, want 4", got)
	}
}

func TestAIHistoryCommandTurn(t *testing.T) {
	tree := aiHistoryCommandTree(t)
	result := runAIHistoryCommand(t, tree, "ffaa1111", "--turn", "2", "--json", "-")
	if result.code != 1 {
		t.Fatalf("exit %d, want 1 for a failing session, stderr %q", result.code, result.stderr)
	}
	turn := result.object(t)["turn"].(map[string]any)
	if turn["index"] != 2.0 || turn["prompt"] != "prompt 1" || turn["line"] == nil || turn["at"] == nil {
		t.Fatalf("turn %v", turn)
	}
	steps := turn["steps"].([]any)
	if len(steps) != 3 {
		t.Fatalf("steps %v, want 3", steps)
	}
	call := steps[0].(map[string]any)["calls"].([]any)[0].(map[string]any)
	if call["tool"] != "Bash" || call["failed"] != true || call["error"] != "boom 10" || call["wait_ms"] != 30000.0 {
		t.Fatalf("call %v", call)
	}
	for _, turnNumber := range []string{"0", "3", "-1"} {
		bad := runAIHistoryCommand(t, tree, "ffaa1111", "--turn", turnNumber)
		if bad.code != 2 || !strings.Contains(bad.stderr, "--turn must be a number from 1 to 2") {
			t.Fatalf("--turn %s: exit %d stderr %q", turnNumber, bad.code, bad.stderr)
		}
	}
}

func TestAIHistoryCommandExitCodes(t *testing.T) {
	tree := aiHistoryCommandTree(t)
	ok := runAIHistoryCommand(t, tree, "bbbbbbbb", "--json", "-")
	if ok.code != 0 || ok.object(t)["status"] != "ok" {
		t.Fatalf("passing session: exit %d", ok.code)
	}
	fail := runAIHistoryCommand(t, tree, "ffaa1111", "--json", "-")
	findings := fail.object(t)["findings"].([]any)
	var level string
	for _, finding := range findings {
		if finding.(map[string]any)["kind"] == "failures" {
			level = finding.(map[string]any)["level"].(string)
		}
	}
	if fail.code != 1 || level != "fail" || fail.object(t)["status"] != "ok" {
		t.Fatalf("failing session: exit %d level %q", fail.code, level)
	}
	text := runAIHistoryCommand(t, tree, "ffaa1111", "--check", "failures")
	if text.code != 1 || !strings.Contains(text.stdout, "FAILURES  ffaa1111") {
		t.Fatalf("text report: exit %d stdout %q", text.code, text.stdout)
	}
	only := runAIHistoryCommand(t, tree, "ffaa1111", "--check", "waits", "--json", "-")
	if only.code != 0 {
		t.Fatalf("a fail finding outside --check must not set exit 1, got %d", only.code)
	}
}

func TestAIHistoryCommandUsageErrors(t *testing.T) {
	tree := aiHistoryCommandTree(t)
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"unknown flag", []string{"--nope"}, "flag provided but not defined: -nope"},
		{"two sessions", []string{"bbbbbbbb", "cccccccc"}, "usage: edc ai history"},
		{"bad since", []string{"--since", "soon"}, "--since"},
		{"zero since", []string{"--since", "0d"}, "--since"},
		{"bad tool", []string{"--tool", "gemini"}, "--tool"},
		{"bad check", []string{"bbbbbbbb", "--check", "speed"}, "--check"},
		{"check without session", []string{"--check", "all"}, "need a session"},
		{"turn without session", []string{"--turn", "1"}, "need a session"},
		{"short prefix", []string{"bbbb"}, "at least 6 characters"},
		{"unknown session", []string{"zzzzzzzz"}, "No session record"},
	}
	for _, test := range cases {
		result := runAIHistoryCommand(t, tree, test.args...)
		if result.code != 2 || !strings.Contains(result.stderr, test.want) || result.stdout != "" {
			t.Errorf("%s: exit %d stdout %q stderr %q", test.name, result.code, result.stdout, result.stderr)
		}
	}
	result := runAIHistoryCommand(t, tree, "zzzzzzzz", "--json", "-")
	object := result.object(t)
	failure := object["error"].(map[string]any)
	if result.code != 2 || object["status"] != "error" || object["findings"] != nil || failure["text"] == "" || failure["next"] == nil {
		t.Fatalf("error JSON: exit %d %v", result.code, object)
	}
}

func TestAIHistoryCommandAmbiguousPrefix(t *testing.T) {
	tree := aiHistoryListSeed(t)
	for index := range 12 {
		id := fmt.Sprintf("abcdef%02d-0000", index)
		tree.claudeFile(t, "-work-alpha", id, time.Duration(index+1)*time.Minute, aiHistoryListClaudeLines(id, "/work/alpha", "cli", 3, 2)...)
	}
	result := runAIHistoryCommand(t, tree, "abcdef", "--json", "-")
	if result.code != 2 || strings.Contains(result.stderr, "abcdef12") {
		t.Fatalf("exit %d stderr %q", result.code, result.stderr)
	}
	candidates := 0
	for _, line := range strings.Split(result.stderr, "\n") {
		if strings.HasPrefix(line, "abcdef") && strings.Count(line, "\t") == 3 && strings.Contains(line, "\tclaude\talpha\t") {
			candidates++
		}
	}
	if candidates != 10 || !strings.Contains(result.stderr, "matches 12 records") {
		t.Fatalf("candidates %d, stderr %q", candidates, result.stderr)
	}
	next := result.object(t)["error"].(map[string]any)["next"].([]any)
	if len(next) != 10 || next[0] != "edc ai history abcdef00-0000" {
		t.Fatalf("next %v", next)
	}
}

func TestAIHistoryCommandCutRecord(t *testing.T) {
	tree := aiHistoryCommandTree(t)
	path := tree.claudeFile(t, "-work-alpha", "cccc9999-cut", time.Hour, aiHistoryListClaudeLines("cccc9999-cut", "/work/alpha", "cli", 3, 2)...)
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = file.WriteString(`{"type":"user","message":{`)
	file.Close()

	result := runAIHistoryCommand(t, tree, "cccc9999", "--check", "waits", "--json", "-")
	object := result.object(t)
	failure := object["error"].(map[string]any)
	cause, _ := failure["cause"].(string)
	next := failure["next"].([]any)
	if result.code != 2 || object["status"] != "error" || !strings.Contains(cause, "byte ") || len(next) != 1 || next[0] != "edc ai history cccc9999 --check waits --json - --partial" {
		t.Fatalf("exit %d object %v", result.code, object)
	}
	if !strings.Contains(result.stderr, "try: edc ai history cccc9999 --check waits --json - --partial") {
		t.Fatalf("stderr %q", result.stderr)
	}

	retry := runAIHistoryCommand(t, tree, "cccc9999", "--partial", "--json", "-")
	if retry.code != 0 || retry.object(t)["status"] != "partial" {
		t.Fatalf("--partial: exit %d status %v", retry.code, retry.object(t)["status"])
	}
	list := runAIHistoryCommand(t, tree, "--json", "-")
	if list.object(t)["status"] != "partial" {
		t.Fatalf("list status %v, want partial", list.object(t)["status"])
	}
}

func TestAIHistoryCommandCodexSession(t *testing.T) {
	tree := aiHistoryListSeed(t)
	result := runAIHistoryCommand(t, tree, "019a0000-0000-7000-8000-00000000000a", "--check", "events", "--json", "-")
	object := result.object(t)
	session := object["session"].(map[string]any)
	if result.code != 0 || session["tool"] != "codex" || session["project"] != "gamma" {
		t.Fatalf("exit %d session %v", result.code, session)
	}
	if _, ok := object["summary"].(map[string]any)["denied_calls"]; ok {
		t.Fatal("denied_calls must be omitted for Codex")
	}
}

func TestAIHistoryCommandJSONFileMode(t *testing.T) {
	tree := aiHistoryCommandTree(t)
	path := t.TempDir() + "/report.json"
	result := runAIHistoryCommand(t, tree, "bbbbbbbb", "--json", path)
	if result.code != 0 || result.stdout != "" {
		t.Fatalf("exit %d stdout %q stderr %q", result.code, result.stdout, result.stderr)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("stat %v mode %v", err, info)
	}
	data, _ := os.ReadFile(path)
	if !json.Valid(data) {
		t.Fatalf("file is not JSON: %s", data)
	}
	missing := runAIHistoryCommand(t, tree, "--json", t.TempDir()+"/no/such/dir/report.json")
	if missing.code != 2 || missing.stderr == "" {
		t.Fatalf("unwritable path: exit %d stderr %q", missing.code, missing.stderr)
	}
}

func TestAIHistoryCommandFlagErrorAnswersInJSON(t *testing.T) {
	tree := aiHistoryCommandTree(t)
	result := runAIHistoryCommand(t, tree, "--json", "-", "--nope")
	object := result.object(t)
	failure, _ := object["error"].(map[string]any)
	if result.code != 2 || object["status"] != "error" || failure == nil || !strings.Contains(failure["text"].(string), "nope") {
		t.Fatalf("exit %d stdout %q", result.code, result.stdout)
	}
}

func TestAIHistoryCommandJSONFileKeepsOldReportOnError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "report.json")
	if err := os.WriteFile(path, []byte("{\"old\":true}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := &aiHistoryRun{jsonPath: path}
	if err := run.writeJSON(make(chan int)); err == nil {
		t.Fatal("writing a channel as JSON succeeded")
	}
	if data, _ := os.ReadFile(path); string(data) != "{\"old\":true}\n" {
		t.Fatalf("report = %q, want the old report", data)
	}
}

func TestAIHistoryJSONArgTakesTheLastValue(t *testing.T) {
	if got := aiHistoryJSONArg([]string{"--json", "a.json", "--json=-", "--nope"}); got != "-" {
		t.Fatalf("got %q, want -", got)
	}
}
