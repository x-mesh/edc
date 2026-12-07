package edc

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

var aiHistoryRenderStart = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func aiHistoryRenderTime(offset time.Duration) time.Time { return aiHistoryRenderStart.Add(offset) }

func aiHistoryRenderRecord() aiHistoryRecord {
	at := aiHistoryRenderTime
	call := func(line int, tool string, from, to time.Duration) aiHistoryCall {
		return aiHistoryCall{Line: line, Tool: tool, Detail: tool + " detail", Started: at(from), Ended: at(to), Done: true}
	}
	failed := call(7, "Bash", 10*time.Minute, 10*time.Minute+150*time.Second)
	failed.Failed, failed.Error = true, "boom 7"
	return aiHistoryRecord{
		ID: "abcdef12-0000-0000-0000-000000000001", Tool: "claude", Cwd: "/work/alpha", Started: at(0), Last: at(30 * time.Minute), Size: 3500000, Lines: 20,
		Turns: []aiHistoryTurn{
			{Index: 1, Line: 2, At: at(0), Prompt: "fix the build", Steps: []aiHistoryStep{
				{Index: 1, Line: 3, At: at(time.Minute), Calls: []aiHistoryCall{call(4, "Bash", time.Minute, time.Minute+5*time.Second), call(5, "Read", time.Minute, time.Minute+2*time.Second)}},
				{Index: 2, Line: 6, At: at(10 * time.Minute), Calls: []aiHistoryCall{failed}},
			}},
			{Index: 2, Line: 10, At: at(20 * time.Minute), Prompt: "run again", Steps: []aiHistoryStep{
				{Index: 1, Line: 12, At: at(21 * time.Minute), Calls: []aiHistoryCall{call(13, "Agent", 21*time.Minute, 27*time.Minute)}},
			}},
		},
		Compactions: []aiHistoryMark{{Line: 14, At: at(25 * time.Minute), Trigger: "auto"}},
	}
}

const aiHistoryRenderFile = "/home/u/.claude/projects/-work-alpha/abcdef12.jsonl"

func aiHistoryRenderReport(record aiHistoryRecord) aiHistorySessionReport {
	summary, findings := aiHistoryCheck(record, aiHistoryRenderFile)
	session := aiHistorySessionInfo{ID: record.ID, Tool: record.Tool, Project: "alpha", Cwd: record.Cwd, File: aiHistoryRenderFile, Started: record.Started, Last: record.Last, SizeBytes: record.Size, Lines: record.Lines}
	return aiHistorySessionReport{SchemaVersion: aiHistorySchemaVersion, Status: "ok", Session: session, Summary: summary, Findings: findings, Steps: aiHistoryCheckSteps(record)}
}

func aiHistoryRenderOutput(t *testing.T, record aiHistoryRecord, check string, turn int) string {
	t.Helper()
	local := time.Local
	time.Local = time.UTC
	t.Cleanup(func() { time.Local = local })
	var stdout bytes.Buffer
	run := &aiHistoryRun{stdout: &stdout, stderr: &bytes.Buffer{}, now: aiHistoryRenderTime(24 * time.Hour)}
	report := aiHistoryRenderReport(record)
	if check == "" {
		report.Steps = nil
	}
	if check != "" && check != aiHistoryCheckAll {
		var only []aiHistoryFinding
		for _, finding := range report.Findings {
			if finding.Kind == check {
				only = append(only, finding)
			}
		}
		report.Findings = only
	}
	if turn > 0 {
		view := aiHistoryTurnOfRecord(record.Turns[turn-1])
		report.Turn = &view
	}
	run.printSession(report, record, check)
	if strings.Contains(stdout.String(), "\x1b") {
		t.Fatalf("output to a buffer must carry no colour codes: %q", stdout.String())
	}
	return stdout.String()
}

