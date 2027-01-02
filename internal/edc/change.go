package edc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"
)

const (
	changeKindAuthorizedKeys = "authorized-keys"
	changeKindIPTables       = "iptables"
	changeStateDirectory     = "/run/edc"
	// 3에서 authorized-keys 상태에 소유자(uid, gid)를 더했다. 2로 쓴 상태를 3으로 읽으면 uid가 0으로
	// 채워져 root 소유로 복원하므로, 올려서 옛 상태를 거부한다.
	changeStateSchemaVersion = 3
	changeDefaultSeconds     = 120
	changeMinSeconds         = 10
	changeMaxSeconds         = 900
)

type changeRunner interface {
	routeRunner
	runInput(context.Context, []byte, string, ...string) (string, error)
	// saveIPTables는 iptables-save의 표준 출력 전체다. run은 출력을 probeOutputLimit에서 자르므로, 잘린 규칙을
	// 기준으로 저장하면 롤백이 방화벽을 되돌리지 못한다.
	saveIPTables(context.Context) (string, error)
}

type changeSnapshot struct {
	SchemaVersion int        `json:"schema_version"`
	RunID         string     `json:"run_id"`
	CreatedAt     time.Time  `json:"created_at"`
	Kind          string     `json:"kind"`
	Path          string     `json:"path,omitempty"`
	Existed       bool       `json:"existed"`
	Mode          uint32     `json:"mode,omitempty"`
	UID           int        `json:"uid"`
	GID           int        `json:"gid"`
	Data          []byte     `json:"data"`
	AppliedData   []byte     `json:"applied_data"`
	AppliedState  []byte     `json:"applied_state,omitempty"`
	UnitName      string     `json:"unit_name"`
	Seconds       int        `json:"seconds"`
	CompletedAt   *time.Time `json:"completed_at,omitempty"`
}

type changeInput struct {
	kind        string
	path        string
	contentFile string
	rulesFile   string
	seconds     int
	yes         bool
	statePath   string
	edcPath     string
	execID      string
}

func changeStatePath(execID string) string {
	return filepath.Join(changeStateDirectory, "change-"+execID+".json")
}

func changeUnitName(execID string) string {
	return "edc-change-rollback-" + execID
}

func normalizeChangeKind(value string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case changeKindAuthorizedKeys:
		return changeKindAuthorizedKeys, true
	case changeKindIPTables:
		return changeKindIPTables, true
	default:
		return "", false
	}
}

func runChange(args []string, version string) int {
	usage := T("cli.usage", subcommandUsage("change")+" ...")
	if len(args) == 0 {
		// 하위 command만 고르게 한다. apply의 값은 flag로만 받는다. 되돌릴 수 없는 변경은
		// 다시 칠 수 있는 명령으로 남아야 안전하다.
		choice, ok := promptMissingSubcommand("change")
		if !ok {
			fmt.Fprintln(os.Stderr, usage)
			return 2
		}
		args = []string{choice}
	}
	switch args[0] {
	case "apply":
		return runChangeApply(args[1:], version)
	case "status":
		return runChangeStatus(args[1:], version)
	case "confirm":
		return runChangeStateCommand(args[1:], version, "confirm")
	case "rollback":
		return runChangeStateCommand(args[1:], version, "rollback")
	default:
		fmt.Fprintln(os.Stderr, usage)
		return 2
	}
}

