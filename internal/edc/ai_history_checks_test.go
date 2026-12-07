package edc

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

var aiHistoryCheckBase = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

func histCheckCall(tool string, start, took time.Duration) aiHistoryCall {
	return aiHistoryCall{Line: 10, Tool: tool, Started: aiHistoryCheckBase.Add(start), Ended: aiHistoryCheckBase.Add(start + took), Done: true}
}

func histCheckStep(index int, calls ...aiHistoryCall) aiHistoryStep {
	return aiHistoryStep{Index: index, Line: 10 + index, Calls: calls}
}

func histCheckRecord(steps ...aiHistoryStep) aiHistoryRecord {
	return aiHistoryRecord{ID: "0123456789abcdef", Tool: "claude", DenialsKnown: true, Turns: []aiHistoryTurn{{Index: 1, Line: 2, Steps: steps}}}
}

func histCheckFinding(t *testing.T, findings []aiHistoryFinding, kind string) aiHistoryFinding {
	t.Helper()
	for _, finding := range findings {
		if finding.Kind == kind {
			return finding
		}
	}
	t.Fatalf("no %s finding in %+v", kind, findings)
	return aiHistoryFinding{}
}

func histCheckSteps(total, parallel int) []aiHistoryStep {
	var steps []aiHistoryStep
	for i := 1; i <= total; i++ {
		calls := []aiHistoryCall{histCheckCall("Read", 0, time.Second)}
		if i <= parallel {
			calls = append(calls, histCheckCall("Grep", 0, time.Second))
		}
		steps = append(steps, histCheckStep(i, calls...))
	}
	return steps
}

func TestAIHistoryCheckParallelBoundaries(t *testing.T) {
	cases := []struct {
		total, parallel int
		level           string
	}{
		{19, 0, "ok"},
		{20, 0, "warn"},
		{20, 4, "ok"},
		{20, 3, "warn"},
		{100, 19, "warn"},
		{100, 20, "ok"},
	}
	for _, tc := range cases {
		summary, findings := aiHistoryCheck(histCheckRecord(histCheckSteps(tc.total, tc.parallel)...), "f.jsonl")
		got := histCheckFinding(t, findings, "parallel")
		if got.Level != tc.level {
			t.Errorf("%d steps %d parallel: level %s, want %s", tc.total, tc.parallel, got.Level, tc.level)
		}
		if summary.ParallelSteps != tc.parallel || summary.ToolSteps != tc.total {
			t.Errorf("summary %+v", summary)
		}
	}
}

func TestAIHistoryCheckParallelNotJudgedForREPL(t *testing.T) {
	repl := aiHistoryCall{Line: 10, Tool: "REPL", REPL: true, Inner: 3}
	var steps []aiHistoryStep
	for i := 1; i <= 25; i++ {
		steps = append(steps, histCheckStep(i, repl))
	}
	steps = append(steps, histCheckStep(26, histCheckCall("Read", 0, time.Second)))
	summary, findings := aiHistoryCheck(histCheckRecord(steps...), "f")
	got := histCheckFinding(t, findings, "parallel")
	if got.Level != "ok" || !strings.HasPrefix(got.Text, "not judged: calls ran inside REPL scripts") {
		t.Fatalf("finding %+v", got)
	}
	if summary.REPLCalls != 25 || summary.REPLInnerCalls != 75 || summary.ToolSteps != 26 {
		t.Fatalf("summary %+v", summary)
	}
}

func TestAIHistoryCheckParallelReplOnlyStepsLeftOutOfShare(t *testing.T) {
	repl := aiHistoryCall{Line: 10, Tool: "REPL", REPL: true}
	steps := histCheckSteps(20, 0)
	steps = append(steps, histCheckStep(21, repl), histCheckStep(22, repl))
	summary, findings := aiHistoryCheck(histCheckRecord(steps...), "f")
	if got := histCheckFinding(t, findings, "parallel"); got.Level != "warn" {
		t.Fatalf("finding %+v", got)
	}
	if summary.ToolSteps != 22 || summary.ParallelShare != 0 {
		t.Fatalf("summary %+v", summary)
	}
}

