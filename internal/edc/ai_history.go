package edc

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

const (
	aiHistorySchemaVersion = 1
	aiHistoryDefaultSince  = "7d"
	aiHistoryCandidateMax  = 10
	aiHistoryCheckAll      = "all"

	aiHistoryCodeUnknownSession = "unknown_session"
)

var aiHistoryKinds = []string{"parallel", "waits", "failures", "events"}

type aiHistoryToolInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type aiHistoryError struct {
	Code  string   `json:"code,omitempty"`
	Text  string   `json:"text"`
	Cause string   `json:"cause"`
	Next  []string `json:"next"`
}

type aiHistoryErrorReport struct {
	SchemaVersion int               `json:"schema_version"`
	Status        string            `json:"status"`
	Tool          aiHistoryToolInfo `json:"tool"`
	Error         aiHistoryError    `json:"error"`
}

type aiHistoryListSummary struct {
	Sessions int `json:"sessions"`
	Claude   int `json:"claude"`
	Codex    int `json:"codex"`
}

type aiHistoryListReport struct {
	SchemaVersion int                  `json:"schema_version"`
	Status        string               `json:"status"`
	Tool          aiHistoryToolInfo    `json:"tool"`
	Since         time.Time            `json:"since"`
	Sessions      []aiHistoryRow       `json:"sessions"`
	Hidden        aiHistoryHidden      `json:"hidden"`
	Summary       aiHistoryListSummary `json:"summary"`
	Findings      []aiHistoryFinding   `json:"findings"`
}

type aiHistorySessionInfo struct {
	ID        string    `json:"id"`
	Tool      string    `json:"tool"`
	Project   string    `json:"project"`
	Cwd       string    `json:"cwd"`
	File      string    `json:"file"`
	Started   time.Time `json:"started"`
	Last      time.Time `json:"last"`
	SizeBytes int64     `json:"size_bytes"`
	Lines     int       `json:"lines"`
}

type aiHistoryCheckStep struct {
	Line   int      `json:"line"`
	Turn   int      `json:"turn"`
	Step   int      `json:"step"`
	Calls  int      `json:"calls"`
	Tools  []string `json:"tools"`
	WaitMS int64    `json:"wait_ms"`
}

type aiHistoryCallView struct {
	Line       int    `json:"line"`
	Tool       string `json:"tool"`
	Detail     string `json:"detail"`
	WaitMS     int64  `json:"wait_ms"`
	Failed     bool   `json:"failed"`
	Error      string `json:"error"`
	Denied     bool   `json:"denied"`
	Background bool   `json:"background"`
	Inner      int    `json:"inner"`
}

type aiHistoryStepView struct {
	Index int                 `json:"index"`
	Line  int                 `json:"line"`
	Calls []aiHistoryCallView `json:"calls"`
}

type aiHistoryTurnView struct {
	Index  int                 `json:"index"`
	Line   int                 `json:"line"`
	At     time.Time           `json:"at"`
	Prompt string              `json:"prompt"`
	Steps  []aiHistoryStepView `json:"steps"`
}

type aiHistorySessionReport struct {
	SchemaVersion int                  `json:"schema_version"`
	Status        string               `json:"status"`
	Tool          aiHistoryToolInfo    `json:"tool"`
	Session       aiHistorySessionInfo `json:"session"`
	Summary       aiHistorySummary     `json:"summary"`
	Findings      []aiHistoryFinding   `json:"findings"`
	Steps         []aiHistoryCheckStep `json:"steps,omitempty"`
	Turn          *aiHistoryTurnView   `json:"turn,omitempty"`
}

type aiHistoryOptions struct {
	session  string
	project  string
	tool     string
	check    string
	turn     int
	hasTurn  bool
	all      bool
	partial  bool
	since    time.Duration
	jsonPath string
}

type aiHistoryRun struct {
	args      []string
	stdout    io.Writer
	stderr    io.Writer
	claudeDir string
	codexDir  string
	now       time.Time
	version   string
	jsonPath  string
	errorCode string
	// reportOnly is set when the view is built from a remote report, which carries no session record.
	reportOnly bool
}