func runChangeApply(args []string, version string) int {
	options := configuredCommon(60 * time.Second)
	set := newFlagSet("change apply")
	set.SetOutput(os.Stderr)
	bindCommon(set, &options)
	kind := set.String("kind", "", T("change.flag.kind"))
	path := set.String("path", "", T("change.flag.path"))
	contentFile := set.String("content-file", "", T("change.flag.content_file"))
	rulesFile := set.String("rules-file", "", T("change.flag.rules_file"))
	seconds := set.Int("seconds", changeDefaultSeconds, T("change.flag.seconds"))
	yes := set.Bool("yes", false, T("change.flag.yes"))
	if err := set.Parse(args); err != nil {
		return 2
	}
	if set.NArg() != 0 {
		fmt.Fprintln(os.Stderr, T("cli.error.no_positional", "change apply"))
		return 2
	}
	normalizedKind, ok := normalizeChangeKind(*kind)
	if !ok {
		fmt.Fprintln(os.Stderr, T("change.error.kind"))
		return 2
	}
	if *seconds < changeMinSeconds || *seconds > changeMaxSeconds {
		fmt.Fprintln(os.Stderr, T("change.error.seconds_range", changeMinSeconds, changeMaxSeconds))
		return 2
	}
	if err := validateChangeFiles(normalizedKind, *path, *contentFile, *rulesFile); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if os.Geteuid() != 0 {
		fmt.Fprintln(os.Stderr, T("change.error.root_required"))
		return 3
	}
	runner, supported := newChangeRunner()
	if !supported {
		return emit(options, buildReport(version, time.Now(), nil, []Result{unsupported("change.apply", T("change.skip.linux_only"))}, options.redact))
	}
	started := time.Now()
	ctx, cancel, deadline := probeContext(options.timeout)
	defer cancel()
	defer deadline()
	execID := runID(started)
	input := changeInput{kind: normalizedKind, path: *path, contentFile: *contentFile, rulesFile: *rulesFile, seconds: *seconds, yes: *yes, execID: execID, statePath: changeStatePath(execID)}
	input.edcPath, _ = os.Executable()
	result := executeChangeApply(ctx, runner, input, started)
	return emit(options, buildReport(version, started, nil, []Result{result}, options.redact))
}

func validateChangeFiles(kind, path, contentFile, rulesFile string) error {
	switch kind {
	case changeKindAuthorizedKeys:
		if path == "" || contentFile == "" {
			return errors.New(T("change.error.authorized_keys_args"))
		}
		absolute, err := filepath.Abs(path)
		if err != nil {
			return err
		}
		base := filepath.Base(absolute)
		if base != "authorized_keys" && base != "authorized_keys2" {
			return errors.New(T("change.error.authorized_keys_path"))
		}
		if _, err := os.Stat(contentFile); err != nil {
			return fmt.Errorf(T("change.error.input_unreadable"), contentFile, err)
		}
	case changeKindIPTables:
		if rulesFile == "" {
			return errors.New(T("change.error.rules_required"))
		}
		if _, err := os.Stat(rulesFile); err != nil {
			return fmt.Errorf(T("change.error.input_unreadable"), rulesFile, err)
		}
	}
	return nil
}

func executeChangeApply(ctx context.Context, runner changeRunner, input changeInput, started time.Time) Result {
	var result Result
	if err := withChangeApplyLock(func() {
		result = executeChangeApplyLocked(ctx, runner, input, started)
	}); err != nil {
		return resultFromError("change.apply", started, "state", err)
	}
	return result
}

func executeChangeApplyLocked(ctx context.Context, runner changeRunner, input changeInput, started time.Time) Result {
	probe := "change.apply"
	if pending, err := hasPendingChange(); err != nil {
		return resultFromError(probe, started, "state", err)
	} else if pending {
		return resultFromError(probe, started, "state", errors.New(T("change.error.pending")))
	}
	snapshot, err := prepareChangeSnapshot(ctx, runner, input)
	if err != nil {
		return resultFromError(probe, started, "snapshot", err)
	}
	if err := writeChangeState(input.statePath, snapshot); err != nil {
		return resultFromError(probe, started, "state", err)
	}
	guard := armChangeGuard(ctx, runner, snapshot.UnitName, snapshot.Seconds, input.statePath, input.edcPath)
	if !guard.ArmSucceeded || !guard.IsActive {
		_ = disarmGuard(ctx, runner, snapshot.UnitName)
		_ = markChangeCompleted(input.statePath, snapshot)
		return resultFromError(probe, started, "guard", errors.New(T("change.error.guard_failed")))
	}
	if err := applyChange(ctx, runner, input, snapshot); err != nil {
		return rollbackChangeAfterApplyFailure(ctx, runner, input, snapshot, probe, started, err)
	}
	if snapshot.Kind == changeKindIPTables {
		appliedState, err := runner.saveIPTables(ctx)
		if err != nil {
			return rollbackChangeAfterApplyFailure(ctx, runner, input, snapshot, probe, started, fmt.Errorf("iptables-save after apply: %w", err))
		}
		snapshot.AppliedState = []byte(appliedState)
		if err := writeChangeState(input.statePath, snapshot); err != nil {
			return rollbackChangeAfterApplyFailure(ctx, runner, input, snapshot, probe, started, fmt.Errorf("save applied state: %w", err))
		}
	}
	if input.yes {
		if err := confirmChange(ctx, runner, input.statePath); err != nil {
			return resultFromError(probe, started, "confirm", err)
		}
		return Result{Probe: probe, Status: StatusPass, StartedAt: started.UTC(), DurationMS: time.Since(started).Milliseconds(), Summary: T("change.apply.confirmed", snapshot.Kind)}
	}
	return Result{Probe: probe, Status: StatusPass, StartedAt: started.UTC(), DurationMS: time.Since(started).Milliseconds(), Summary: T("change.apply.pending", snapshot.Kind, snapshot.RunID, snapshot.Seconds), Metrics: map[string]interface{}{"kind": snapshot.Kind, "run_id": snapshot.RunID, "state": input.statePath, "unit": snapshot.UnitName, "seconds": snapshot.Seconds, "confirmed": false}}
}

