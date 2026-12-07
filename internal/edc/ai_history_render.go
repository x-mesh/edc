package edc

import (
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
)

const (
	aiHistorySlotMax   = 60
	aiHistoryAxisEvery = 10
	aiHistoryIndent    = "   "
	aiHistoryColumnGap = "  "
)

var (
	aiHistorySlotWidths = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour, 6 * time.Hour, 24 * time.Hour}
	aiHistoryBars       = []rune("▁▂▃▄▅▆▇█")
)

func aiHistoryCount(value int) string {
	digits := strconv.Itoa(value)
	sign := ""
	if value < 0 {
		sign, digits = "-", digits[1:]
	}
	for at := len(digits) - 3; at > 0; at -= 3 {
		digits = digits[:at] + "," + digits[at:]
	}
	return sign + digits
}

func aiHistoryAge(value time.Duration) string {
	value = value.Round(time.Second)
	switch {
	case value >= 24*time.Hour:
		days, hours := value/(24*time.Hour), value%(24*time.Hour)/time.Hour
		if hours == 0 {
			return fmt.Sprintf("%dd", days)
		}
		return fmt.Sprintf("%dd%dh", days, hours)
	case value >= time.Hour:
		hours, minutes := value/time.Hour, value%time.Hour/time.Minute
		if minutes == 0 {
			return fmt.Sprintf("%dh", hours)
		}
		return fmt.Sprintf("%dh%02dm", hours, minutes)
	case value >= time.Minute:
		minutes, seconds := value/time.Minute, value%time.Minute/time.Second
		if seconds == 0 {
			return fmt.Sprintf("%dm", minutes)
		}
		return fmt.Sprintf("%dm%02ds", minutes, seconds)
	}
	return fmt.Sprintf("%ds", int(value/time.Second))
}

func aiHistoryWait(ms int64) string { return aiHistoryAge(time.Duration(ms) * time.Millisecond) }

func aiHistorySize(bytes int64) string {
	if bytes < 1024 {
		return fmt.Sprintf("%dB", bytes)
	}
	value := float64(bytes)
	unit := ""
	for _, next := range []string{"K", "M", "G", "T"} {
		value /= 1024
		unit = next
		if value < 1024 {
			break
		}
	}
	if value < 10 {
		return fmt.Sprintf("%.1f%s", value, unit)
	}
	return fmt.Sprintf("%.0f%s", value, unit)
}

func aiHistoryClock(at time.Time) string { return at.Local().Format("01-02 15:04") }

func aiHistoryLevelMark(style textStyle, level string) string {
	switch level {
	case "fail":
		return style.bad("✗")
	case "warn":
		return style.warn("!")
	}
	return style.good("✓")
}

func aiHistoryTitle(style textStyle, label string, parts ...string) string {
	title := style.paint("█", richCyan) + "  " + label
	if len(parts) == 0 {
		return title
	}
	return title + "  " + strings.Join(parts, style.dim("  ·  "))
}

func (run *aiHistoryRun) style() textStyle { return textStyle{color: helpColor(run.stdout)} }

// aiHistoryLineWidth is the width of a line when stdout is not a terminal.
const aiHistoryLineWidth = 120

func (run *aiHistoryRun) width() int {
	if file, ok := run.stdout.(*os.File); ok && isTerminal(file) {
		return writerWidth(file)
	}
	return aiHistoryLineWidth
}

// line writes one line. Newlines inside the parts become spaces and a line wider than the screen ends in …, so record text never wraps.
func (run *aiHistoryRun) line(parts ...string) {
	text := strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(strings.Join(parts, ""))
	text = aiHistoryTerminalText(text)
	fmt.Fprintln(run.stdout, ansi.Truncate(strings.TrimRight(text, " "), run.width(), "…"))
}

// aiHistoryTerminalText keeps the SGR colour codes that edc paints and drops every other control, so text from a
// record or a remote report cannot move the cursor, clear the screen, set the title, or write the clipboard.
func aiHistoryTerminalText(text string) string {
	var builder strings.Builder
	for index := 0; index < len(text); {
		if text[index] == 0x1b {
			if end := aiHistorySGREnd(text, index); end > 0 {
				builder.WriteString(text[index:end])
				index = end
			} else {
				index++
			}
			continue
		}
		r, size := utf8.DecodeRuneInString(text[index:])
		switch {
		case r == '\t':
			builder.WriteByte(' ')
		case unicode.IsControl(r) || r == utf8.RuneError && size == 1:
			builder.WriteRune('\uFFFD')
		default:
			builder.WriteString(text[index : index+size])
		}
		index += size
	}
	return builder.String()
}

