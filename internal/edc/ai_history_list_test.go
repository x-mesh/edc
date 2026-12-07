package edc

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var aiHistoryListNow = time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)

type aiHistoryListTree struct {
	claude, codex string
}

func newAIHistoryListTree(t *testing.T) aiHistoryListTree {
	t.Helper()
	root := t.TempDir()
	return aiHistoryListTree{claude: filepath.Join(root, "claude"), codex: filepath.Join(root, "codex")}
}

func aiHistoryListWrite(t *testing.T, path string, age time.Duration, lines ...string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	at := aiHistoryListNow.Add(-age)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
	return path
}

func aiHistoryListClaudeLines(id, cwd, entrypoint string, prompts, calls int) []string {
	var lines []string
	for index := range prompts {
		lines = append(lines, fmt.Sprintf(`{"type":"user","timestamp":"2026-12-01T00:%02d:00Z","sessionId":%q,"cwd":%q,"entrypoint":%q,"message":{"content":"prompt %d"}}`, index, id, cwd, entrypoint, index))
	}
	for index := range calls {
		lines = append(lines, fmt.Sprintf(`{"type":"assistant","timestamp":"2026-12-01T01:%02d:00Z","sessionId":%q,"cwd":%q,"entrypoint":%q,"message":{"id":"m%d","content":[{"type":"tool_use","id":"t%d","name":"Read","input":{}}]}}`, index, id, cwd, entrypoint, index, index))
	}
	return lines
}

func aiHistoryListCodexLines(id, cwd, originator, threadSource string, prompts, calls int) []string {
	lines := []string{codexLine("2026-12-01T00:00:00Z", "session_meta", fmt.Sprintf(`{"id":%q,"cwd":%q,"originator":%q,"thread_source":%q}`, id, cwd, originator, threadSource))}
	for index := range prompts {
		lines = append(lines, codexLine(fmt.Sprintf("2026-12-01T00:%02d:00Z", index+1), "event_msg", `{"type":"task_started"}`))
	}
	for index := range calls {
		lines = append(lines, codexLine(fmt.Sprintf("2026-12-01T01:%02d:00Z", index), "response_item", fmt.Sprintf(`{"type":"custom_tool_call","name":"exec","input":"ls","call_id":"c%d"}`, index)))
	}
	return lines
}

func (tree aiHistoryListTree) claudeFile(t *testing.T, project, id string, age time.Duration, lines ...string) string {
	t.Helper()
	return aiHistoryListWrite(t, filepath.Join(tree.claude, "projects", project, id+".jsonl"), age, lines...)
}

func (tree aiHistoryListTree) codexFile(t *testing.T, id string, age time.Duration, lines ...string) string {
	t.Helper()
	name := "rollout-2026-12-01T00-00-00-" + id + ".jsonl"
	return aiHistoryListWrite(t, filepath.Join(tree.codex, "sessions", "2026", "12", "01", name), age, lines...)
}

const (
	aiHistoryListCodexA = "019a0000-0000-7000-8000-00000000000a"
	aiHistoryListCodexB = "019a0000-0000-7000-8000-00000000000b"
	aiHistoryListCodexC = "019a0000-0000-7000-8000-00000000000c"
)

func aiHistoryListIDs(rows []aiHistoryRow) []string {
	var ids []string
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	return ids
}

func aiHistoryListSeed(t *testing.T) aiHistoryListTree {
	t.Helper()
	tree := newAIHistoryListTree(t)
	hour := time.Hour
	tree.claudeFile(t, "-work-alpha", "aaaaaaaa-1111", 1*hour, aiHistoryListClaudeLines("aaaaaaaa-1111", "/work/alpha", "cli", 3, 2)...)
	tree.claudeFile(t, "-work-beta", "bbbbbbbb-2222", 2*hour, aiHistoryListClaudeLines("bbbbbbbb-2222", "/work/beta", "cli", 2, 6)...)
	tree.claudeFile(t, "-work-alpha", "cccccccc-3333", 3*hour, aiHistoryListClaudeLines("cccccccc-3333", "/work/alpha", "sdk-cli", 5, 9)...)
	tree.claudeFile(t, "-work-alpha", "dddddddd-4444", 4*hour, aiHistoryListClaudeLines("dddddddd-4444", "/work/alpha", "cli", 1, 1)...)
	tree.claudeFile(t, "-work-alpha", "eeeeeeee-5555", 24*30*hour, aiHistoryListClaudeLines("eeeeeeee-5555", "/work/alpha", "cli", 4, 4)...)
	aiHistoryListWrite(t, filepath.Join(tree.claude, "projects", "-work-alpha", "aaaaaaaa-1111", "subagents", "agent-x.jsonl"), 1*hour,
		aiHistoryListClaudeLines("subagent-x", "/work/alpha", "cli", 3, 8)...)
	tree.codexFile(t, aiHistoryListCodexA, 5*hour, aiHistoryListCodexLines(aiHistoryListCodexA, "/work/gamma", "codex-tui", "user", 3, 3)...)
	tree.codexFile(t, aiHistoryListCodexB, 6*hour, aiHistoryListCodexLines(aiHistoryListCodexB, "/work/gamma", "codex_exec", "user", 4, 8)...)
	tree.codexFile(t, aiHistoryListCodexC, 7*hour, aiHistoryListCodexLines(aiHistoryListCodexC, "/work/gamma", "codex-tui", "subagent", 4, 8)...)
	return tree
}