func rollbackChangeAfterApplyFailure(ctx context.Context, runner changeRunner, input changeInput, snapshot changeSnapshot, probe string, started time.Time, applyErr error) Result {
	if snapshot.Kind == changeKindIPTables && len(snapshot.AppliedState) == 0 {
		if current, err := runner.saveIPTables(ctx); err == nil {
			snapshot.AppliedState = []byte(current)
			_ = writeChangeState(input.statePath, snapshot)
		}
	}
	if rollbackErr := rollbackChange(ctx, runner, snapshot); rollbackErr == nil {
		_ = disarmGuard(ctx, runner, snapshot.UnitName)
		_ = markChangeCompleted(input.statePath, snapshot)
	} else {
		return resultFromError(probe, started, "apply", fmt.Errorf("%w: %v", applyErr, rollbackErr))
	}
	return resultFromError(probe, started, "apply", applyErr)
}

func prepareChangeSnapshot(ctx context.Context, runner changeRunner, input changeInput) (changeSnapshot, error) {
	snapshot := changeSnapshot{SchemaVersion: changeStateSchemaVersion, RunID: input.execID, CreatedAt: time.Now().UTC(), Kind: input.kind, UnitName: changeUnitName(input.execID), Seconds: input.seconds}
	switch input.kind {
	case changeKindAuthorizedKeys:
		content, err := os.ReadFile(input.contentFile)
		if err != nil {
			return changeSnapshot{}, err
		}
		if len(bytesTrimSpace(content)) == 0 || bytesContainsPrivateKey(content) {
			return changeSnapshot{}, errors.New(T("change.error.invalid_authorized_keys"))
		}
		path, err := filepath.Abs(input.path)
		if err != nil {
			return changeSnapshot{}, err
		}
		before, err := readChangeFile(path)
		if err != nil {
			return changeSnapshot{}, err
		}
		snapshot.Path, snapshot.Existed, snapshot.Mode, snapshot.Data = path, before.Existed, before.Mode, before.Data
		snapshot.UID, snapshot.GID = before.UID, before.GID
		if !before.Existed {
			// 새로 만드는 파일은 그 디렉터리 주인의 것으로 둔다. root 소유로 만들면 sshd는 받아들여도
			// 계정 주인이 자기 authorized_keys를 고칠 수 없게 된다.
			info, err := os.Stat(filepath.Dir(path))
			if err != nil {
				return changeSnapshot{}, err
			}
			if snapshot.UID, snapshot.GID, err = fileOwner(info); err != nil {
				return changeSnapshot{}, err
			}
		}
		snapshot.AppliedData = append([]byte(nil), content...)
	case changeKindIPTables:
		rules, err := os.ReadFile(input.rulesFile)
		if err != nil {
			return changeSnapshot{}, err
		}
		if len(bytesTrimSpace(rules)) == 0 {
			return changeSnapshot{}, errors.New(T("change.error.rules_empty"))
		}
		if _, err := runner.runInput(ctx, rules, "iptables-restore", "--test"); err != nil {
			return changeSnapshot{}, fmt.Errorf("%s: %w", T("change.error.rules_invalid"), err)
		}
		output, err := runner.saveIPTables(ctx)
		if err != nil {
			return changeSnapshot{}, fmt.Errorf("iptables-save: %w", err)
		}
		snapshot.Data = []byte(output)
		snapshot.AppliedData = append([]byte(nil), rules...)
	}
	return snapshot, nil
}