// aiHistorySGREnd returns the end of an ESC [ digits ; m sequence at index, or 0 when another sequence starts there.
func aiHistorySGREnd(text string, index int) int {
	if index+1 >= len(text) || text[index+1] != '[' {
		return 0
	}
	for end := index + 2; end < len(text); end++ {
		switch c := text[end]; {
		case c == 'm':
			return end + 1
		case c != ';' && (c < '0' || c > '9'):
			return 0
		}
	}
	return 0
}

type aiHistoryCell struct {
	text  string
	right bool
	paint func(string) string
}

// aiHistoryTable pads every cell to its column width before it paints, so colour codes never change the alignment.
func aiHistoryTable(rows [][]aiHistoryCell) []string {
	var widths []int
	for _, row := range rows {
		for index, cell := range row {
			if index >= len(widths) {
				widths = append(widths, 0)
			}
			widths[index] = max(widths[index], ansi.StringWidth(cell.text))
		}
	}
	lines := make([]string, 0, len(rows))
	for _, row := range rows {
		cells := make([]string, 0, len(row))
		for index, cell := range row {
			padded := cleanPad(cell.text, widths[index])
			if cell.right {
				padded = cleanPadLeft(cell.text, widths[index])
			}
			if cell.paint != nil {
				padded = cell.paint(padded)
			}
			cells = append(cells, padded)
		}
		lines = append(lines, strings.Join(cells, aiHistoryColumnGap))
	}
	return lines
}

func (run *aiHistoryRun) printList(report aiHistoryListReport) {
	style := run.style()
	run.line(style.join("  ·  ", "edc ai history", "claude "+aiHistoryCount(report.Summary.Claude), "codex "+aiHistoryCount(report.Summary.Codex),
		T("observe.ai.history.list.window", aiHistoryAge(run.now.Sub(report.Since))),
		T("observe.ai.history.list.hidden", aiHistoryCount(report.Hidden.Automated), aiHistoryCount(report.Hidden.Probe))))
	if len(report.Sessions) == 0 {
		run.line(T("observe.ai.history.list.none"))
		return
	}
	head := func(key string, right bool) aiHistoryCell {
		return aiHistoryCell{text: T("observe.ai.history.col." + key), right: right, paint: style.dim}
	}
	rows := [][]aiHistoryCell{{head("session", false), head("tool", false), head("project", false), head("last", false), head("turns", true), head("tools", true),
		head("par", true), head("wait", true), head("compact", true), head("size", true)}}
	var tags []string
	for _, row := range report.Sessions {
		cells := []aiHistoryCell{{text: aiHistoryShortID(row.ID)}, {text: row.Tool, paint: style.dim}, {text: row.Project}, {text: aiHistoryClock(row.Last)}}
		tag := ""
		if row.Error != "" {
			tag = style.bad("✗ " + row.Error)
		} else {
			lowShare := row.Tools >= aiHistoryParallelMin && row.ParallelShare*100 < aiHistoryParallelFloor
			par := aiHistoryCell{text: fmt.Sprintf("%.0f%%", row.ParallelShare*100), right: true}
			if lowShare {
				par.paint = style.warn
			}
			cells = append(cells, aiHistoryCell{text: aiHistoryCount(row.Turns), right: true}, aiHistoryCell{text: aiHistoryCount(row.Tools), right: true}, par,
				aiHistoryCell{text: aiHistoryWait(row.WaitMS), right: true}, aiHistoryCell{text: aiHistoryCount(row.Compactions), right: true},
				aiHistoryCell{text: aiHistorySize(row.SizeBytes), right: true})
		}
		var notes []string
		if row.Hidden != "" {
			notes = append(notes, row.Hidden)
		}
		if row.Partial {
			notes = append(notes, T("observe.ai.history.list.partial"))
		}
		if len(notes) > 0 {
			tag = strings.TrimSpace(tag + " " + style.dim(strings.Join(notes, ", ")))
		}
		tags = append(tags, tag)
		rows = append(rows, cells)
	}
	for index, line := range aiHistoryTable(rows) {
		if index > 0 && tags[index-1] != "" {
			line += aiHistoryColumnGap + tags[index-1]
		}
		run.line("  ", line)
	}
	run.line("  ", style.dim(T("observe.ai.history.list.par")))
	run.line("  ", style.dim(T("observe.ai.history.list.wait")))
}