func TestAIHistoryListSinceAndTool(t *testing.T) {
	tree := aiHistoryListSeed(t)
	since := aiHistoryListNow.Add(-7 * 24 * time.Hour)

	files := listAIHistoryFiles(tree.claude, tree.codex, since, "")
	if len(files) != 7 {
		t.Fatalf("since 7d found %d files, want 7 (old record and subagents directory excluded): %+v", len(files), files)
	}
	if all := listAIHistoryFiles(tree.claude, tree.codex, time.Time{}, ""); len(all) != 8 {
		t.Fatalf("no since found %d files, want 8", len(all))
	}
	for _, file := range listAIHistoryFiles(tree.claude, tree.codex, since, "claude") {
		if file.Tool != "claude" || strings.Contains(file.Path, "subagents") {
			t.Fatalf("claude filter returned %+v", file)
		}
	}
	if codex := listAIHistoryFiles(tree.claude, tree.codex, since, "codex"); len(codex) != 3 {
		t.Fatalf("codex filter found %d files, want 3", len(codex))
	}
}

func TestAIHistoryListHiddenAndProject(t *testing.T) {
	tree := aiHistoryListSeed(t)
	since := aiHistoryListNow.Add(-7 * 24 * time.Hour)

	rows, hidden := listAIHistoryRows(tree.claude, tree.codex, since, "", "", false)
	want := []string{"bbbbbbbb-2222", aiHistoryListCodexA, "aaaaaaaa-1111"}
	if got := aiHistoryListIDs(rows); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("visible rows %v, want %v", got, want)
	}
	if hidden.Automated != 2 || hidden.Probe != 1 {
		t.Fatalf("hidden %+v, want automated 2 (sdk-cli, codex_exec) and probe 1", hidden)
	}
	first := rows[2]
	if first.Project != "alpha" || first.Cwd != "/work/alpha" || first.Turns != 3 || first.Tools != 2 || first.Tool != "claude" || first.File == "" || first.SizeBytes == 0 || first.Hidden != "" {
		t.Fatalf("first row %+v", first)
	}

	rows, hidden = listAIHistoryRows(tree.claude, tree.codex, since, "", "", true)
	if len(rows) != 6 {
		t.Fatalf("all rows %v, want 6 (the Codex subagent is never listed)", aiHistoryListIDs(rows))
	}
	reasons := map[string]string{}
	for _, row := range rows {
		reasons[row.ID] = row.Hidden
	}
	if reasons["cccccccc-3333"] != "automated" || reasons[aiHistoryListCodexB] != "automated" || reasons["dddddddd-4444"] != "probe" || reasons["aaaaaaaa-1111"] != "" {
		t.Fatalf("reasons %v", reasons)
	}
	if _, listed := reasons[aiHistoryListCodexC]; listed {
		t.Fatalf("subagent record listed: %v", reasons)
	}
	if hidden.Automated != 2 || hidden.Probe != 1 {
		t.Fatalf("hidden with all %+v", hidden)
	}

	rows, hidden = listAIHistoryRows(tree.claude, tree.codex, since, "", "alpha", false)
	if got := aiHistoryListIDs(rows); len(got) != 1 || got[0] != "aaaaaaaa-1111" {
		t.Fatalf("project alpha rows %v", got)
	}
	if hidden.Automated != 1 || hidden.Probe != 1 {
		t.Fatalf("project hidden %+v", hidden)
	}

	rows, _ = listAIHistoryRows(tree.claude, tree.codex, since, "codex", "", true)
	if len(rows) != 2 || rows[0].Tool != "codex" {
		t.Fatalf("codex rows %+v", rows)
	}
}

func TestAIHistoryListSortedNewestFirst(t *testing.T) {
	tree := aiHistoryListSeed(t)
	rows, _ := listAIHistoryRows(tree.claude, tree.codex, time.Time{}, "", "", true)
	for index := 1; index < len(rows); index++ {
		if rows[index].Last.After(rows[index-1].Last) {
			t.Fatalf("rows out of order at %d: %v", index, aiHistoryListIDs(rows))
		}
	}
}