type changeFile struct {
	Existed bool
	Mode    uint32
	UID     int
	GID     int
	Data    []byte
}

func (file changeFile) ownedAs(snapshot changeSnapshot) bool {
	return file.UID == snapshot.UID && file.GID == snapshot.GID
}

func fileOwner(info os.FileInfo) (uid, gid int, err error) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, fmt.Errorf("cannot read the owner of %s", info.Name())
	}
	return int(stat.Uid), int(stat.Gid), nil
}

func readChangeFile(path string) (changeFile, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return changeFile{}, nil
	}
	if err != nil {
		return changeFile{}, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return changeFile{}, errors.New(T("change.error.target_not_regular"))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return changeFile{}, err
	}
	uid, gid, err := fileOwner(info)
	if err != nil {
		return changeFile{}, err
	}
	return changeFile{Existed: true, Mode: uint32(info.Mode().Perm()), UID: uid, GID: gid, Data: data}, nil
}

func applyChange(ctx context.Context, runner changeRunner, input changeInput, snapshot changeSnapshot) error {
	switch input.kind {
	case changeKindAuthorizedKeys:
		return writeChangeFile(snapshot.Path, snapshot.AppliedData, snapshot.Mode, snapshot.UID, snapshot.GID)
	case changeKindIPTables:
		if _, err := runner.runInput(ctx, snapshot.AppliedData, "iptables-restore"); err != nil {
			return fmt.Errorf("iptables-restore: %w", err)
		}
		return nil
	default:
		return errors.New(T("change.error.kind"))
	}
}

func rollbackChange(ctx context.Context, runner changeRunner, snapshot changeSnapshot) error {
	switch snapshot.Kind {
	case changeKindAuthorizedKeys:
		current, err := readChangeFile(snapshot.Path)
		if err != nil {
			return err
		}
		if !snapshot.Existed {
			if !current.Existed {
				return nil
			}
			if !bytes.Equal(current.Data, snapshot.AppliedData) || current.Mode != changeAppliedMode(snapshot) || !current.ownedAs(snapshot) {
				return errors.New(T("change.error.rollback_target_changed"))
			}
			if err := os.Remove(snapshot.Path); err != nil && !os.IsNotExist(err) {
				return err
			}
			return nil
		}
		if current.Existed && bytes.Equal(current.Data, snapshot.Data) && current.Mode == snapshot.Mode && current.ownedAs(snapshot) {
			return nil
		}
		if !current.Existed || !bytes.Equal(current.Data, snapshot.AppliedData) || current.Mode != snapshot.Mode || !current.ownedAs(snapshot) {
			return errors.New(T("change.error.rollback_target_changed"))
		}
		if err := writeChangeFile(snapshot.Path, snapshot.Data, snapshot.Mode, snapshot.UID, snapshot.GID); err != nil {
			return err
		}
		current, err = readChangeFile(snapshot.Path)
		if err != nil {
			return err
		}
		if !current.Existed || !bytes.Equal(current.Data, snapshot.Data) || current.Mode != snapshot.Mode || !current.ownedAs(snapshot) {
			return errors.New(T("change.error.rollback_verify"))
		}
		return nil
	case changeKindIPTables:
		current, err := runner.saveIPTables(ctx)
		if err != nil {
			return fmt.Errorf("iptables-save: %w", err)
		}
		if canonicalIPTables(current) == canonicalIPTables(string(snapshot.Data)) {
			return nil
		}
		if len(snapshot.AppliedState) > 0 && canonicalIPTables(current) != canonicalIPTables(string(snapshot.AppliedState)) {
			return errors.New(T("change.error.rollback_target_changed"))
		}
		if _, err := runner.runInput(ctx, iptablesRestoreInput(string(snapshot.Data), current), "iptables-restore"); err != nil {
			return fmt.Errorf("iptables-restore: %w", err)
		}
		current, err = runner.saveIPTables(ctx)
		if err != nil {
			return fmt.Errorf("iptables-save: %w", err)
		}
		if canonicalIPTables(current) != canonicalIPTables(string(snapshot.Data)) {
			return errors.New(T("change.error.rollback_verify"))
		}
		return nil
	default:
		return errors.New(T("change.error.kind"))
	}
}

