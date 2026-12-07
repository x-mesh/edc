package edc

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	aiHistoryMaxEvidence   = 20
	aiHistoryParallelMin   = 20
	aiHistoryParallelFloor = 20
	aiHistoryLongCall      = 5 * time.Minute
	aiHistoryRepeatFail    = 3
	aiHistoryFailEvidence  = 6
	aiHistoryAskWindow     = 3
)

var (
	aiHistoryDigits   = regexp.MustCompile(`[0-9]+`)
	aiHistoryAskWords = []string{"병렬", "동시에", "parallel", "concurrently", "at once"}
)

type aiHistorySummary struct {
	Turns           int     `json:"turns"`
	Steps           int     `json:"steps"`
	ToolSteps       int     `json:"tool_steps"`
	ToolCalls       int     `json:"tool_calls"`
	ParallelSteps   int     `json:"parallel_steps"`
	ParallelShare   float64 `json:"parallel_share"`
	REPLCalls       int     `json:"repl_calls"`
	REPLInnerCalls  int     `json:"repl_inner_calls"`
	WaitMS          int64   `json:"wait_ms"`
	Compactions     int     `json:"compactions"`
	FailedCalls     int     `json:"failed_calls"`
	DeniedCalls     *int    `json:"denied_calls,omitempty"`
	BackgroundCalls int     `json:"background_calls"`
}

type aiHistoryEvidence struct {
	File string `json:"file"`
	Line int    `json:"line"`
	Turn int    `json:"turn"`
	Step int    `json:"step"`
}

type aiHistoryFinding struct {
	Kind     string              `json:"kind"`
	Level    string              `json:"level"`
	Text     string              `json:"text"`
	Evidence []aiHistoryEvidence `json:"evidence"`
	Next     []string            `json:"next"`
}

// aiHistoryStepRef는 단계와 그 단계가 속한 턴 번호다. 턴 0은 첫 프롬프트 앞의 줄이다.
type aiHistoryStepRef struct {
	turn int
	step aiHistoryStep
}

func aiHistorySteps(record aiHistoryRecord) []aiHistoryStepRef {
	var refs []aiHistoryStepRef
	for _, step := range record.Preamble.Steps {
		refs = append(refs, aiHistoryStepRef{0, step})
	}
	for _, turn := range record.Turns {
		for _, step := range turn.Steps {
			refs = append(refs, aiHistoryStepRef{turn.Index, step})
		}
	}
	return refs
}

func aiHistoryREPLOnly(step aiHistoryStep) bool {
	for _, call := range step.Calls {
		if !call.REPL {
			return false
		}
	}
	return len(step.Calls) > 0
}

// aiHistoryCheck는 기록 하나에서 요약과 네 가지 점검 결과를 만든다. file은 근거에 적을 기록 파일 경로다.
func aiHistoryCheck(record aiHistoryRecord, file string) (aiHistorySummary, []aiHistoryFinding) {
	refs := aiHistorySteps(record)
	summary := aiHistorySummary{Turns: len(record.Turns), Steps: len(refs), Compactions: len(record.Compactions)}
	if record.DenialsKnown {
		denied := 0
		summary.DeniedCalls = &denied
	}
	counted, replSteps := 0, 0
	for _, ref := range refs {
		calls := ref.step.Calls
		if len(calls) == 0 {
			continue
		}
		summary.ToolSteps++
		summary.ToolCalls += len(calls)
		if aiHistoryREPLOnly(ref.step) {
			replSteps++
		} else {
			counted++
			if len(calls) >= 2 {
				summary.ParallelSteps++
			}
		}
		for _, call := range calls {
			if call.REPL {
				summary.REPLCalls++
				summary.REPLInnerCalls += call.Inner
			}
			if call.Failed {
				summary.FailedCalls++
			}
			if call.Denied && summary.DeniedCalls != nil {
				*summary.DeniedCalls++
			}
			if call.Background {
				summary.BackgroundCalls++
			}
		}
		summary.WaitMS += aiHistoryStepWait(calls).Milliseconds()
	}
	if counted > 0 {
		summary.ParallelShare = float64(summary.ParallelSteps) / float64(counted)
	}
	findings := []aiHistoryFinding{
		aiHistoryParallel(record, file, refs, summary, counted, replSteps),
		aiHistoryWaits(record, file, refs, summary),
		aiHistoryFailures(record, file, refs, summary),
		aiHistoryEvents(record, file, summary),
	}
	return summary, findings
}