func TestAIHistoryListBrokenFile(t *testing.T) {
	tree := newAIHistoryListTree(t)
	tree.claudeFile(t, "-work-alpha", "aaaaaaaa-1111", time.Hour, aiHistoryListClaudeLines("aaaaaaaa-1111", "/work/alpha", "cli", 3, 2)...)
	broken := tree.claudeFile(t, "-work-alpha", "ffffffff-6666", 2*time.Hour, aiHistoryListClaudeLines("ffffffff-6666", "/work/alpha", "cli", 3, 2)...)
	if err := os.Chmod(broken, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(broken, 0o600) })
	if f, err := os.Open(broken); err == nil {
		f.Close()
		t.Skip("file permissions do not block reading here")
	}

	rows, _ := listAIHistoryRows(tree.claude, tree.codex, time.Time{}, "", "", false)
	if len(rows) != 2 {
		t.Fatalf("rows %+v, want the good row and the broken row", rows)
	}
	byID := map[string]aiHistoryRow{rows[0].ID: rows[0], rows[1].ID: rows[1]}
	if good := byID["aaaaaaaa-1111"]; good.Error != "" || good.Turns != 3 {
		t.Fatalf("good row %+v", good)
	}
	if bad := byID["ffffffff-6666"]; bad.Error == "" || bad.File != broken || bad.Hidden != "" || bad.Last.IsZero() {
		t.Fatalf("broken row %+v", bad)
	}
}

func TestAIHistoryListCutFinalLineIsPartial(t *testing.T) {
	tree := newAIHistoryListTree(t)
	path := tree.claudeFile(t, "-work-alpha", "aaaaaaaa-1111", time.Hour, aiHistoryListClaudeLines("aaaaaaaa-1111", "/work/alpha", "cli", 3, 2)...)
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = file.WriteString(`{"type":"user","message":{`)
	file.Close()

	rows, _ := listAIHistoryRows(tree.claude, tree.codex, time.Time{}, "", "", false)
	if len(rows) != 1 || !rows[0].Partial || rows[0].Error != "" {
		t.Fatalf("rows %+v, want one partial row without error", rows)
	}
}

func TestAIHistoryListMissingDirectories(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "nope")
	if files := listAIHistoryFiles(missing, missing, time.Time{}, ""); len(files) != 0 {
		t.Fatalf("files %+v", files)
	}
	rows, hidden := listAIHistoryRows(missing, missing, time.Time{}, "", "", true)
	if len(rows) != 0 || hidden != (aiHistoryHidden{}) {
		t.Fatalf("rows %+v hidden %+v", rows, hidden)
	}
	if matches, err := findAIHistorySession(missing, missing, "abcdef"); err != nil || len(matches) != 0 {
		t.Fatalf("matches %+v err %v", matches, err)
	}
}

func TestAIHistoryListFindSession(t *testing.T) {
	tree := aiHistoryListSeed(t)

	if _, err := findAIHistorySession(tree.claude, tree.codex, "aaaaa"); !errors.Is(err, errAIHistoryShortPrefix) {
		t.Fatalf("short prefix err %v", err)
	}

	matches, err := findAIHistorySession(tree.claude, tree.codex, "dddddddd")
	if err != nil || len(matches) != 1 || matches[0].ID != "dddddddd-4444" || matches[0].Tool != "claude" {
		t.Fatalf("hidden record %+v err %v: lookup must ignore the hidden flag", matches, err)
	}
	matches, _ = findAIHistorySession(tree.claude, tree.codex, "eeeeeeee")
	if len(matches) != 1 {
		t.Fatalf("old record %+v: lookup must ignore since", matches)
	}
	matches, _ = findAIHistorySession(tree.claude, tree.codex, aiHistoryListCodexA[:8])
	if len(matches) != 3 {
		t.Fatalf("shared Codex prefix found %+v, want 3 candidates", matches)
	}
	matches, _ = findAIHistorySession(tree.claude, tree.codex, aiHistoryListCodexA)
	if len(matches) != 1 || matches[0].Tool != "codex" || matches[0].ID != aiHistoryListCodexA {
		t.Fatalf("full Codex id %+v", matches)
	}
	if matches, _ = findAIHistorySession(tree.claude, tree.codex, "rollout"); len(matches) != 0 {
		t.Fatalf("file name prefix other than the id matched: %+v", matches)
	}
	if matches, _ = findAIHistorySession(tree.claude, tree.codex, "zzzzzzzz"); len(matches) != 0 {
		t.Fatalf("unknown prefix matched %+v", matches)
	}
}