type iptablesTable struct {
	// policies는 내장 chain의 기본 정책이고, 사용자 chain은 "-"다.
	policies map[string]string
	rules    []string
}

// parseIPTables는 iptables-save 출력을 표로 나눈다. 시각 주석과 chain의 패킷·바이트 카운터는 버린다. 표 밖의 줄은 rest다.
func parseIPTables(text string) (tables map[string]*iptablesTable, rest []string) {
	tables = map[string]*iptablesTable{}
	var table *iptablesTable
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "" || strings.HasPrefix(line, "#"):
		case strings.HasPrefix(line, "*"):
			table = &iptablesTable{policies: map[string]string{}}
			tables[line[1:]] = table
		case table == nil:
			rest = append(rest, line)
		case line == "COMMIT":
			table = nil
		case strings.HasPrefix(line, ":"):
			if fields := strings.Fields(line[1:]); len(fields) >= 2 {
				table.policies[fields[0]] = fields[1]
				continue
			}
			table.rules = append(table.rules, line)
		default:
			table.rules = append(table.rules, line)
		}
	}
	return tables, rest
}

// canonicalIPTables는 iptables-save 출력에서 방화벽의 동작과 무관한 부분을 뺀다. 이 명령은 실행할 때마다 시각
// 주석과 chain의 패킷·바이트 카운터를 새로 적는다. 원문을 그대로 비교하면 규칙이 같아도 늘 다르다고
// 나와, 타이머의 롤백이 모든 호스트에서 외부 변경으로 보고 거부했다(검증 VM에서 재현).
// 한 번 생긴 표는 비워도 출력에 남고 표의 순서도 바뀔 수 있어, 규칙이 없고 정책이 모두 ACCEPT인 표는 없는 표와 같게 본다.
func canonicalIPTables(text string) string {
	tables, lines := parseIPTables(text)
	for _, name := range slices.Sorted(maps.Keys(tables)) {
		table := tables[name]
		var body []string
		for _, chain := range slices.Sorted(maps.Keys(table.policies)) {
			if policy := table.policies[chain]; policy != "ACCEPT" {
				body = append(body, ":"+chain+" "+policy)
			}
		}
		if body = append(body, table.rules...); len(body) > 0 {
			lines = append(append(lines, "*"+name), body...)
		}
	}
	return strings.Join(lines, "\n")
}

// iptablesRestoreInput은 current를 baseline으로 되돌리는 iptables-restore 입력이다. iptables-restore는 입력에 있는
// 표만 바꾼다. baseline에 없던 표는 비우고 정책을 ACCEPT로 되돌리는 구간을 덧붙여야 적용한 규칙이 남지 않는다.
func iptablesRestoreInput(baseline, current string) []byte {
	before, _ := parseIPTables(baseline)
	now, _ := parseIPTables(current)
	var extra strings.Builder
	for _, name := range slices.Sorted(maps.Keys(now)) {
		if before[name] != nil {
			continue
		}
		extra.WriteString("*" + name + "\n")
		for _, chain := range slices.Sorted(maps.Keys(now[name].policies)) {
			if now[name].policies[chain] != "-" {
				extra.WriteString(":" + chain + " ACCEPT [0:0]\n")
			}
		}
		extra.WriteString("COMMIT\n")
	}
	if extra.Len() == 0 {
		return []byte(baseline)
	}
	if baseline != "" && !strings.HasSuffix(baseline, "\n") {
		baseline += "\n"
	}
	return []byte(baseline + extra.String())
}