func (run *aiHistoryRun) printSession(report aiHistorySessionReport, record aiHistoryRecord, check string) {
	switch {
	case report.Turn != nil:
		run.printTurn(report, record)
	case check != "":
		run.printCheck(report)
	default:
		run.printSessionView(report, record)
	}
}

func (run *aiHistoryRun) printFinding(style textStyle, finding aiHistoryFinding, withKind bool, kindWidth int) {
	kind := ""
	if withKind {
		kind = cleanPad(finding.Kind, kindWidth) + "  "
	}
	run.line(aiHistoryIndent, aiHistoryLevelMark(style, finding.Level), "  ", kind, finding.Text)
}

func aiHistoryNextCommand(report aiHistorySessionReport) string {
	id := aiHistoryShortID(report.Session.ID)
	for _, finding := range report.Findings {
		if finding.Level != "ok" {
			return fmt.Sprintf("edc ai history %s --check %s", id, finding.Kind)
		}
	}
	return fmt.Sprintf("edc ai history %s --check %s", id, aiHistoryCheckAll)
}

func (run *aiHistoryRun) printSessionView(report aiHistorySessionReport, record aiHistoryRecord) {
	style := run.style()
	session := report.Session
	span := session.Last.Sub(session.Started)
	parts := []string{aiHistoryShortID(session.ID), session.Tool}
	if session.Project != "" {
		parts = append(parts, session.Project)
	}
	parts = append(parts, aiHistoryClock(session.Started)+" → "+aiHistoryClock(session.Last)+"  ("+aiHistoryAge(span)+")")
	run.line(aiHistoryTitle(style, T("observe.ai.history.section.session"), parts...))
	run.line(aiHistoryIndent, style.dim(session.File), "  ", aiHistorySize(session.SizeBytes))

	if !run.reportOnly {
		slots := aiHistorySlotsOf(session.Started, session.Last)
		run.line(aiHistoryTitle(style, T("observe.ai.history.section.activity"), T("observe.ai.history.activity.per", aiHistoryAge(slots.width), slots.count)))
		lanes := aiHistoryLanes(record, slots)
		labels := make([]string, len(lanes))
		labelWidth := 0
		for index, lane := range lanes {
			labels[index] = T("observe.ai.history.lane." + lane.key)
			labelWidth = max(labelWidth, ansi.StringWidth(labels[index]))
		}
		run.line(aiHistoryIndent, strings.Repeat(" ", labelWidth), aiHistoryColumnGap, style.dim(aiHistoryAxis(slots)))
		for index, lane := range lanes {
			run.line(aiHistoryIndent, cleanPad(labels[index], labelWidth), aiHistoryColumnGap, lane.bars())
		}
	}

	run.line(aiHistoryTitle(style, T("observe.ai.history.section.findings"), strconv.Itoa(len(report.Findings))))
	kindWidth := 0
	for _, finding := range report.Findings {
		kindWidth = max(kindWidth, ansi.StringWidth(finding.Kind))
	}
	for _, finding := range report.Findings {
		run.printFinding(style, finding, true, kindWidth)
	}
	run.line(style.phrase("observe.ai.history.next", aiHistoryNextCommand(report), richCyan))
}

type aiHistoryLane struct {
	key    string
	values []float64
	symbol rune
}

func (lane aiHistoryLane) bars() string {
	peak := 0.0
	for _, value := range lane.values {
		if value > peak {
			peak = value
		}
	}
	bars := make([]rune, len(lane.values))
	for index, value := range lane.values {
		switch {
		case value <= 0:
			bars[index] = ' '
		case lane.symbol != 0:
			bars[index] = lane.symbol
		default:
			level := int(math.Ceil(value / peak * float64(len(aiHistoryBars))))
			level = max(level, 1)
			bars[index] = aiHistoryBars[min(level, len(aiHistoryBars))-1]
		}
	}
	return strings.TrimRight(string(bars), " ")
}

type aiHistorySlots struct {
	origin time.Time
	width  time.Duration
	count  int
}