func runAIHistory(args []string, version string) int {
	home, _ := os.UserHomeDir()
	return runAIHistoryWithIO(args, os.Stdout, os.Stderr, aiClaudeDir(home), aiCodexDir(home), time.Now(), version)
}

func runAIHistoryWithIO(args []string, stdout, stderr io.Writer, claudeDir, codexDir string, now time.Time, version string) int {
	set := newFlagSet("ai history")
	set.SetOutput(stderr)
	var options aiHistoryOptions
	since := set.String("since", aiHistoryDefaultSince, T("command.ai.option.since"))
	set.StringVar(&options.project, "project", "", T("command.ai.option.project"))
	set.StringVar(&options.tool, "tool", "", T("command.ai.option.tool"))
	set.StringVar(&options.check, "check", "", T("command.ai.option.check"))
	set.IntVar(&options.turn, "turn", 0, T("command.ai.option.turn"))
	set.BoolVar(&options.all, "all", false, T("command.ai.option.all"))
	set.BoolVar(&options.partial, "partial", false, T("command.ai.option.partial"))
	group := set.String("group", "", T("command.ai.option.group"))
	inventory := set.String("inventory", "", T("command.ai.option.inventory"))
	set.StringVar(&options.jsonPath, "json", configuredStringFallback(nil, activeConfig.Defaults.Common.JSON, ""), T("option.json"))
	positional, err := parseInterspersed(set, args)
	if err != nil {
		if path := aiHistoryJSONArg(args); path != "" && !errors.Is(err, flag.ErrHelp) {
			run := &aiHistoryRun{stdout: stdout, stderr: stderr, version: version, jsonPath: path}
			report := aiHistoryErrorReport{SchemaVersion: aiHistorySchemaVersion, Status: "error", Tool: run.tool(), Error: aiHistoryError{Text: err.Error(), Next: []string{}}}
			if writeErr := run.writeJSON(report); writeErr != nil {
				fmt.Fprintln(stderr, writeErr)
			}
		}
		return 2
	}
	set.Visit(func(item *flag.Flag) { options.hasTurn = options.hasTurn || item.Name == "turn" })
	run := &aiHistoryRun{args: args, stdout: stdout, stderr: stderr, claudeDir: claudeDir, codexDir: codexDir, now: now, version: version, jsonPath: options.jsonPath}

	if len(positional) > 1 {
		return run.fail(T("observe.ai.history.usage"), "", nil)
	}
	if *group == "" && *inventory != "" {
		return run.fail(T("observe.ai.history.inventory_without_group"), "", nil)
	}
	if len(positional) == 1 {
		options.session = positional[0]
	}
	window, ok := grepParseAge(*since)
	if !ok {
		return run.fail(T("observe.ai.history.since_invalid", *since), "", nil)
	}
	options.since = window
	if options.tool != "" && options.tool != "claude" && options.tool != "codex" {
		return run.fail(T("observe.ai.history.tool_invalid", options.tool), "", nil)
	}
	if options.check != "" && options.check != aiHistoryCheckAll && !slices.Contains(aiHistoryKinds, options.check) {
		return run.fail(T("observe.ai.history.check_invalid", options.check), "", nil)
	}
	if (options.check != "" || options.hasTurn) && options.session == "" {
		return run.fail(T("observe.ai.history.needs_session"), "", nil)
	}
	if *group != "" {
		return run.group(set, options, *group, *inventory)
	}
	if options.session == "" {
		return run.list(options)
	}
	return run.session(options)
}

// aiHistoryJSONArg returns the last --json value in args, the one the flag package keeps, so a flag error can still answer in JSON.
func aiHistoryJSONArg(args []string) string {
	path := ""
	for index, arg := range args {
		if arg == "--" {
			break
		}
		for _, name := range []string{"--json", "-json"} {
			if arg == name && index+1 < len(args) {
				path = args[index+1]
			}
			if value, ok := strings.CutPrefix(arg, name+"="); ok {
				path = value
			}
		}
	}
	return path
}

func (run *aiHistoryRun) tool() aiHistoryToolInfo {
	return aiHistoryToolInfo{Name: "edc", Version: run.version}
}

