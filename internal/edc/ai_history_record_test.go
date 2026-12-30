package edc

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeAIHistoryFixture(t *testing.T, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "record.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func claudeUse(ts, msg, id, name, input string) string {
	return `{"type":"assistant","timestamp":"` + ts + `","sessionId":"s1","cwd":"/work","entrypoint":"cli","message":{"id":"` + msg + `","content":[{"type":"tool_use","id":"` + id + `","name":"` + name + `","input":` + input + `}]}}`
}

func claudeResult(ts, id string, isError bool, extra string) string {
	flag := "false"
	if isError {
		flag = "true"
	}
	return `{"type":"user","timestamp":"` + ts + `",` + extra + `"message":{"content":[{"type":"tool_result","tool_use_id":"` + id + `","is_error":` + flag + `,"content":"boom 12"}]}}`
}

func claudePrompt(ts, content string) string {
	return `{"type":"user","timestamp":"` + ts + `","message":{"content":` + content + `}}`
}

func TestAIHistoryRecordClaudeTurnsAndParallelCalls(t *testing.T) {
	path := writeAIHistoryFixture(t,
		claudePrompt("2026-12-01T00:00:00Z", `"first"`),
		`{"type":"user","isMeta":true,"timestamp":"2026-12-01T00:00:01Z","message":{"content":"skill text"}}`,
		`{"type":"user","timestamp":"2026-12-01T00:00:02Z","message":{"content":"<task-notification>\n<task-id>b1</task-id><status>completed</status><summary>done</summary>\n</task-notification>"}}`,
		claudeUse("2026-12-01T00:00:03Z", "m1", "t1", "Bash", `{"command":"ls","run_in_background":true}`),
		claudeUse("2026-12-01T00:00:03Z", "m1", "t2", "Read", `{"file_path":"/a"}`),
		claudeResult("2026-12-01T00:00:05Z", "t1", false, ""),
		claudeResult("2026-12-01T00:00:09Z", "t2", true, ""),
		claudePrompt("2026-12-01T00:01:00Z", `[{"type":"text","text":"second"},{"type":"image"}]`),
		claudeUse("2026-12-01T00:01:01Z", "m2", "t3", "Grep", `{"pattern":"x"}`),
		claudeResult("2026-12-01T00:01:00Z", "t3", false, ""),
		claudeUse("2026-12-01T00:01:02Z", "m3", "t4", "Bash", `{"command":"sleep"}`),
	)
	record, err := parseAIHistoryRecord("claude", path, false)
	if err != nil {
		t.Fatal(err)
	}
	if record.ID != "s1" || record.Cwd != "/work" || record.Entrypoint != "cli" || !record.DenialsKnown || record.Lines != 11 {
		t.Fatalf("record %+v", record)
	}
	if len(record.Turns) != 2 || record.Turns[0].Index != 1 || record.Turns[0].Prompt != "first" || record.Turns[1].Prompt != "second" {
		t.Fatalf("turns %+v", record.Turns)
	}
	steps := record.Turns[0].Steps
	if len(steps) != 1 || len(steps[0].Calls) != 2 || steps[0].Index != 1 {
		t.Fatalf("parallel steps %+v", steps)
	}
	first, second := steps[0].Calls[0], steps[0].Calls[1]
	if !first.Background || !first.Done || first.Failed || first.Ended.Sub(first.Started) != 2*time.Second {
		t.Fatalf("first call %+v", first)
	}
	if !second.Failed || second.Error != "boom 12" || second.Detail != "Read: /a" {
		t.Fatalf("second call %+v", second)
	}
	back := record.Turns[1].Steps[0].Calls[0]
	if !back.Done || !back.Ended.Equal(back.Started) {
		t.Fatalf("an end before the start must equal the start: %+v", back)
	}
	pending := record.Turns[1].Steps[1].Calls[0]
	if pending.Done || !pending.Ended.IsZero() {
		t.Fatalf("a call with no result has no end: %+v", pending)
	}
	if len(record.Preamble.Steps) != 0 || record.Preamble.Index != 0 {
		t.Fatalf("preamble %+v", record.Preamble)
	}
}

