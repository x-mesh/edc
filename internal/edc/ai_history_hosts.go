package edc

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	aiHistoryGroupOutputLimit = 8 << 20
	aiHistoryGroupTimeout     = 60 * time.Second
)

const (
	aiHistoryHostOK          = "ok"
	aiHistoryHostAbsent      = "absent"
	aiHistoryHostUnsupported = "unsupported"
	aiHistoryHostMissing     = "missing"
	aiHistoryHostUnreachable = "unreachable"
	aiHistoryHostTimeout     = "timeout"
	aiHistoryHostTruncated   = "truncated"
	aiHistoryHostFailed      = "failed"
)

func aiHistorySSHRunner(ctx context.Context, target, command string, timeout time.Duration) remoteCapture {
	runner := sshRemoteRunner{connectTimeout: configuredDuration(activeConfig.Defaults.Remote.ConnectTimeout, 10*time.Second)}
	return runner.Capture(ctx, target, command, timeout, aiHistoryGroupOutputLimit)
}

// aiHistoryRemote runs one remote command. Tests replace it with a fake runner.
var aiHistoryRemote cleanRemoteRunner = aiHistorySSHRunner

type aiHistoryHostRow struct {
	Host       string          `json:"host"`
	Target     string          `json:"target"`
	Status     string          `json:"status"`
	EdcVersion string          `json:"edc_version,omitempty"`
	Detail     string          `json:"detail,omitempty"`
	DurationMS int64           `json:"duration_ms"`
	Report     json.RawMessage `json:"report,omitempty"`
}

type aiHistoryGroupReport struct {
	SchemaVersion int                `json:"schema_version"`
	Status        string             `json:"status"`
	Tool          aiHistoryToolInfo  `json:"tool"`
	Group         string             `json:"group"`
	Inventory     string             `json:"inventory"`
	Hosts         []aiHistoryHostRow `json:"hosts"`
}

// aiHistoryRemoteReport reads the fields of a remote history JSON that decide its host state and exit code.
type aiHistoryRemoteReport struct {
	SchemaVersion int                `json:"schema_version"`
	Status        string             `json:"status"`
	Session       json.RawMessage    `json:"session"`
	Sessions      json.RawMessage    `json:"sessions"`
	Error         *aiHistoryError    `json:"error"`
	Findings      []aiHistoryFinding `json:"findings"`
}

func (report aiHistoryRemoteReport) isHistory() bool {
	return report.SchemaVersion == aiHistorySchemaVersion && (report.Session != nil || report.Sessions != nil || report.Error != nil)
}

// aiHistoryRemoteCommand rebuilds the remote command from the flags that were set, without --group, --inventory and --json.
func aiHistoryRemoteCommand(set *flag.FlagSet, session string) string {
	words := []string{"edc", "ai", "history"}
	if session != "" {
		words = append(words, session)
	}
	set.Visit(func(item *flag.Flag) {
		switch item.Name {
		case "group", "inventory", "json":
			return
		}
		words = append(words, "--"+item.Name+"="+item.Value.String())
	})
	words = append(words, "--json", "-")
	quoted := make([]string, len(words))
	for index, word := range words {
		quoted[index] = quoteLocalShellWord(word)
	}
	return strings.Join(quoted, " ")
}

func aiHistoryFirstLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return strings.TrimSpace(line)
}

// aiHistoryHostFromCapture picks the host state. A truncated output is never parsed.
func aiHistoryHostFromCapture(capture remoteCapture) aiHistoryHostRow {
	row := aiHistoryHostRow{DurationMS: capture.Duration.Milliseconds()}
	stderr := aiHistoryFirstLine(capture.Stderr)
	switch {
	case capture.TimedOut:
		row.Status, row.Detail = aiHistoryHostTimeout, aiHistoryGroupTimeout.String()
		return row
	case capture.ExitCode == 255:
		row.Status, row.Detail = aiHistoryHostUnreachable, stderr
		return row
	case capture.ExitCode == 127:
		row.Status = aiHistoryHostMissing
		return row
	case capture.Truncated:
		row.Status, row.Detail = aiHistoryHostTruncated, formatSizeShort(aiHistoryGroupOutputLimit)
		return row
	}
	var report aiHistoryRemoteReport
	if json.Unmarshal([]byte(capture.Stdout), &report) == nil && report.isHistory() {
		switch {
		case report.Status != "error":
			row.Status, row.Report = aiHistoryHostOK, json.RawMessage(strings.TrimSpace(capture.Stdout))
		case report.Error != nil && report.Error.Code == aiHistoryCodeUnknownSession:
			row.Status, row.Detail = aiHistoryHostAbsent, report.Error.Text
		default:
			row.Status = aiHistoryHostFailed
			if report.Error != nil {
				row.Detail = report.Error.Text
			}
		}
		return row
	}
	if capture.ExitCode == 2 {
		row.Status = aiHistoryHostUnsupported
		return row
	}
	row.Status, row.Detail = aiHistoryHostFailed, stderr
	if row.Detail == "" {
		row.Detail = aiHistoryFirstLine(capture.Stdout)
	}
	if row.Detail == "" {
		row.Detail = fmt.Sprintf("exit %d", capture.ExitCode)
	}
	return row
}

// aiHistoryRemoteVersion asks an edc that does not know ai history for its version.
func aiHistoryRemoteVersion(ctx context.Context, run cleanRemoteRunner, target string) string {
	capture := run(ctx, target, "edc version", aiHistoryGroupTimeout)
	fields := strings.Fields(capture.Stdout)
	if len(fields) >= 2 && fields[0] == "edc" {
		return fields[1]
	}
	return ""
}