// timed reports whether a finished call carries both times. A call without them adds no wait instead of the time since year 1.
func (call aiHistoryCall) timed() bool {
	return call.Done && !call.Started.IsZero() && !call.Ended.IsZero()
}

func aiHistoryStepWait(calls []aiHistoryCall) time.Duration {
	type span struct{ start, end time.Time }
	var spans []span
	for _, call := range calls {
		if call.timed() {
			spans = append(spans, span{call.Started, call.Ended})
		}
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start.Before(spans[j].start) })
	var total time.Duration
	var current span
	for i, next := range spans {
		if i == 0 {
			current = next
			continue
		}
		if next.start.After(current.end) {
			total += current.end.Sub(current.start)
			current = next
		} else if next.end.After(current.end) {
			current.end = next.end
		}
	}
	if len(spans) > 0 {
		total += current.end.Sub(current.start)
	}
	return total
}

func aiHistoryFinish(record aiHistoryRecord, kind, level, text string, evidence []aiHistoryEvidence) aiHistoryFinding {
	if len(evidence) > aiHistoryMaxEvidence {
		evidence = evidence[:aiHistoryMaxEvidence]
	}
	id := record.ID
	if len(id) > 8 {
		id = id[:8]
	}
	next := fmt.Sprintf("edc ai history %s --check %s", id, kind)
	if len(evidence) > 0 && evidence[0].Turn > 0 {
		next = fmt.Sprintf("edc ai history %s --turn %d", id, evidence[0].Turn)
	}
	return aiHistoryFinding{Kind: kind, Level: level, Text: text, Evidence: evidence, Next: []string{next}}
}

func aiHistoryParallel(record aiHistoryRecord, file string, refs []aiHistoryStepRef, summary aiHistorySummary, counted, replSteps int) aiHistoryFinding {
	if replSteps*2 > summary.ToolSteps {
		text := "not judged: calls ran inside REPL scripts; the record does not show whether they overlapped"
		return aiHistoryFinish(record, "parallel", "ok", text, nil)
	}
	level := "ok"
	if counted >= aiHistoryParallelMin && summary.ParallelSteps*100 < counted*aiHistoryParallelFloor {
		level = "warn"
	}
	text := fmt.Sprintf("%d of %d tool steps had 2 or more calls (%.0f%%)", summary.ParallelSteps, counted, summary.ParallelShare*100)
	asked := map[int]bool{}
	for _, turn := range record.Turns {
		prompt := strings.ToLower(turn.Prompt)
		for _, word := range aiHistoryAskWords {
			if strings.Contains(prompt, word) {
				for index := turn.Index; index <= turn.Index+aiHistoryAskWindow; index++ {
					asked[index] = true
				}
				break
			}
		}
	}
	var evidence, serial []aiHistoryEvidence
	near := 0
	hasAsk := len(asked) > 0
	for _, ref := range refs {
		if aiHistoryREPLOnly(ref.step) {
			continue
		}
		row := aiHistoryEvidence{File: file, Line: ref.step.Line, Turn: ref.turn, Step: ref.step.Index}
		if len(ref.step.Calls) == 1 {
			serial = append(serial, row)
		}
		if len(ref.step.Calls) < 2 {
			continue
		}
		if asked[ref.turn] {
			near++
		}
		evidence = append(evidence, row)
	}
	// A warning about too few parallel steps points at the steps that ran one call each.
	if level == "warn" {
		evidence = serial
	}
	if hasAsk {
		text += fmt.Sprintf("; %d parallel steps came within %d turns after a prompt that asked for parallel work; the record cannot show why", near, aiHistoryAskWindow)
	}
	return aiHistoryFinish(record, "parallel", level, text, evidence)
}