func (run *aiHistoryRun) writeJSON(value any) error {
	if run.jsonPath == "-" {
		return writeJSON(run.stdout, value)
	}
	var buffer bytes.Buffer
	if err := writeJSON(&buffer, value); err != nil {
		return err
	}
	// A temporary file and a rename keep the earlier report whole when this write fails.
	return writeFileAtomic(run.jsonPath, buffer.Bytes(), 0o600)
}

// emit writes the report as JSON when --json is set and otherwise calls plain. It returns 2 when the JSON cannot be written.
func (run *aiHistoryRun) emit(report any, plain func()) bool {
	if run.jsonPath == "" {
		plain()
		return true
	}
	if err := run.writeJSON(report); err != nil {
		fmt.Fprintln(run.stderr, err)
		return false
	}
	return true
}

// fail reports an error after the flags parsed. details are extra stderr lines that the JSON does not carry.
func (run *aiHistoryRun) fail(text, cause string, next []string, details ...string) int {
	style := textStyle{color: helpColor(run.stderr)}
	fmt.Fprintln(run.stderr, style.bad("✗")+"  "+text)
	for _, line := range details {
		fmt.Fprintln(run.stderr, line)
	}
	if cause != "" {
		fmt.Fprintln(run.stderr, aiHistoryIndent+T("observe.ai.history.cause", cause))
	}
	for _, command := range next {
		fmt.Fprintln(run.stderr, aiHistoryIndent+style.phrase("observe.ai.history.try", command, richCyan))
	}
	if run.jsonPath != "" {
		if next == nil {
			next = []string{}
		}
		report := aiHistoryErrorReport{SchemaVersion: aiHistorySchemaVersion, Status: "error", Tool: run.tool(), Error: aiHistoryError{Code: run.errorCode, Text: text, Cause: cause, Next: next}}
		if err := run.writeJSON(report); err != nil {
			fmt.Fprintln(run.stderr, err)
		}
	}
	return 2
}

func (run *aiHistoryRun) list(options aiHistoryOptions) int {
	since := run.now.Add(-options.since)
	rows, hidden := listAIHistoryRows(run.claudeDir, run.codexDir, since, options.tool, options.project, options.all)
	report := aiHistoryListReport{SchemaVersion: aiHistorySchemaVersion, Status: "ok", Tool: run.tool(), Since: since, Sessions: rows, Hidden: hidden, Findings: []aiHistoryFinding{}}
	if report.Sessions == nil {
		report.Sessions = []aiHistoryRow{}
	}
	for _, row := range rows {
		report.Summary.Sessions++
		switch row.Tool {
		case "claude":
			report.Summary.Claude++
		case "codex":
			report.Summary.Codex++
		}
		if row.Partial || row.Error != "" {
			report.Status = "partial"
		}
	}
	if !run.emit(report, func() { run.printList(report) }) {
		return 2
	}
	return 0
}

// candidates lists at most aiHistoryCandidateMax records that share a prefix, newest first, with the project read from the record.
func (run *aiHistoryRun) candidates(files []aiHistoryFile) (lines, next []string) {
	sort.SliceStable(files, func(i, j int) bool { return files[i].ModTime.After(files[j].ModTime) })
	if len(files) > aiHistoryCandidateMax {
		files = files[:aiHistoryCandidateMax]
	}
	for _, file := range files {
		row, _ := aiHistoryReadRow(file)
		lines = append(lines, strings.Join([]string{row.ID, row.Tool, row.Project, row.Last.Local().Format("2006-01-02 15:04")}, "\t"))
		next = append(next, "edc ai history "+quoteLocalShellWord(file.ID))
	}
	return lines, next
}

func (run *aiHistoryRun) retryCommand() string {
	words := []string{"edc", "ai", "history"}
	for _, arg := range run.args {
		words = append(words, quoteLocalShellWord(arg))
	}
	return strings.Join(append(words, "--partial"), " ")
}