func changeAppliedMode(snapshot changeSnapshot) uint32 {
	if snapshot.Mode != 0 {
		return snapshot.Mode
	}
	return 0o600
}

// writeChangeFile은 임시 파일에 쓴 뒤 이름을 바꿔 원자적으로 교체한다. 임시 파일은 edc(root)의 것으로
// 생기므로 소유자를 명시해 넘기지 않으면 교체와 롤백 모두 대상을 root 소유로 바꾼다(검증 VM에서 재현).
func writeChangeFile(path string, data []byte, mode uint32, uid, gid int) error {
	if _, err := readChangeFile(path); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".edc-change-*.tmp")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	defer os.Remove(tempPath)
	if mode == 0 {
		mode = 0o600
	}
	if err := temp.Chmod(os.FileMode(mode)); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Chown(uid, gid); err != nil {
		temp.Close()
		return err
	}
	if _, err := temp.Write(data); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(tempPath, path)
}

func runChangeStateCommand(args []string, version, name string) int {
	options := configuredCommon(30 * time.Second)
	set := newFlagSet("change " + name)
	set.SetOutput(os.Stderr)
	bindCommon(set, &options)
	statePath := set.String("state", "", T("change.flag.state"))
	if err := set.Parse(args); err != nil {
		return 2
	}
	if set.NArg() != 0 {
		fmt.Fprintln(os.Stderr, T("cli.error.no_positional", "change "+name))
		return 2
	}
	if *statePath == "" {
		// 무엇을 할지는 이미 정해졌고 어느 변경인지만 고른다. 값은 echo로 남아 다시 칠 수 있다.
		paths, _ := listChangeStateFiles(changeStateDirectory)
		if value, ok := promptStatePath("edc change "+name, paths); ok {
			*statePath = value
		}
	}
	if *statePath == "" {
		fmt.Fprintln(os.Stderr, T("change.error.state_required"))
		return 2
	}
	validatedStatePath, err := validateChangeStatePath(*statePath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	*statePath = validatedStatePath
	if os.Geteuid() != 0 {
		fmt.Fprintln(os.Stderr, T("change.error.root_required"))
		return 3
	}
	runner, supported := newChangeRunner()
	if !supported {
		return emit(options, buildReport(version, time.Now(), nil, []Result{unsupported("change."+name, T("change.skip.linux_only"))}, options.redact))
	}
	started := time.Now()
	ctx, cancel, deadline := probeContext(options.timeout)
	defer cancel()
	defer deadline()
	var commandErr error
	if name == "confirm" {
		commandErr = confirmChange(ctx, runner, *statePath)
	} else {
		commandErr = rollbackState(ctx, runner, *statePath)
	}
	if commandErr != nil {
		return emit(options, buildReport(version, started, nil, []Result{resultFromError("change."+name, started, "change", commandErr)}, options.redact))
	}
	return emit(options, buildReport(version, started, nil, []Result{{Probe: "change." + name, Status: StatusPass, StartedAt: started.UTC(), DurationMS: time.Since(started).Milliseconds(), Summary: T("change." + name + ".done")}}, options.redact))
}

func confirmChange(ctx context.Context, runner changeRunner, statePath string) error {
	return withChangeLock(statePath, func() error {
		snapshot, err := readChangeState(statePath)
		if err != nil {
			return err
		}
		if snapshot.CompletedAt != nil {
			return errors.New(T("change.error.already_completed"))
		}
		if warning := disarmGuard(ctx, runner, snapshot.UnitName); warning != "" {
			// 타이머가 이미 발화했거나 거둬졌으면 systemctl stop이 실패하지만 멈출 것이 없다. 이때까지
			// 막으면 롤백도 확정도 못 하는 대기 상태가 남아 이후 apply가 모두 막힌다. 확정을 거부할
			// 것은 멈추지 못한 타이머가 아직 살아 있어 확정 뒤에도 롤백이 발화할 때뿐이다.
			output, _ := runner.run(ctx, "systemctl", "is-active", snapshot.UnitName+".timer")
			if parseIsActive(output) {
				return errors.New(warning)
			}
		}
		return markChangeCompleted(statePath, snapshot)
	})
}

func rollbackState(ctx context.Context, runner changeRunner, statePath string) error {
	return withChangeLock(statePath, func() error {
		snapshot, err := readChangeState(statePath)
		if err != nil {
			return err
		}
		if snapshot.CompletedAt != nil {
			return errors.New(T("change.error.already_completed"))
		}
		if err := rollbackChange(ctx, runner, snapshot); err != nil {
			return err
		}
		_ = disarmGuard(ctx, runner, snapshot.UnitName)
		return markChangeCompleted(statePath, snapshot)
	})
}

func markChangeCompleted(path string, snapshot changeSnapshot) error {
	completedAt := time.Now().UTC()
	snapshot.CompletedAt = &completedAt
	return writeChangeState(path, snapshot)
}

func armChangeGuard(ctx context.Context, runner changeRunner, unit string, seconds int, statePath, edcPath string) guardProbe {
	_, err := runner.run(ctx, "systemd-run", changeSystemdRunArgs(unit, seconds, statePath, edcPath)...)
	probe := guardProbe{ArmAttempted: true, ArmSucceeded: err == nil}
	if !probe.ArmSucceeded {
		return probe
	}
	output, _ := runner.run(ctx, "systemctl", "is-active", unit+".timer")
	probe.IsActive = parseIsActive(output)
	return probe
}

func changeSystemdRunArgs(unit string, seconds int, statePath, edcPath string) []string {
	return []string{"--collect", fmt.Sprintf("--on-active=%d", seconds), "--timer-property=AccuracySec=1s", "--unit=" + unit, edcPath, "change", "rollback", "--state", statePath}
}

func hasPendingChange() (bool, error) {
	paths, err := listChangeStateFiles(changeStateDirectory)
	if err != nil {
		return false, err
	}
	for _, path := range paths {
		snapshot, err := readChangeState(path)
		if err != nil {
			return false, err
		}
		if snapshot.CompletedAt == nil {
			return true, nil
		}
	}
	return false, nil
}

func runChangeStatus(args []string, version string) int {
	options := configuredCommon(15 * time.Second)
	set := newFlagSet("change status")
	set.SetOutput(os.Stderr)
	bindCommon(set, &options)
	if err := set.Parse(args); err != nil {
		return 2
	}
	if set.NArg() != 0 {
		fmt.Fprintln(os.Stderr, T("cli.error.no_positional", "change status"))
		return 2
	}
	started := time.Now()
	runner, supported := newChangeRunner()
	if !supported {
		return emit(options, buildReport(version, started, nil, []Result{unsupported("change.status", T("change.skip.linux_only"))}, options.redact))
	}
	ctx, cancel, deadline := probeContext(options.timeout)
	defer cancel()
	defer deadline()
	paths, err := listChangeStateFiles(changeStateDirectory)
	if err != nil {
		return emit(options, buildReport(version, started, nil, []Result{resultFromError("change.status", started, "state", err)}, options.redact))
	}
	if len(paths) == 0 {
		return emit(options, buildReport(version, started, nil, []Result{{Probe: "change.status", Status: StatusSkip, StartedAt: started.UTC(), Summary: T("change.status.none")}}, options.redact))
	}
	results := make([]Result, 0, len(paths))
	for _, path := range paths {
		results = append(results, changeStatusForFile(ctx, runner, path))
	}
	return emit(options, buildReport(version, started, nil, results, options.redact))
}

func listChangeStateFiles(directory string) ([]string, error) {
	entries, err := os.ReadDir(directory)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "change-") || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		paths = append(paths, filepath.Join(directory, entry.Name()))
	}
	sort.Strings(paths)
	return paths, nil
}