func TestAIHistoryCheckParallelAskedFor(t *testing.T) {
	record := aiHistoryRecord{ID: "abcdefghij", Turns: []aiHistoryTurn{
		{Index: 1, Prompt: "Please run these Concurrently", Steps: []aiHistoryStep{histCheckStep(1, histCheckCall("Read", 0, 1), histCheckCall("Grep", 0, 1))}},
		{Index: 2}, {Index: 3}, {Index: 4},
		{Index: 5, Steps: []aiHistoryStep{histCheckStep(1, histCheckCall("Read", 0, 1), histCheckCall("Grep", 0, 1))}},
	}}
	_, findings := aiHistoryCheck(record, "f")
	got := histCheckFinding(t, findings, "parallel")
	if !strings.Contains(got.Text, "1 parallel steps came within 3 turns after a prompt") || !strings.Contains(got.Text, "cannot show why") {
		t.Fatalf("text %q", got.Text)
	}
	if got.Next[0] != "edc ai history abcdefgh --turn 1" {
		t.Fatalf("next %v", got.Next)
	}
}

func TestAIHistoryCheckWaitsBoundary(t *testing.T) {
	for _, tc := range []struct {
		took  time.Duration
		level string
	}{{5*time.Minute - time.Second, "ok"}, {5 * time.Minute, "warn"}} {
		summary, findings := aiHistoryCheck(histCheckRecord(histCheckStep(1, histCheckCall("Bash", 0, tc.took))), "f")
		got := histCheckFinding(t, findings, "waits")
		if got.Level != tc.level || summary.WaitMS != tc.took.Milliseconds() {
			t.Errorf("took %s: level %s wait %d", tc.took, got.Level, summary.WaitMS)
		}
		if tc.level == "warn" && (len(got.Evidence) != 1 || got.Evidence[0].Turn != 1 || got.Next[0] != "edc ai history 01234567 --turn 1") {
			t.Errorf("finding %+v", got)
		}
	}
}

func TestAIHistoryCheckWaitsUnionAndOpenCalls(t *testing.T) {
	open := aiHistoryCall{Line: 10, Tool: "Bash", Started: aiHistoryCheckBase}
	summary, _ := aiHistoryCheck(histCheckRecord(
		histCheckStep(1, histCheckCall("Read", 0, 10*time.Second), histCheckCall("Grep", 5*time.Second, 10*time.Second), open),
		histCheckStep(2, histCheckCall("Read", 30*time.Second, 4*time.Second)),
	), "f")
	if summary.WaitMS != 19000 {
		t.Fatalf("wait %d", summary.WaitMS)
	}
}

func histFailedCall(line int, text string) aiHistoryCall {
	return aiHistoryCall{Line: line, Tool: "Bash", Failed: true, Error: text}
}

func TestAIHistoryCheckFailuresBoundary(t *testing.T) {
	two := histCheckRecord(histCheckStep(1, histFailedCall(1, "exit 12 at 3"), histFailedCall(2, "exit 7 at 99\nmore")))
	summary, findings := aiHistoryCheck(two, "f")
	got := histCheckFinding(t, findings, "failures")
	if got.Level != "warn" || summary.FailedCalls != 2 {
		t.Fatalf("two: %+v", got)
	}
	three := histCheckRecord(histCheckStep(1, histFailedCall(1, " exit 12 at 3"), histFailedCall(2, "exit 7 at 99\nmore"), histFailedCall(3, "exit 1 at 1"), histFailedCall(4, "other")))
	_, findings = aiHistoryCheck(three, "f")
	got = histCheckFinding(t, findings, "failures")
	if got.Level != "fail" || len(got.Evidence) != 3 || !strings.Contains(got.Text, "exit # at #") {
		t.Fatalf("three: %+v", got)
	}
	_, findings = aiHistoryCheck(histCheckRecord(histCheckStep(1, histCheckCall("Read", 0, 1))), "f")
	if got := histCheckFinding(t, findings, "failures"); got.Level != "ok" {
		t.Fatalf("none: %+v", got)
	}
}

func TestAIHistoryCheckFailuresEvidenceLimit(t *testing.T) {
	var calls []aiHistoryCall
	for i := 1; i <= 30; i++ {
		calls = append(calls, histFailedCall(i, "same 1"))
	}
	_, findings := aiHistoryCheck(histCheckRecord(histCheckStep(1, calls...)), "f")
	if got := histCheckFinding(t, findings, "failures"); len(got.Evidence) != 6 {
		t.Fatalf("evidence %d", len(got.Evidence))
	}
}