// aiHistorySlotsOf picks the smallest slot width that covers the session in at most aiHistorySlotMax slots.
// A session longer than that at the widest slot shows only its last aiHistorySlotMax slots.
func aiHistorySlotsOf(start, last time.Time) aiHistorySlots {
	if start.IsZero() || last.Before(start) {
		start = last
	}
	span := last.Sub(start)
	width := aiHistorySlotWidths[len(aiHistorySlotWidths)-1]
	for _, candidate := range aiHistorySlotWidths {
		if int((span+candidate-1)/candidate) <= aiHistorySlotMax {
			width = candidate
			break
		}
	}
	slots := aiHistorySlots{origin: start, width: width, count: max(int((span+width-1)/width), 1)}
	if slots.count > aiHistorySlotMax {
		slots.origin = start.Add(time.Duration(slots.count-aiHistorySlotMax) * width)
		slots.count = aiHistorySlotMax
	}
	return slots
}

func (slots aiHistorySlots) index(at time.Time) int {
	if at.IsZero() || at.Before(slots.origin) {
		return -1
	}
	return min(int(at.Sub(slots.origin)/slots.width), slots.count-1)
}

func aiHistoryAxis(slots aiHistorySlots) string {
	axis := make([]rune, slots.count+aiHistoryAxisEvery)
	for index := range axis {
		axis[index] = ' '
	}
	layout := "15:04"
	if slots.width >= time.Hour {
		layout = "01-02"
	}
	for index := 0; index < slots.count; index += aiHistoryAxisEvery {
		copy(axis[index:], []rune(slots.origin.Add(time.Duration(index)*slots.width).Local().Format(layout)))
	}
	return strings.TrimRight(string(axis), " ")
}

func aiHistoryLanes(record aiHistoryRecord, slots aiHistorySlots) []aiHistoryLane {
	lanes := []aiHistoryLane{{key: "user"}, {key: "tools"}, {key: "par"}, {key: "wait"}, {key: "compact", symbol: '⟲'}}
	for index := range lanes {
		lanes[index].values = make([]float64, slots.count)
	}
	add := func(lane int, at time.Time, value float64) {
		if slot := slots.index(at); slot >= 0 {
			lanes[lane].values[slot] += value
		}
	}
	for _, turn := range record.Turns {
		add(0, turn.At, 1)
	}
	for _, ref := range aiHistorySteps(record) {
		step := ref.step
		for _, call := range step.Calls {
			at := call.Started
			if at.IsZero() {
				at = step.At
			}
			add(1, at, 1)
		}
		if len(step.Calls) >= 2 && !aiHistoryREPLOnly(step) {
			add(2, step.At, 1)
		}
		add(3, step.At, float64(aiHistoryStepWait(step.Calls).Milliseconds()))
	}
	for _, mark := range record.Compactions {
		add(4, mark.At, 1)
	}
	return lanes
}

func (run *aiHistoryRun) checkTitle(report aiHistorySessionReport, kind string) string {
	id, summary := aiHistoryShortID(report.Session.ID), report.Summary
	switch kind {
	case "parallel":
		return T("observe.ai.history.check.title.parallel", id, aiHistoryCount(summary.ToolSteps), aiHistoryCount(summary.ParallelSteps), fmt.Sprintf("%.0f", summary.ParallelShare*100))
	case "waits":
		return T("observe.ai.history.check.title.waits", id, aiHistoryCount(summary.ToolSteps), aiHistoryWait(summary.WaitMS))
	case "failures":
		return T("observe.ai.history.check.title.failures", id, aiHistoryCount(summary.FailedCalls))
	}
	denied := "-"
	if summary.DeniedCalls != nil {
		denied = aiHistoryCount(*summary.DeniedCalls)
	}
	return T("observe.ai.history.check.title.events", id, aiHistoryCount(summary.BackgroundCalls), denied, aiHistoryCount(summary.Compactions))
}

// aiHistoryOverflow counts the rows of this check that are not listed. Only the parallel check relates to every tool step.
// Failures list one error group and waits list the longest call, so their rows are the whole evidence.
func aiHistoryOverflow(report aiHistorySessionReport, finding aiHistoryFinding, matched int) int {
	switch finding.Kind {
	case "parallel":
		if matched > 0 {
			return len(report.Steps) - matched
		}
	case "events":
		total := report.Summary.BackgroundCalls + report.Summary.Compactions
		if report.Summary.DeniedCalls != nil {
			total += *report.Summary.DeniedCalls
		}
		return total - len(finding.Evidence)
	}
	return 0
}