func TestAIHistoryRecordClaudePreambleIsTurnZero(t *testing.T) {
	path := writeAIHistoryFixture(t,
		claudeUse("2026-12-01T00:00:00Z", "m0", "t0", "Bash", `{"command":"pwd"}`),
		claudePrompt("2026-12-01T00:00:10Z", `"hello"`),
	)
	record, err := parseAIHistoryRecord("claude", path, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(record.Turns) != 1 || len(record.Preamble.Steps) != 1 {
		t.Fatalf("preamble %+v turns %+v", record.Preamble, record.Turns)
	}
}

func TestAIHistoryRecordClaudeRejectedCall(t *testing.T) {
	path := writeAIHistoryFixture(t,
		claudePrompt("2026-12-01T00:00:00Z", `"go"`),
		claudeUse("2026-12-01T00:00:01Z", "m1", "t1", "Bash", `{"command":"rm x"}`),
		claudeResult("2026-12-01T00:00:02Z", "t1", true, `"permissionDecision":{"decision":"reject","source":"user"},`),
		claudeUse("2026-12-01T00:00:03Z", "m2", "t2", "Bash", `{"command":"ls"}`),
		claudeResult("2026-12-01T00:00:04Z", "t2", false, `"permissionDecision":{"decision":"accept"},`),
	)
	record, err := parseAIHistoryRecord("claude", path, false)
	if err != nil {
		t.Fatal(err)
	}
	steps := record.Turns[0].Steps
	if !steps[0].Calls[0].Denied || !steps[0].Calls[0].Failed || steps[1].Calls[0].Denied {
		t.Fatalf("steps %+v", steps)
	}
}

func TestAIHistoryRecordClaudeREPLInnerCalls(t *testing.T) {
	virtualUse := `{"type":"assistant","isVirtual":true,"timestamp":"2026-12-01T00:00:03Z","message":{"id":"v1","content":[{"type":"tool_use","id":"repl_1","name":"Bash","input":{"command":"ls"}}]}}`
	virtualOK := `{"type":"user","isVirtual":true,"timestamp":"2026-12-01T00:00:03Z","message":{"content":[{"type":"tool_result","tool_use_id":"repl_1","content":"ok"}]}}`
	virtualBad := `{"type":"user","isVirtual":true,"timestamp":"2026-12-01T00:00:03Z","message":{"content":[{"type":"tool_result","tool_use_id":"repl_2","is_error":true,"content":"inner failed"}]}}`
	path := writeAIHistoryFixture(t,
		claudePrompt("2026-12-01T00:00:00Z", `"run"`),
		claudeUse("2026-12-01T00:00:01Z", "m1", "t1", "REPL", `{"code":"x"}`),
		virtualUse, virtualOK,
		strings.Replace(virtualUse, "repl_1", "repl_2", 1), virtualBad,
		claudeResult("2026-12-01T00:00:04Z", "t1", false, ""),
	)
	record, err := parseAIHistoryRecord("claude", path, false)
	if err != nil {
		t.Fatal(err)
	}
	turn := record.Turns[0]
	if len(turn.Steps) != 1 || len(turn.Steps[0].Calls) != 1 {
		t.Fatalf("virtual lines must not be steps: %+v", turn.Steps)
	}
	call := turn.Steps[0].Calls[0]
	if !call.REPL || call.Inner != 2 || !call.Done {
		t.Fatalf("repl call %+v", call)
	}
	if len(turn.InnerFailures) != 1 || turn.InnerFailures[0].Error != "inner failed" {
		t.Fatalf("inner failures %+v", turn.InnerFailures)
	}
}

func TestAIHistoryRecordClaudeCompaction(t *testing.T) {
	path := writeAIHistoryFixture(t,
		claudePrompt("2026-12-01T00:00:00Z", `"go"`),
		`{"type":"system","subtype":"compact_boundary","timestamp":"2026-12-01T00:05:00Z","compactMetadata":{"trigger":"auto","preTokens":9}}`,
		`{"type":"user","isCompactSummary":true,"timestamp":"2026-12-01T00:05:01Z","message":{"content":"This session is being continued from a summary"}}`,
		claudeUse("2026-12-01T00:05:02Z", "m1", "t1", "Bash", `{"command":"ls"}`),
	)
	record, err := parseAIHistoryRecord("claude", path, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(record.Compactions) != 1 || record.Compactions[0].Line != 2 || record.Compactions[0].Trigger != "auto" {
		t.Fatalf("compactions %+v", record.Compactions)
	}
	if len(record.Turns) != 1 || len(record.Turns[0].Steps) != 1 {
		t.Fatalf("a summary line must not start a turn: %+v", record.Turns)
	}
}

func TestAIHistoryRecordOrphanResultAndGarbage(t *testing.T) {
	path := writeAIHistoryFixture(t,
		claudePrompt("2026-12-01T00:00:00Z", `"go"`),
		"not json at all",
		claudeResult("2026-12-01T00:00:01Z", "lost", true, ""),
		`[1,2]`,
		claudeUse("2026-12-01T00:00:02Z", "m1", "t1", "Bash", `{"command":"ls"}`),
	)
	record, err := parseAIHistoryRecord("claude", path, false)
	if err != nil {
		t.Fatal(err)
	}
	if record.Unknown != 2 || record.Lines != 5 || len(record.Turns) != 1 || len(record.Turns[0].Steps) != 1 {
		t.Fatalf("record %+v", record)
	}
	if call := record.Turns[0].Steps[0].Calls[0]; call.Failed || call.Done {
		t.Fatalf("an orphan result must not touch other calls: %+v", call)
	}
}

func TestAIHistoryRecordCutFinalLine(t *testing.T) {
	complete := claudePrompt("2026-12-01T00:00:00Z", `"go"`)
	path := filepath.Join(t.TempDir(), "cut.jsonl")
	cut := `{"type":"assistant","timestamp":"2026-12-01T00:00:01Z","mess`
	if err := os.WriteFile(path, []byte(complete+"\n"+cut), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := parseAIHistoryRecord("claude", path, false)
	var cutErr *aiHistoryCutError
	if !errors.As(err, &cutErr) || cutErr.Offset != int64(len(complete)+1) {
		t.Fatalf("want a cut error at byte %d, got %v", len(complete)+1, err)
	}
	record, err := parseAIHistoryRecord("claude", path, true)
	if err != nil || !record.Partial || record.Lines != 1 || len(record.Turns) != 1 {
		t.Fatalf("partial %+v %v", record, err)
	}
	whole := claudePrompt("2026-12-01T00:00:00Z", `"go"`)
	if err := os.WriteFile(path, []byte(whole), 0o600); err != nil {
		t.Fatal(err)
	}
	record, err = parseAIHistoryRecord("claude", path, false)
	if err != nil || record.Partial || len(record.Turns) != 1 {
		t.Fatalf("a valid last line without a newline is read: %+v %v", record, err)
	}
}

func TestAIHistoryRecordLongLine(t *testing.T) {
	big := strings.Repeat("x", 2<<20)
	path := writeAIHistoryFixture(t,
		claudePrompt("2026-12-01T00:00:00Z", `"go"`),
		claudeUse("2026-12-01T00:00:01Z", "m1", "t1", "Bash", `{"command":"cat"}`),
		`{"type":"user","timestamp":"2026-12-01T00:00:02Z","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"`+big+`"}]}}`,
		claudePrompt("2026-12-01T00:00:03Z", `"after"`),
	)
	record, err := parseAIHistoryRecord("claude", path, false)
	if err != nil {
		t.Fatal(err)
	}
	call := record.Turns[0].Steps[0].Calls[0]
	if len(record.Turns) != 2 || !call.Done || record.Size < 2<<20 {
		t.Fatalf("record %+v", record)
	}
}

func codexLine(ts, kind, payload string) string {
	return `{"timestamp":"` + ts + `","type":"` + kind + `","payload":` + payload + `}`
}

func TestAIHistoryRecordCodexCallForms(t *testing.T) {
	path := writeAIHistoryFixture(t,
		codexLine("2026-12-01T00:00:00Z", "session_meta", `{"id":"c1","cwd":"/work","originator":"codex-tui","thread_source":"user"}`),
		codexLine("2026-12-01T00:00:01Z", "event_msg", `{"type":"task_started"}`),
		codexLine("2026-12-01T00:00:01Z", "event_msg", `{"type":"user_message","message":"do it"}`),
		codexLine("2026-12-01T00:00:02Z", "response_item", `{"type":"custom_tool_call","name":"exec","input":"ls","call_id":"a"}`),
		codexLine("2026-12-01T00:00:04Z", "response_item", `{"type":"custom_tool_call_output","call_id":"a","output":"ok"}`),
		codexLine("2026-12-01T00:00:05Z", "response_item", `{"type":"function_call","name":"shell","arguments":"{\"command\":\"pwd\"}","call_id":"b"}`),
		codexLine("2026-12-01T00:00:06Z", "response_item", `{"type":"function_call_output","call_id":"b","output":"{\"output\":\"bad\",\"metadata\":{\"exit_code\":2}}"}`),
		codexLine("2026-12-01T00:00:07Z", "response_item", `{"type":"function_call_output","call_id":"nope","output":"x"}`),
	)
	record, err := parseAIHistoryRecord("codex", path, false)
	if err != nil {
		t.Fatal(err)
	}
	if record.ID != "c1" || record.Cwd != "/work" || record.Originator != "codex-tui" || record.ThreadSource != "user" || record.DenialsKnown {
		t.Fatalf("record %+v", record)
	}
	if len(record.Turns) != 1 || record.Turns[0].Prompt != "do it" || len(record.Turns[0].Steps) != 2 {
		t.Fatalf("turns %+v", record.Turns)
	}
	a, b := record.Turns[0].Steps[0].Calls[0], record.Turns[0].Steps[1].Calls[0]
	if !a.Done || a.Failed || a.Ended.Sub(a.Started) != 2*time.Second || a.Denied {
		t.Fatalf("custom call %+v", a)
	}
	if !b.Done || !b.Failed || !strings.HasPrefix(b.Error, "exit 2") {
		t.Fatalf("function call %+v", b)
	}
}

// 필드 하나의 타입이 달라 aiJSONReader가 줄이나 payload를 거부해도, encoding/json으로 다시 읽어 나머지 필드를 남긴다.
func TestAIHistoryRecordCodexKeepsFieldsBesideAMismatch(t *testing.T) {
	path := writeAIHistoryFixture(t,
		codexLine("2026-12-01T00:00:00Z", "session_meta", `{"originator":7,"id":"c1","cwd":"/work"}`),
		`{"timestamp":7,"type":"event_msg","payload":{"type":"task_started"}}`,
		codexLine("2026-12-01T00:00:01Z", "event_msg", `{"id":[1],"type":"user_message","message":"do it"}`),
		codexLine("2026-12-01T00:00:02Z", "response_item", `{"input":{"x":1},"type":"custom_tool_call","name":"exec","call_id":"a"}`),
		codexLine("2026-12-01T00:00:04Z", "response_item", `{"name":false,"type":"custom_tool_call_output","call_id":"a","output":"ok"}`),
		codexLine("2026-12-01T00:00:05Z", "response_item", `"text"`),
		`{"timestamp":"2026-12-01T00:00:06Z","type":"event_msg","payload":{"type":"task_started"}`,
	)
	record, err := parseAIHistoryRecord("codex", path, false)
	if err != nil {
		t.Fatal(err)
	}
	if record.ID != "c1" || record.Cwd != "/work" || record.Originator != "" || record.Lines != 7 || record.Unknown != 1 {
		t.Fatalf("record %+v", record)
	}
	if len(record.Turns) != 1 || record.Turns[0].Prompt != "do it" || len(record.Turns[0].Steps) != 1 || len(record.Turns[0].Steps[0].Calls) != 1 {
		t.Fatalf("turns %+v", record.Turns)
	}
	if call := record.Turns[0].Steps[0].Calls[0]; call.Tool != "exec" || !call.Done || call.Ended.Sub(call.Started) != 2*time.Second {
		t.Fatalf("call %+v", call)
	}
}

func TestAIHistoryRecordCodexRunOfThreeCalls(t *testing.T) {
	call := func(ts, id string) string {
		return codexLine(ts, "response_item", `{"type":"custom_tool_call","name":"exec","input":"ls","call_id":"`+id+`"}`)
	}
	output := func(ts, id string) string {
		return codexLine(ts, "response_item", `{"type":"custom_tool_call_output","call_id":"`+id+`","output":"ok"}`)
	}
	path := writeAIHistoryFixture(t,
		codexLine("2026-12-01T00:00:00Z", "event_msg", `{"type":"task_started"}`),
		call("2026-12-01T00:00:01Z", "a"),
		codexLine("2026-12-01T00:00:01Z", "response_item", `{"type":"reasoning"}`),
		call("2026-12-01T00:00:01Z", "b"),
		call("2026-12-01T00:00:02Z", "c"),
		output("2026-12-01T00:00:03Z", "c"),
		output("2026-12-01T00:00:04Z", "a"),
		output("2026-12-01T00:00:05Z", "b"),
		call("2026-12-01T00:00:06Z", "d"),
		codexLine("2026-12-01T00:00:07Z", "compacted", `{"message":"x"}`),
		codexLine("2026-12-01T00:00:08Z", "event_msg", `{"type":"task_started"}`),
	)
	record, err := parseAIHistoryRecord("codex", path, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(record.Turns) != 2 {
		t.Fatalf("turns %+v", record.Turns)
	}
	steps := record.Turns[0].Steps
	if len(steps) != 2 || len(steps[0].Calls) != 3 || len(steps[1].Calls) != 1 || steps[1].Calls[0].Done {
		t.Fatalf("steps %+v", steps)
	}
	if len(record.Compactions) != 1 || record.Compactions[0].Line != 10 {
		t.Fatalf("compactions %+v", record.Compactions)
	}
}

func TestAIHistoryRecordRejectsUnknownTool(t *testing.T) {
	if _, err := parseAIHistoryRecord("gemini", filepath.Join(t.TempDir(), "x"), false); err == nil {
		t.Fatal("an unknown tool must fail")
	}
}

func TestAIHistoryRecordRejectsLineOverTheLimit(t *testing.T) {
	saved := aiHistoryMaxLine
	aiHistoryMaxLine = 1 << 10
	t.Cleanup(func() { aiHistoryMaxLine = saved })
	path := writeAIHistoryFixture(t,
		claudePrompt("2026-12-01T00:00:00Z", `"go"`),
		`{"type":"user","timestamp":"2026-12-01T00:00:02Z","message":{"content":"`+strings.Repeat("x", 2<<10)+`"}}`,
	)
	if _, err := parseAIHistoryRecord("claude", path, false); err == nil || !strings.Contains(err.Error(), "line 2") {
		t.Fatalf("err = %v, want a line limit error for line 2", err)
	}
}

func TestAIHistoryRecordDropsControlsFromRecordText(t *testing.T) {
	path := writeAIHistoryFixture(t,
		claudePrompt("2026-12-01T00:00:00Z", `"red \u001b[31mtext\u001b]0;title\u0007"`),
		strings.Replace(claudeUse("2026-12-01T00:00:01Z", "m1", "t1", `Ba\u001b[1msh`, `{"command":"echo \u001b[2J"}`), `"cwd":"/work"`, `"cwd":"/work/\u001b[31mred"`, 1),
	)
	record, err := parseAIHistoryRecord("claude", path, false)
	if err != nil {
		t.Fatal(err)
	}
	turn := record.Turns[0]
	call := turn.Steps[0].Calls[0]
	for _, text := range []string{record.Cwd, turn.Prompt, call.Tool, call.Detail} {
		if strings.ContainsAny(text, "\x1b\x07") {
			t.Fatalf("record text kept a control: %q", text)
		}
	}
	if !strings.Contains(turn.Prompt, "text") || !strings.Contains(record.Cwd, "red") || !strings.Contains(call.Detail, "echo") {
		t.Fatalf("cleaning lost the text: cwd %q prompt %q detail %q", record.Cwd, turn.Prompt, call.Detail)
	}
}