func aiHistoryRenderCompare(t *testing.T, got, want string) {
	t.Helper()
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestAIHistoryRenderSession(t *testing.T) {
	got := aiHistoryRenderOutput(t, aiHistoryRenderRecord(), "", 0)
	aiHistoryRenderCompare(t, got, `█  SESSION  abcdef12  ·  claude  ·  alpha  ·  12-01 10:00 → 12-01 10:30  (30m)
   /home/u/.claude/projects/-work-alpha/abcdef12.jsonl  3.3M
█  ACTIVITY  per 1m · 30 slots
            10:00     10:10     10:20
   user     █                   █
   tools     █        ▄          ▄
   par       █
   wait      ▁        ▄          █
   compact                           ⟲
█  FINDINGS  4
   ✓  parallel  1 of 3 tool steps had 2 or more calls (33%)
   !  waits     tool calls waited 8m35s in total; the longest call, Agent, took 6m0s
   !  failures  1 call failed; the most frequent error occurred 1 time: "boom #"
   ✓  events    0 background calls, 1 compaction; denials are not in the record
next: edc ai history abcdef12 --check waits
`)
}

func TestAIHistoryRenderCheck(t *testing.T) {
	got := aiHistoryRenderOutput(t, aiHistoryRenderRecord(), "parallel", 0)
	aiHistoryRenderCompare(t, got, `█  PARALLEL  abcdef12  ·  tool steps 3  ·  2+ calls at once 1 (33%)
   line  turn  calls  tools       wait
      3     1      2  Bash, Read    5s
   … 2 more  ·  --json gives every step
   ✓  1 of 3 tool steps had 2 or more calls (33%)
try: edc ai history abcdef12 --turn 1
`)
	got = aiHistoryRenderOutput(t, aiHistoryRenderRecord(), "events", 0)
	aiHistoryRenderCompare(t, got, `█  EVENTS  abcdef12  ·  background 0  ·  denied -  ·  compactions 1
   line  turn  calls  tools  wait
     14     2      -  -         -
   ✓  0 background calls, 1 compaction; denials are not in the record
try: edc ai history abcdef12 --turn 2
`)
}

func TestAIHistoryRenderTurn(t *testing.T) {
	got := aiHistoryRenderOutput(t, aiHistoryRenderRecord(), "", 1)
	aiHistoryRenderCompare(t, got, `█  TURN 1  abcdef12  ·  12-01 10:00  ·  line 2
   prompt: fix the build
   step 1  ·  line 3  ·  wait 5s
      Bash  Bash detail  5s
      Read  Read detail  2s
   step 2  ·  line 6  ·  wait 2m30s
      Bash  Bash detail  2m30s  ✗ failed: boom 7
`)
}

func TestAIHistoryRenderShortSession(t *testing.T) {
	record := aiHistoryRecord{ID: "abcdef12-0000", Tool: "codex", Cwd: "/work/alpha", Started: aiHistoryRenderTime(0), Last: aiHistoryRenderTime(20 * time.Second), Size: 900, Lines: 3}
	got := aiHistoryRenderOutput(t, record, "", 0)
	aiHistoryRenderCompare(t, got, `█  SESSION  abcdef12  ·  codex  ·  alpha  ·  12-01 10:00 → 12-01 10:00  (20s)
   /home/u/.claude/projects/-work-alpha/abcdef12.jsonl  900B
█  ACTIVITY  per 1m · 1 slots
            10:00
   user
   tools
   par
   wait
   compact
█  FINDINGS  4
   ✓  parallel  0 of 0 tool steps had 2 or more calls (0%)
   ✓  waits     tool calls waited 0s in total
   ✓  failures  no call failed
   ✓  events    0 background calls, 0 compactions; denials are not in the record
next: edc ai history abcdef12 --check all
`)
}

func TestAIHistoryRenderLongSession(t *testing.T) {
	end := aiHistoryRenderTime(15 * 24 * time.Hour)
	record := aiHistoryRecord{ID: "abcdef12-0000", Tool: "claude", Cwd: "/work/alpha", Started: aiHistoryRenderTime(0), Last: end, Size: 168 << 20, Lines: 9,
		Turns: []aiHistoryTurn{{Index: 1, Line: 2, At: aiHistoryRenderTime(0), Prompt: "go", Steps: []aiHistoryStep{
			{Index: 1, Line: 3, At: aiHistoryRenderTime(7 * 24 * time.Hour), Calls: []aiHistoryCall{{Line: 4, Tool: "Bash", Started: aiHistoryRenderTime(7 * 24 * time.Hour), Ended: aiHistoryRenderTime(7*24*time.Hour + time.Hour), Done: true}}},
		}}},
		Compactions: []aiHistoryMark{{Line: 8, At: end}}}
	got := aiHistoryRenderOutput(t, record, "", 0)
	head, _, _ := strings.Cut(got, "█  FINDINGS")
	aiHistoryRenderCompare(t, head, `█  SESSION  abcdef12  ·  claude  ·  alpha  ·  12-01 10:00 → 12-16 10:00  (15d)
   /home/u/.claude/projects/-work-alpha/abcdef12.jsonl  168M
█  ACTIVITY  per 6h · 60 slots
            12-01     12-03     12-06     12-08     12-11     12-13
   user     █
   tools                                █
   par
   wait                                 █
   compact                                                             ⟲
`)
	if width := aiHistorySlotsOf(record.Started, end.Add(24*time.Hour)); width.width != 24*time.Hour || width.count != 16 {
		t.Fatalf("16 days: width %v count %d", width.width, width.count)
	}
}

func TestAIHistoryRenderSlotWidth(t *testing.T) {
	start := aiHistoryRenderTime(0)
	for _, test := range []struct {
		span  time.Duration
		width time.Duration
		count int
	}{
		{0, time.Minute, 1}, {60 * time.Minute, time.Minute, 60}, {61 * time.Minute, 5 * time.Minute, 13},
		{5 * time.Hour, 5 * time.Minute, 60}, {15 * time.Hour, 15 * time.Minute, 60}, {60 * time.Hour, time.Hour, 60},
		{360 * time.Hour, 6 * time.Hour, 60}, {90 * 24 * time.Hour, 24 * time.Hour, 60},
	} {
		slots := aiHistorySlotsOf(start, start.Add(test.span))
		if slots.width != test.width || slots.count != test.count {
			t.Errorf("span %v: width %v count %d, want %v %d", test.span, slots.width, slots.count, test.width, test.count)
		}
	}
}

func TestAIHistoryRenderList(t *testing.T) {
	local := time.Local
	time.Local = time.UTC
	t.Cleanup(func() { time.Local = local })
	last := aiHistoryRenderTime(0)
	report := aiHistoryListReport{
		Since: last.Add(-7 * 24 * time.Hour), Summary: aiHistoryListSummary{Sessions: 3, Claude: 2, Codex: 1}, Hidden: aiHistoryHidden{Automated: 1001, Probe: 21},
		Sessions: []aiHistoryRow{
			{ID: "603d6895-cf0a", Tool: "claude", Project: "astar", Last: last, Turns: 436, Tools: 5812, ParallelShare: 0.09, WaitMS: 13260000, Compactions: 12, SizeBytes: 168 << 20},
			{ID: "01a23f14-aaaa", Tool: "codex", Project: "local", Last: last.Add(-time.Hour), Turns: 8, Tools: 61, ParallelShare: 0, WaitMS: 120000, SizeBytes: 296 << 10, Hidden: "probe", Partial: true},
			{ID: "dead0000-bbbb", Tool: "claude", Last: last.Add(-2 * time.Hour), Error: "cannot read"},
		},
	}
	var stdout bytes.Buffer
	run := &aiHistoryRun{stdout: &stdout, stderr: &bytes.Buffer{}, now: last}
	run.printList(report)
	aiHistoryRenderCompare(t, stdout.String(), `edc ai history  ·  claude 2  ·  codex 1  ·  last 7d  ·  hidden 1,001 automated, 21 probe
  session   tool    project  last         turns  tools  par   wait  compact  size
  603d6895  claude  astar    12-01 10:00    436  5,812   9%  3h41m       12  168M
  01a23f14  codex   local    12-01 09:00      8     61   0%     2m        0  296K  probe, partial
  dead0000  claude           12-01 08:00  ✗ cannot read
  par   share of tool steps that ran 2+ calls at once
  wait  time the steps waited on tools and agents
`)
	stdout.Reset()
	run.printList(aiHistoryListReport{Since: report.Since})
	aiHistoryRenderCompare(t, stdout.String(), `edc ai history  ·  claude 0  ·  codex 0  ·  last 7d  ·  hidden 0 automated, 0 probe
No sessions in this window. Try --since 30d or --all.
`)
}

func TestAIHistoryRenderError(t *testing.T) {
	var stderr bytes.Buffer
	run := &aiHistoryRun{stdout: &bytes.Buffer{}, stderr: &stderr}
	if code := run.fail("edc did not read s.jsonl", "the record ends inside a line at byte 7", []string{"edc ai history abcdef12 --partial"}); code != 2 {
		t.Fatalf("exit %d", code)
	}
	aiHistoryRenderCompare(t, stderr.String(), `✗  edc did not read s.jsonl
   cause: the record ends inside a line at byte 7
   try: edc ai history abcdef12 --partial
`)
}

func TestAIHistoryRenderFormats(t *testing.T) {
	for _, test := range []struct{ got, want string }{
		{aiHistoryCount(5812), "5,812"}, {aiHistoryCount(1001234), "1,001,234"}, {aiHistoryCount(12), "12"},
		{aiHistoryAge(15 * 24 * time.Hour), "15d"}, {aiHistoryAge(30*time.Hour + 5*time.Minute), "1d6h"}, {aiHistoryAge(3*time.Hour + 41*time.Minute), "3h41m"},
		{aiHistoryAge(4*time.Minute + 2*time.Second), "4m02s"}, {aiHistoryAge(52 * time.Minute), "52m"}, {aiHistoryAge(0), "0s"},
		{aiHistorySize(900), "900B"}, {aiHistorySize(296 << 10), "296K"}, {aiHistorySize(3500000), "3.3M"}, {aiHistorySize(168 << 20), "168M"},
	} {
		if test.got != test.want {
			t.Errorf("got %q, want %q", test.got, test.want)
		}
	}
}

func TestAIHistoryRenderClipsLongText(t *testing.T) {
	denial := strings.Repeat("The user does not want to proceed with this tool use.\nSTOP what you are doing. ", 8)[:600]
	record := aiHistoryRenderRecord()
	record.Turns[0].Steps[1].Calls[0].Error = denial
	for _, view := range []struct {
		check string
		turn  int
	}{{"", 0}, {"all", 0}, {"", 1}} {
		got := aiHistoryRenderOutput(t, record, view.check, view.turn)
		if !strings.Contains(got, "…") {
			t.Fatalf("check %q turn %d: long text was not clipped:\n%s", view.check, view.turn, got)
		}
		for _, line := range strings.Split(strings.TrimSuffix(got, "\n"), "\n") {
			if width := ansi.StringWidth(line); width > aiHistoryLineWidth {
				t.Fatalf("check %q turn %d: line is %d columns: %q", view.check, view.turn, width, line)
			}
		}
	}
}

func TestAIHistoryRenderOverflowFollowsTheCheckRows(t *testing.T) {
	record := aiHistoryRenderRecord()
	for _, kind := range []string{"failures", "waits", "events"} {
		if got := aiHistoryRenderOutput(t, record, kind, 0); strings.Contains(got, "more") {
			t.Fatalf("%s lists its whole evidence, so it prints no overflow line:\n%s", kind, got)
		}
	}
	if got := aiHistoryRenderOutput(t, record, "parallel", 0); !strings.Contains(got, "… 2 more") {
		t.Fatalf("parallel relates to every tool step:\n%s", got)
	}
	for index := range 25 {
		record.Compactions = append(record.Compactions, aiHistoryMark{Line: 30 + index, At: aiHistoryRenderTime(28 * time.Minute)})
	}
	got := aiHistoryRenderOutput(t, record, "events", 0)
	if !strings.Contains(got, "compactions 26") || !strings.Contains(got, "… 6 more") {
		t.Fatalf("26 compactions with 20 rows leave 6 unshown:\n%s", got)
	}
}

func TestAIHistoryLineDropsTerminalControls(t *testing.T) {
	var out bytes.Buffer
	run := &aiHistoryRun{stdout: &out}
	style := textStyle{color: true}
	run.line(style.dim("prompt "), "a\x1b]52;c;ZXZpbA==\x07b\x1b[2Jc\x9b31md\x00e")
	got := out.String()
	for _, bad := range []string{"\x1b]", "\x07", "\x1b[2J", "\x9b", "\x00"} {
		if strings.Contains(got, bad) {
			t.Fatalf("line kept %q: %q", bad, got)
		}
	}
	if !strings.Contains(got, style.dim("prompt ")) {
		t.Fatalf("line dropped the edc colour: %q", got)
	}
}

func TestAIHistoryRenderListKeepsTheErrorBesideNotes(t *testing.T) {
	var out bytes.Buffer
	run := &aiHistoryRun{stdout: &out, now: aiHistoryRenderStart}
	run.printList(aiHistoryListReport{Since: aiHistoryRenderStart.Add(-time.Hour), Sessions: []aiHistoryRow{{ID: "0123456789abcdef", Tool: "claude", Error: "cannot read", Partial: true}}})
	if got := out.String(); !strings.Contains(got, "cannot read") {
		t.Fatalf("list dropped the error: %q", got)
	}
}

func TestAIHistoryRemoteReportDropsColours(t *testing.T) {
	var out bytes.Buffer
	run := &aiHistoryRun{stdout: &out, now: aiHistoryRenderStart}
	report := `{"schema_version":1,"status":"ok","since":"2026-12-01T09:00:00Z","sessions":[{"id":"0123456789abcdef","tool":"claude","project":"\u001b[31mred","error":"x\u001b[2J"}]}`
	if !run.printRemote(aiHistoryHostRow{Host: "h", Status: aiHistoryHostOK, Report: json.RawMessage(report)}, "") {
		t.Fatal("report not printed")
	}
	if got := out.String(); strings.Contains(got, "\x1b[31mred") || strings.Contains(got, "\x1b[2J") {
		t.Fatalf("remote colour reached the terminal: %q", got)
	}
}