func (run *aiHistoryRun) printCheck(report aiHistorySessionReport) {
	style := run.style()
	steps := map[[2]int]aiHistoryCheckStep{}
	for _, step := range report.Steps {
		steps[[2]int{step.Turn, step.Step}] = step
	}
	for index, finding := range report.Findings {
		if index > 0 {
			run.line()
		}
		run.line(aiHistoryTitle(style, run.checkTitle(report, finding.Kind)))
		header := func(key string, right bool) aiHistoryCell {
			return aiHistoryCell{text: T("observe.ai.history.check.col." + key), right: right, paint: style.dim}
		}
		rows := [][]aiHistoryCell{{header("line", true), header("turn", true), header("calls", true), header("tools", false), header("wait", true)}}
		matched := 0
		for _, evidence := range finding.Evidence {
			calls, tools, wait := "-", "-", "-"
			if step, ok := steps[[2]int{evidence.Turn, evidence.Step}]; ok {
				matched++
				calls, tools, wait = strconv.Itoa(step.Calls), strings.Join(step.Tools, ", "), aiHistoryWait(step.WaitMS)
			}
			rows = append(rows, []aiHistoryCell{{text: aiHistoryCount(evidence.Line), right: true}, {text: strconv.Itoa(evidence.Turn), right: true}, {text: calls, right: true}, {text: tools}, {text: wait, right: true}})
		}
		if len(rows) > 1 {
			for _, line := range aiHistoryTable(rows) {
				run.line(aiHistoryIndent, line)
			}
		}
		if more := aiHistoryOverflow(report, finding, matched); more > 0 {
			run.line(aiHistoryIndent, style.dim(T("observe.ai.history.check.more", aiHistoryCount(more))))
		}
		run.printFinding(style, finding, false, 0)
		if len(finding.Next) > 0 {
			run.line(style.phrase("observe.ai.history.try", finding.Next[0], richCyan))
		}
	}
}

func (run *aiHistoryRun) printTurn(report aiHistorySessionReport, record aiHistoryRecord) {
	style := run.style()
	turn := report.Turn
	run.line(aiHistoryTitle(style, T("observe.ai.history.section.turn", turn.Index), aiHistoryShortID(report.Session.ID), aiHistoryClock(turn.At), T("observe.ai.history.turn.line", aiHistoryCount(turn.Line))))
	if turn.Prompt != "" {
		run.line(aiHistoryIndent, style.dim(T("observe.ai.history.turn.prompt")), " ", turn.Prompt)
	}
	shown := 0
	for position, step := range turn.Steps {
		if len(step.Calls) == 0 {
			continue
		}
		shown++
		var wait time.Duration
		if run.reportOnly {
			for _, call := range step.Calls {
				if callWait := time.Duration(call.WaitMS) * time.Millisecond; callWait > wait {
					wait = callWait
				}
			}
		} else if turn.Index >= 1 && turn.Index <= len(record.Turns) && position < len(record.Turns[turn.Index-1].Steps) {
			wait = aiHistoryStepWait(record.Turns[turn.Index-1].Steps[position].Calls)
		}
		run.line(aiHistoryIndent, T("observe.ai.history.turn.step", step.Index, aiHistoryCount(step.Line), aiHistoryAge(wait)))
		rows := make([][]aiHistoryCell, 0, len(step.Calls))
		for _, call := range step.Calls {
			cells := []aiHistoryCell{{text: call.Tool}, {text: call.Detail}, {text: aiHistoryWait(call.WaitMS), right: true, paint: style.dim}}
			var flags []string
			if call.Failed {
				text := "✗ " + T("observe.ai.history.call.failed")
				if call.Error != "" {
					text += ": " + call.Error
				}
				flags = append(flags, style.bad(text))
			}
			if call.Denied {
				flags = append(flags, style.warn("! "+T("observe.ai.history.call.denied")))
			}
			if call.Background {
				flags = append(flags, style.dim(T("observe.ai.history.call.background")))
			}
			if call.Inner > 0 {
				flags = append(flags, style.dim(T("observe.ai.history.call.inner", call.Inner)))
			}
			cells = append(cells, aiHistoryCell{text: strings.Join(flags, "  ")})
			rows = append(rows, cells)
		}
		for _, line := range aiHistoryTable(rows) {
			run.line(aiHistoryIndent, aiHistoryIndent, line)
		}
	}
	if shown == 0 {
		run.line(aiHistoryIndent, style.dim(T("observe.ai.history.turn.none")))
	}
}
