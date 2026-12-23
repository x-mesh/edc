package edc

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func agentsRun(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := runAgentsWithIO(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func agentsRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// agents_block.md를 바꾸면 이 시험이 실패한다. agentsBlockVersion을 올린 뒤 아래 버전과 해시를 함께 바꾼다.
// 버전을 올리지 않으면 check가 새 블록과 예전 블록을 구분하지 못하고 "the block was edited"로 알린다.
func TestAgentsBlockVersionChangesWithContent(t *testing.T) {
	const (
		version = 4
		sum     = "d5b06c7dc431cb910e0dbcc2fcf79b53f0aaab5f7ca132e6afb10a9dd3e3b94c"
	)
	digest := sha256.Sum256([]byte(agentsBlockBody))
	got := hex.EncodeToString(digest[:])
	if got != sum && agentsBlockVersion == version {
		t.Fatalf("agents_block.md changed (sha256 %s) but agentsBlockVersion is still %d: raise the version, then update this test", got, version)
	}
	if got != sum || agentsBlockVersion != version {
		t.Fatalf("this test pins version %d to sha256 %s; the code has version %d and sha256 %s", version, sum, agentsBlockVersion, got)
	}
}

func TestAgentsInstallKeepsTextOutsideTheBlock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "CLAUDE.md")
	if err := os.WriteFile(path, []byte("# Mine\n\nkeep this"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, stdout, stderr := agentsRun(t, "install", "--file", path); code != 0 || !strings.HasPrefix(stdout, "installed\t") {
		t.Fatalf("install: code = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
	want := "# Mine\n\nkeep this\n\n" + agentsBlock()
	if got := agentsRead(t, path); got != want {
		t.Fatalf("file = %q", got)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v", info.Mode().Perm())
	}
	if code, stdout, _ := agentsRun(t, "install", "--file", path); code != 0 || !strings.HasPrefix(stdout, "unchanged\t") {
		t.Fatalf("second install: code = %d, stdout = %q", code, stdout)
	}
	if code, stdout, _ := agentsRun(t, "check", "--file", path); code != 0 || !strings.HasPrefix(stdout, "ok\t") {
		t.Fatalf("check: code = %d, stdout = %q", code, stdout)
	}

	old := strings.Replace(agentsBlock(), agentsBeginPrefix+fmt.Sprint(agentsBlockVersion)+" ", agentsBeginPrefix+"9 ", 1)
	old = strings.Replace(old, "## Search, diagnosis and session analysis (edc)", "## old text", 1)
	if err := os.WriteFile(path, []byte("before\n"+old+"after\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, _ := agentsRun(t, "check", "--file", path)
	if code != 1 || !strings.HasPrefix(stdout, "drift\t") || !strings.Contains(stdout, fmt.Sprintf("v9, want v%d", agentsBlockVersion)) || !strings.Contains(stdout, "edc agents install --file") {
		t.Fatalf("drift check: code = %d, stdout = %q", code, stdout)
	}
	if code, stdout, _ := agentsRun(t, "install", "--file", path); code != 0 || !strings.HasPrefix(stdout, "updated\t") {
		t.Fatalf("update: code = %d, stdout = %q", code, stdout)
	}
	if got := agentsRead(t, path); got != "before\n"+agentsBlock()+"after\n" {
		t.Fatalf("updated file = %q", got)
	}
}

func TestAgentsBlockDescribesAIHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "AGENTS.md")
	old := strings.Replace(agentsBlock(), agentsBeginPrefix+fmt.Sprint(agentsBlockVersion)+" ", agentsBeginPrefix+"2 ", 1)
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, _ := agentsRun(t, "check", "--file", path)
	if code != 1 || !strings.HasPrefix(stdout, "drift\t") || !strings.Contains(stdout, fmt.Sprintf("v2, want v%d", agentsBlockVersion)) {
		t.Fatalf("text check: code = %d, stdout = %q", code, stdout)
	}
	code, stdout, _ = agentsRun(t, "check", "--json", "--file", path)
	var report struct {
		Files []struct {
			State string `json:"state"`
			Have  int    `json:"version"`
			Want  int    `json:"want"`
		} `json:"files"`
	}
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatalf("json: %v: %q", err, stdout)
	}
	if code != 1 || len(report.Files) != 1 || report.Files[0].State != "drift" || report.Files[0].Have != 2 || report.Files[0].Want != agentsBlockVersion {
		t.Fatalf("json check: code = %d, report = %+v", code, report)
	}
	block := agentsBlock()
	for _, want := range []string{"### Agent sessions (edc ai history)", "edc ai history --json -", "--check", "--turn", "sends nothing out"} {
		if !strings.Contains(block, want) {
			t.Errorf("block lacks %q", want)
		}
	}
}

func TestAgentsRefusesBrokenMarkersAndDryRunWritesNothing(t *testing.T) {
	dir := t.TempDir()
	broken := filepath.Join(dir, "broken.md")
	text := agentsBlock() + agentsBlock()
	if err := os.WriteFile(broken, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := agentsRun(t, "install", "--file", broken); code != 2 || !strings.Contains(stderr, "edc:agents") {
		t.Fatalf("broken: code = %d, stderr = %q", code, stderr)
	}
	if agentsRead(t, broken) != text {
		t.Fatal("install changed a file with broken markers")
	}
	missing := filepath.Join(dir, "new", "AGENTS.md")
	if code, stdout, _ := agentsRun(t, "install", "--dry-run", "--file", missing); code != 0 || !strings.Contains(stdout, "installed") {
		t.Fatalf("dry run: code = %d, stdout = %q", code, stdout)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("dry run wrote %s: %v", missing, err)
	}
}

func TestAgentsWritesThroughSymlinkAndRefusesBadVersion(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "dotfiles", "CLAUDE.md")
	if err := os.MkdirAll(filepath.Dir(real), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(real, []byte("mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "CLAUDE.md")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if code, stdout, stderr := agentsRun(t, "install", "--file", link); code != 0 {
		t.Fatalf("install: code = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("install replaced the symlink: %v", err)
	}
	if agentsRead(t, real) != "mine\n\n"+agentsBlock() {
		t.Fatalf("link target = %q", agentsRead(t, real))
	}

	bad := filepath.Join(dir, "bad.md")
	text := strings.Replace(agentsBlock(), agentsBeginPrefix+fmt.Sprint(agentsBlockVersion)+" ", agentsBeginPrefix+"x ", 1)
	if err := os.WriteFile(bad, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := agentsRun(t, "install", "--file", bad); code != 2 || agentsRead(t, bad) != text {
		t.Fatalf("bad version: code = %d, stderr = %q", code, stderr)
	}
}

func TestAgentsReportsUnreadableAgentDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a directory without permission")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.Chmod(home, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(home, 0o700) })
	if code, stdout, stderr := agentsRun(t, "check"); code != 2 || stderr == "" {
		t.Fatalf("code = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
}

func TestAgentsDefaultsToInstalledAgentGlobalFiles(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.Mkdir(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := agentsRun(t, "install")
	if code != 0 || !strings.Contains(stdout, "skipped\t"+filepath.Join(home, ".codex", "AGENTS.md")) {
		t.Fatalf("install: code = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
	if agentsRead(t, filepath.Join(home, ".claude", "CLAUDE.md")) != agentsBlock() {
		t.Fatal("global CLAUDE.md has no block")
	}
	if _, err := os.Stat(filepath.Join(home, ".codex")); !os.IsNotExist(err) {
		t.Fatalf("install created ~/.codex: %v", err)
	}
	code, stdout, _ = agentsRun(t, "check", "--json")
	var report struct {
		SchemaVersion int            `json:"schema_version"`
		Files         []agentsTarget `json:"files"`
	}
	if err := json.Unmarshal([]byte(stdout), &report); err != nil || code != 0 || report.SchemaVersion != 1 || len(report.Files) != 2 {
		t.Fatalf("check json: code = %d, stdout = %q, err = %v", code, stdout, err)
	}
	if report.Files[0].State != "ok" || report.Files[0].Have != agentsBlockVersion || report.Files[1].State != "skipped" {
		t.Fatalf("files = %+v", report.Files)
	}
}

func TestAgentsLocalSkipsClaudeFileThatImportsAgents(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "CLAUDE.md"), []byte("@AGENTS.md\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(root, "internal", "pkg")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(sub)
	if code, stdout, stderr := agentsRun(t, "install", "--local"); code != 0 || !strings.Contains(stdout, "skipped\t"+filepath.Join(root, "CLAUDE.md")) {
		t.Fatalf("install: code = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
	if agentsRead(t, filepath.Join(root, "CLAUDE.md")) != "@AGENTS.md\n" || agentsRead(t, filepath.Join(root, "AGENTS.md")) != agentsBlock() {
		t.Fatal("local install wrote the wrong files")
	}
}

func TestAgentsRejectsBadArguments(t *testing.T) {
	for _, args := range [][]string{nil, {"remove"}, {"print", "--local"}, {"install", "--local", "--file", "x"}, {"check", "extra"}, {"install", "--json"}} {
		if code, _, stderr := agentsRun(t, args...); code != 2 || stderr == "" {
			t.Errorf("%q: code = %d, stderr = %q", args, code, stderr)
		}
	}
}

// 블록이 가리키는 edc 명령과 옵션이 실제 도움말에 있는지 확인한다. 명령이 바뀌면 블록이 틀린 지시를 남긴다.
func TestAgentsBlockNamesRealCommandsAndOptions(t *testing.T) {
	block := agentsBlock()
	commands := regexp.MustCompile("`edc ([a-z]+)([^`]*)`").FindAllStringSubmatch(block, -1)
	if len(commands) < 5 {
		t.Fatalf("block names %d commands", len(commands))
	}
	for _, command := range commands {
		if command[1] == "help" {
			continue
		}
		doc, ok := findCommandDoc(command[1])
		if !ok {
			t.Errorf("block names unknown command edc %s", command[1])
			continue
		}
		// --json, --timeout, -v, --redact는 모든 명령이 받는 공통 옵션이라 명령마다의 usage에 없다.
		known := strings.Join(doc.usage, " ") + " --json --timeout -v --verbose --redact"
		for _, option := range doc.options {
			known += " " + option.flag
		}
		for _, word := range strings.Fields(command[2]) {
			if strings.HasPrefix(word, "-") && word != "--" && !strings.Contains(known, word) {
				t.Errorf("edc %s has no option %s", command[1], word)
			}
		}
	}
}