func validateChangeStatePath(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	name := filepath.Base(absolute)
	if filepath.Dir(absolute) != changeStateDirectory || !strings.HasPrefix(name, "change-") || !strings.HasSuffix(name, ".json") {
		return "", errors.New(T("change.error.state_path"))
	}
	return absolute, nil
}

func changeStatusForFile(ctx context.Context, runner changeRunner, path string) Result {
	started := time.Now()
	snapshot, err := readChangeState(path)
	if err != nil {
		return resultFromError("change.status", started, "state", err)
	}
	status := StatusPass
	var warnings []string
	if snapshot.CompletedAt == nil {
		output, runErr := runner.run(ctx, "systemctl", "is-active", snapshot.UnitName+".timer")
		if runErr != nil || !parseIsActive(output) {
			status = StatusWarn
			warnings = append(warnings, T("change.status.timer_mismatch", snapshot.UnitName))
		}
	}
	remaining := "n/a"
	if snapshot.CompletedAt == nil {
		remaining = time.Until(snapshot.CreatedAt.Add(time.Duration(snapshot.Seconds) * time.Second)).Round(time.Second).String()
	}
	summary := T("change.status.pending", snapshot.Kind, snapshot.RunID)
	if snapshot.CompletedAt != nil {
		summary = T("change.status.completed", snapshot.Kind, snapshot.RunID)
	}
	return Result{Probe: "change.status." + snapshot.RunID, Status: status, StartedAt: started.UTC(), DurationMS: time.Since(started).Milliseconds(), Summary: summary, Metrics: map[string]interface{}{"kind": snapshot.Kind, "run_id": snapshot.RunID, "state": path, "unit": snapshot.UnitName, "remaining": remaining, "completed": snapshot.CompletedAt != nil}, Warnings: warnings}
}