func TestAIHistoryCheckEventsClaude(t *testing.T) {
	denied := aiHistoryCall{Line: 11, Tool: "Bash", Denied: true}
	bg := aiHistoryCall{Line: 12, Tool: "Bash", Background: true}
	record := histCheckRecord(histCheckStep(1, denied, bg))
	record.Compactions = []aiHistoryMark{{Line: 5}}
	summary, findings := aiHistoryCheck(record, "f")
	got := histCheckFinding(t, findings, "events")
	if got.Level != "warn" || summary.DeniedCalls == nil || *summary.DeniedCalls != 1 || summary.BackgroundCalls != 1 || summary.Compactions != 1 {
		t.Fatalf("summary %+v finding %+v", summary, got)
	}
	if len(got.Evidence) != 3 || got.Evidence[0].Line != 11 {
		t.Fatalf("evidence %+v", got.Evidence)
	}
}

func TestAIHistoryCheckCodexRecord(t *testing.T) {
	record := histCheckRecord(histCheckStep(1, histCheckCall("exec_command", 0, time.Second)))
	record.Tool, record.DenialsKnown = "codex", false
	summary, findings := aiHistoryCheck(record, "f")
	if summary.DeniedCalls != nil {
		t.Fatalf("denied %v", *summary.DeniedCalls)
	}
	data, err := json.Marshal(summary)
	if err != nil || strings.Contains(string(data), "denied_calls") || !strings.Contains(string(data), "\"repl_inner_calls\":0") {
		t.Fatalf("json %s %v", data, err)
	}
	got := histCheckFinding(t, findings, "events")
	if got.Level != "ok" || !strings.Contains(got.Text, "denials are not in the record") {
		t.Fatalf("finding %+v", got)
	}
}

func TestAIHistoryCheckEvidenceCapAndEmptyRecord(t *testing.T) {
	var steps []aiHistoryStep
	for i := 1; i <= 40; i++ {
		steps = append(steps, histCheckStep(i, histCheckCall("Read", 0, 1), histCheckCall("Grep", 0, 1)))
	}
	_, findings := aiHistoryCheck(histCheckRecord(steps...), "f")
	if got := histCheckFinding(t, findings, "parallel"); len(got.Evidence) != 20 {
		t.Fatalf("evidence %d", len(got.Evidence))
	}
	summary, findings := aiHistoryCheck(aiHistoryRecord{}, "f")
	if summary.ToolSteps != 0 || len(findings) != 4 {
		t.Fatalf("empty: %+v", summary)
	}
	if got := histCheckFinding(t, findings, "waits"); got.Next[0] != "edc ai history  --check waits" {
		t.Fatalf("next %v", got.Next)
	}
}

func TestAIHistoryCheckSkipsCallsWithoutTimes(t *testing.T) {
	untimed := aiHistoryCall{Line: 11, Tool: "Bash", Ended: aiHistoryCheckBase.Add(time.Second), Done: true}
	record := histCheckRecord(histCheckStep(1, untimed, histCheckCall("Read", 0, 2*time.Second)))
	summary, findings := aiHistoryCheck(record, "f")
	if summary.WaitMS != 2000 {
		t.Fatalf("wait %d ms, want 2000: a call without a start time must not count", summary.WaitMS)
	}
	if waits := histCheckFinding(t, findings, "waits"); strings.Contains(waits.Text, "Bash") {
		t.Fatalf("waits finding names the untimed call: %+v", waits)
	}
	if got := aiHistoryCallWait(untimed); got != 0 {
		t.Fatalf("call wait %d, want 0", got)
	}
}

func TestAIHistoryCheckParallelWarningShowsSerialSteps(t *testing.T) {
	_, findings := aiHistoryCheck(histCheckRecord(histCheckSteps(20, 0)...), "f")
	got := histCheckFinding(t, findings, "parallel")
	if got.Level != "warn" || len(got.Evidence) == 0 {
		t.Fatalf("warning without evidence: %+v", got)
	}
	if got.Evidence[0].Step != 1 {
		t.Fatalf("evidence %+v, want the serial steps", got.Evidence)
	}
}