func aiHistoryWaits(record aiHistoryRecord, file string, refs []aiHistoryStepRef, summary aiHistorySummary) aiHistoryFinding {
	var longest time.Duration
	var where aiHistoryEvidence
	var tool string
	for _, ref := range refs {
		for _, call := range ref.step.Calls {
			if !call.timed() {
				continue
			}
			if took := call.Ended.Sub(call.Started); took > longest {
				longest, tool = took, call.Tool
				where = aiHistoryEvidence{File: file, Line: call.Line, Turn: ref.turn, Step: ref.step.Index}
			}
		}
	}
	wait := time.Duration(summary.WaitMS) * time.Millisecond
	text := fmt.Sprintf("tool calls waited %s in total", wait.Round(time.Second))
	level := "ok"
	var evidence []aiHistoryEvidence
	if longest > 0 {
		text += fmt.Sprintf("; the longest call, %s, took %s", tool, longest.Round(time.Second))
	}
	if longest >= aiHistoryLongCall {
		level = "warn"
		evidence = append(evidence, where)
	}
	return aiHistoryFinish(record, "waits", level, text, evidence)
}

// aiHistoryNoun writes a count with its noun in English, with an s unless the count is 1.
func aiHistoryNoun(count int, noun string) string {
	if count == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", count, noun)
}

func aiHistoryNormalizeError(text string) string {
	text = strings.TrimSpace(text)
	if cut := strings.IndexByte(text, '\n'); cut >= 0 {
		text = text[:cut]
	}
	return aiHistoryDigits.ReplaceAllString(text, "#")
}

func aiHistoryFailures(record aiHistoryRecord, file string, refs []aiHistoryStepRef, summary aiHistorySummary) aiHistoryFinding {
	groups := map[string][]aiHistoryEvidence{}
	var order []string
	for _, ref := range refs {
		for _, call := range ref.step.Calls {
			if !call.Failed {
				continue
			}
			key := aiHistoryNormalizeError(call.Error)
			if _, ok := groups[key]; !ok {
				order = append(order, key)
			}
			groups[key] = append(groups[key], aiHistoryEvidence{File: file, Line: call.Line, Turn: ref.turn, Step: ref.step.Index})
		}
	}
	if summary.FailedCalls == 0 {
		return aiHistoryFinish(record, "failures", "ok", "no call failed", nil)
	}
	top := order[0]
	for _, key := range order[1:] {
		if len(groups[key]) > len(groups[top]) {
			top = key
		}
	}
	evidence := groups[top]
	if len(evidence) > aiHistoryFailEvidence {
		evidence = evidence[:aiHistoryFailEvidence]
	}
	level := "warn"
	if len(groups[top]) >= aiHistoryRepeatFail {
		level = "fail"
	}
	text := fmt.Sprintf("%s failed; the most frequent error occurred %s: %q", aiHistoryNoun(summary.FailedCalls, "call"), aiHistoryNoun(len(groups[top]), "time"), top)
	return aiHistoryFinish(record, "failures", level, text, evidence)
}

func aiHistoryTurnOf(record aiHistoryRecord, line int) int {
	turn := 0
	for _, candidate := range record.Turns {
		if candidate.Line <= line {
			turn = candidate.Index
		}
	}
	return turn
}

func aiHistoryEvents(record aiHistoryRecord, file string, summary aiHistorySummary) aiHistoryFinding {
	var denied, background, compacted []aiHistoryEvidence
	for _, ref := range aiHistorySteps(record) {
		for _, call := range ref.step.Calls {
			where := aiHistoryEvidence{File: file, Line: call.Line, Turn: ref.turn, Step: ref.step.Index}
			if call.Denied {
				denied = append(denied, where)
			}
			if call.Background {
				background = append(background, where)
			}
		}
	}
	for _, mark := range record.Compactions {
		compacted = append(compacted, aiHistoryEvidence{File: file, Line: mark.Line, Turn: aiHistoryTurnOf(record, mark.Line)})
	}
	level := "ok"
	text := fmt.Sprintf("%s, %s", aiHistoryNoun(summary.BackgroundCalls, "background call"), aiHistoryNoun(summary.Compactions, "compaction"))
	if summary.DeniedCalls == nil {
		text += "; denials are not in the record"
	} else {
		text = aiHistoryNoun(*summary.DeniedCalls, "denied call") + ", " + text
		if *summary.DeniedCalls > 0 {
			level = "warn"
		}
	}
	evidence := append(append(denied, compacted...), background...)
	return aiHistoryFinish(record, "events", level, text, evidence)
}