func aiHistoryCollectHosts(ctx context.Context, hosts []remoteHost, parallel int, command string, run cleanRemoteRunner) []aiHistoryHostRow {
	parallel = max(parallel, 1)
	rows := make([]aiHistoryHostRow, len(hosts))
	slots := make(chan struct{}, parallel)
	var running sync.WaitGroup
	for index, host := range hosts {
		running.Add(1)
		slots <- struct{}{}
		go func(index int, host remoteHost) {
			defer func() {
				<-slots
				running.Done()
			}()
			target := host.Target
			if target == "" {
				target = host.Name
			}
			row := aiHistoryHostFromCapture(run(ctx, target, command, aiHistoryGroupTimeout))
			if row.Status == aiHistoryHostUnsupported {
				row.EdcVersion = aiHistoryRemoteVersion(ctx, run, target)
			}
			row.Host, row.Target = host.Name, target
			rows[index] = row
		}(index, host)
	}
	running.Wait()
	return rows
}

func (run *aiHistoryRun) group(set *flag.FlagSet, options aiHistoryOptions, group, inventoryPath string) int {
	if inventoryPath == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return run.fail(err.Error(), "", nil)
		}
		configDir := remoteConfigDir()
		path, found := discoverRemoteInventory(cwd, configDir)
		if !found {
			return run.fail(remoteInventoryNotFound(cwd, configDir).Error(), "", nil)
		}
		inventoryPath = path
	}
	inventory, err := loadRemoteInventory(inventoryPath)
	if err != nil {
		return run.fail(err.Error(), "", nil)
	}
	hosts, err := hostsForRemoteGroup(inventory, group)
	if err != nil {
		return run.fail(err.Error(), "", nil)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rows := aiHistoryCollectHosts(ctx, hosts, remoteParallelForGroup(inventory, group, 0), aiHistoryRemoteCommand(set, options.session), aiHistoryRemote)

	report := aiHistoryGroupReport{SchemaVersion: aiHistorySchemaVersion, Status: "ok", Tool: run.tool(), Group: group, Inventory: inventoryPath, Hosts: rows}
	reports, failed := 0, false
	for _, row := range rows {
		if row.Status != aiHistoryHostOK && row.Status != aiHistoryHostAbsent {
			report.Status = "partial"
		}
		if row.Status != aiHistoryHostOK {
			continue
		}
		reports++
		var remote aiHistoryRemoteReport
		if json.Unmarshal(row.Report, &remote) == nil {
			for _, finding := range remote.Findings {
				failed = failed || finding.Level == "fail"
			}
		}
	}
	run.reportOnly = true
	if !run.emit(report, func() { run.printGroup(rows, options.check) }) {
		return 2
	}
	switch {
	case reports == 0:
		return 2
	case failed:
		return 1
	}
	return 0
}

func (run *aiHistoryRun) printGroup(rows []aiHistoryHostRow, check string) {
	style := run.style()
	for index, row := range rows {
		if index > 0 {
			run.line()
		}
		title := []string{}
		if row.Target != row.Host {
			title = append(title, row.Target)
		}
		run.line(aiHistoryTitle(style, row.Host, title...))
		if row.Status != aiHistoryHostOK || !run.printRemote(row, check) {
			run.printHostState(style, row)
		}
	}
}

func (run *aiHistoryRun) printHostState(style textStyle, row aiHistoryHostRow) {
	parts := []string{aiHistoryIndent, style.bad("✗"), "  ", T("observe.ai.history.group.status." + row.Status)}
	if row.EdcVersion != "" {
		parts = append(parts, "  edc "+aiHistoryRecordText(row.EdcVersion))
	}
	if row.Detail != "" {
		parts = append(parts, "  ", style.dim(aiHistoryRecordText(row.Detail)))
	}
	run.line(parts...)
}

// printRemote prints a host report with the same view as the local command and reports whether it could read the report.
func (run *aiHistoryRun) printRemote(row aiHistoryHostRow, check string) bool {
	clean, ok := aiHistoryCleanReport(row.Report)
	if !ok {
		return false
	}
	row.Report = clean
	var probe aiHistoryRemoteReport
	if json.Unmarshal(row.Report, &probe) != nil {
		return false
	}
	if probe.Session != nil {
		var report aiHistorySessionReport
		if json.Unmarshal(row.Report, &report) != nil {
			return false
		}
		run.printSession(report, aiHistoryRecord{}, check)
		return true
	}
	var report aiHistoryListReport
	if json.Unmarshal(row.Report, &report) != nil {
		return false
	}
	run.printList(report)
	return true
}

// aiHistoryCleanReport runs aiHistoryRecordText over every string of a remote report before edc prints it, so a host
// cannot paint its own colours into the terminal of the caller. The JSON output keeps the report as the host sent it.
func aiHistoryCleanReport(raw json.RawMessage) (json.RawMessage, bool) {
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return nil, false
	}
	var clean func(any) any
	clean = func(value any) any {
		switch typed := value.(type) {
		case string:
			return aiHistoryRecordText(typed)
		case []any:
			for index, item := range typed {
				typed[index] = clean(item)
			}
		case map[string]any:
			for key, item := range typed {
				typed[key] = clean(item)
			}
		}
		return value
	}
	data, err := json.Marshal(clean(value))
	return data, err == nil
}