func writeChangeState(path string, snapshot changeSnapshot) error {
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(directory, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(directory, ".change-state-*.tmp")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	defer os.Remove(tempPath)
	if err := temp.Chmod(0o600); err != nil {
		temp.Close()
		return err
	}
	if _, err := temp.Write(data); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(tempPath, path)
}

func readChangeState(path string) (changeSnapshot, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return changeSnapshot{}, err
	}
	var snapshot changeSnapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return changeSnapshot{}, err
	}
	if snapshot.SchemaVersion != changeStateSchemaVersion || snapshot.RunID == "" || snapshot.UnitName != changeUnitName(snapshot.RunID) || snapshot.CreatedAt.IsZero() || snapshot.Seconds < changeMinSeconds || snapshot.Seconds > changeMaxSeconds {
		return changeSnapshot{}, errors.New(T("change.error.invalid_state"))
	}
	if _, ok := normalizeChangeKind(snapshot.Kind); !ok {
		return changeSnapshot{}, errors.New(T("change.error.invalid_state"))
	}
	if snapshot.Kind == changeKindAuthorizedKeys && (!filepath.IsAbs(snapshot.Path) || (filepath.Base(snapshot.Path) != "authorized_keys" && filepath.Base(snapshot.Path) != "authorized_keys2") || len(snapshot.AppliedData) == 0) {
		return changeSnapshot{}, errors.New(T("change.error.invalid_state"))
	}
	// 규칙이 없던 호스트의 Data는 빈 문자열이다. 항목이 아예 없는 상태만 거부한다.
	if snapshot.Kind == changeKindIPTables && (snapshot.Data == nil || len(snapshot.AppliedData) == 0) {
		return changeSnapshot{}, errors.New(T("change.error.invalid_state"))
	}
	return snapshot, nil
}

func withChangeLock(statePath string, action func() error) error {
	return withChangeFileLock(statePath+".lock", action)
}

func withChangeApplyLock(action func()) error {
	return withChangeFileLock(filepath.Join(changeStateDirectory, "change-apply.lock"), func() error {
		action()
		return nil
	})
}

func withChangeFileLock(lockPath string, action func() error) error {
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		return err
	}
	if err := os.Chmod(filepath.Dir(lockPath), 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(lockPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("%s: %w", T("change.error.locked"), err)
	}
	defer func() {
		lock.Close()
		_ = os.Remove(lockPath)
	}()
	return action()
}

func bytesTrimSpace(value []byte) []byte { return []byte(strings.TrimSpace(string(value))) }

func bytesContainsPrivateKey(value []byte) bool {
	text := string(value)
	return strings.Contains(text, "PRIVATE KEY")
}