func (run *aiHistoryRun) session(options aiHistoryOptions) int {
	files, err := findAIHistorySession(run.claudeDir, run.codexDir, options.session)
	switch {
	case errors.Is(err, errAIHistoryShortPrefix):
		return run.fail(T("observe.ai.history.short_prefix", aiHistoryPrefixMin), "", []string{"edc ai history"})
	case err != nil:
		return run.fail(T("observe.ai.history.error.read", options.session), err.Error(), nil)
	case len(files) == 0:
		run.errorCode = aiHistoryCodeUnknownSession
		return run.fail(T("observe.ai.history.unknown", options.session), "", []string{"edc ai history --since 30d"})
	case len(files) > 1:
		lines, next := run.candidates(files)
		return run.fail(T("observe.ai.history.ambiguous", options.session, len(files)), "", next, lines...)
	}
	file := files[0]
	record, err := parseAIHistoryRecord(file.Tool, file.Path, options.partial)
	if err != nil {
		var next []string
		var cut *aiHistoryCutError
		if errors.As(err, &cut) {
			next = []string{run.retryCommand()}
		}
		return run.fail(T("observe.ai.history.error.read", file.Path), err.Error(), next)
	}
	if options.hasTurn && (options.turn < 1 || options.turn > len(record.Turns)) {
		return run.fail(T("observe.ai.history.turn_range", len(record.Turns)), "", nil)
	}
	summary, findings := aiHistoryCheck(record, file.Path)
	if options.check != "" && options.check != aiHistoryCheckAll {
		var only []aiHistoryFinding
		for _, finding := range findings {
			if finding.Kind == options.check {
				only = append(only, finding)
			}
		}
		findings = only
	}
	report := aiHistorySessionReport{SchemaVersion: aiHistorySchemaVersion, Status: "ok", Tool: run.tool(), Summary: summary, Findings: findings}
	if record.Partial {
		report.Status = "partial"
	}
	report.Session = aiHistorySessionInfo{ID: record.ID, Tool: record.Tool, Cwd: record.Cwd, File: file.Path, Started: record.Started, Last: record.Last, SizeBytes: record.Size, Lines: record.Lines}
	if report.Session.ID == "" {
		report.Session.ID = file.ID
	}
	if record.Cwd != "" {
		report.Session.Project = filepath.Base(record.Cwd)
	}
	if options.check != "" {
		report.Steps = aiHistoryCheckSteps(record)
	}
	if options.hasTurn {
		view := aiHistoryTurnOfRecord(record.Turns[options.turn-1])
		report.Turn = &view
	}
	if !run.emit(report, func() { run.printSession(report, record, options.check) }) {
		return 2
	}
	for _, finding := range findings {
		if finding.Level == "fail" {
			return 1
		}
	}
	return 0
}

func aiHistoryCallWait(call aiHistoryCall) int64 {
	if !call.timed() {
		return 0
	}
	return call.Ended.Sub(call.Started).Milliseconds()
}

func aiHistoryCheckSteps(record aiHistoryRecord) []aiHistoryCheckStep {
	steps := []aiHistoryCheckStep{}
	for _, ref := range aiHistorySteps(record) {
		if len(ref.step.Calls) == 0 {
			continue
		}
		var tools []string
		for _, call := range ref.step.Calls {
			if !slices.Contains(tools, call.Tool) {
				tools = append(tools, call.Tool)
			}
		}
		steps = append(steps, aiHistoryCheckStep{Line: ref.step.Line, Turn: ref.turn, Step: ref.step.Index, Calls: len(ref.step.Calls), Tools: tools, WaitMS: aiHistoryStepWait(ref.step.Calls).Milliseconds()})
	}
	return steps
}

func aiHistoryTurnOfRecord(turn aiHistoryTurn) aiHistoryTurnView {
	view := aiHistoryTurnView{Index: turn.Index, Line: turn.Line, At: turn.At, Prompt: turn.Prompt, Steps: []aiHistoryStepView{}}
	for _, step := range turn.Steps {
		stepView := aiHistoryStepView{Index: step.Index, Line: step.Line, Calls: []aiHistoryCallView{}}
		for _, call := range step.Calls {
			stepView.Calls = append(stepView.Calls, aiHistoryCallView{Line: call.Line, Tool: call.Tool, Detail: call.Detail, WaitMS: aiHistoryCallWait(call), Failed: call.Failed, Error: call.Error, Denied: call.Denied, Background: call.Background, Inner: call.Inner})
		}
		view.Steps = append(view.Steps, stepView)
	}
	return view
}

func aiHistoryShortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}
