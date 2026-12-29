package edc

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"modernc.org/sqlite"
)

const historyApplicationID = 0x45444348

// historySchemaVersion은 기존 표의 형식이다. 스냅샷 표는 표를 더하기만 하고 기존 표를 바꾸지 않으므로 버전을 올리지 않는다.
// 올리면 버전 1만 여는 이전 edc가 같은 DB를 열지 못해, cron의 이전 top -w가 새 snapshot -w 뒤로 계속 실패한다.
const historySchemaVersion = 1
const historyQueueSize = 16

// historyIndexBacklogLimit은 step index를 만드는 동안 메모리에 두는 sample payload의 합이다. 넘으면 index보다 기록을 앞세운다.
// 모은 sample은 한 번에 쓰고 그동안 queue를 비우지 못하므로, 가장 짧은 기록 간격에서 queue가 차기 전에 쓸 수 있는 크기로 둔다.
const historyIndexBacklogLimit = 4 << 20
const historyBusyTimeout = 2 * time.Second

func defaultHistoryPath() (string, error) {
	home, _ := os.UserHomeDir()
	path := defaultHistoryPathFor(runtime.GOOS, home, os.Getenv("XDG_STATE_HOME"))
	if path == "" {
		return "", fmt.Errorf("%s", T("history.error.default_path"))
	}
	return path, nil
}

func defaultHistoryPathFor(goos, home, stateHome string) string {
	if filepath.IsAbs(stateHome) {
		return filepath.Join(stateHome, "edc", "history.db")
	}
	if home == "" {
		return ""
	}
	if goos == "darwin" {
		return filepath.Join(home, "Library", "Application Support", "edc", "history.db")
	}
	return filepath.Join(home, ".local", "state", "edc", "history.db")
}

type historyMetric struct {
	name  string
	field int
	kind  reflect.Kind
}

func historyMetrics(value any, names []string) []historyMetric {
	typeOf := reflect.TypeOf(value)
	var metrics []historyMetric
	for index := 0; index < typeOf.NumField(); index++ {
		field := typeOf.Field(index)
		name := strings.Split(field.Tag.Get("json"), ",")[0]
		if !slices.Contains(names, name) {
			continue
		}
		kind := field.Type.Kind()
		if kind == reflect.Pointer {
			kind = field.Type.Elem().Kind()
		}
		if kind == reflect.Float64 || kind == reflect.Int || kind == reflect.Uint64 {
			metrics = append(metrics, historyMetric{name, index, kind})
		}
	}
	return metrics
}

var historyHostMetrics = append(historyMetrics(topSample{}, strings.Fields(`
cores net_in_bytes_per_s net_out_bytes_per_s packets_in_per_s packets_out_per_s
network_errors_per_s network_drops_per_s load1 cpu_user_pct cpu_system_pct cpu_iowait_pct
disk_read_bytes_per_s disk_write_bytes_per_s disk_iops disk_await_ms disk_busy_pct
psi_cpu_some_avg10_pct psi_memory_some_avg10_pct psi_io_some_avg10_pct memory_pct swap_out_bytes_per_s
swap_used_bytes swap_total_bytes compressor_bytes procs_created_per_s
cpu_throttle_pct temp_c gpu_busy_pct
`)), historyMetric{name: "cpu_pct", field: -1, kind: reflect.Float64})

// historyAddedTopColumns는 버전 1의 top_samples 뒤에 더한 지표다. 버전을 올리면 이전 edc가 DB를 열지 못하므로
// 쓰기로 열 때 column을 더하기만 한다. 읽기로 연 이전 DB에는 없을 수 있다.
var historyAddedTopColumns = []string{"swap_used_bytes", "swap_total_bytes", "compressor_bytes", "procs_created_per_s", "cpu_throttle_pct", "temp_c", "gpu_busy_pct"}
var historyProcessMetrics = historyMetrics(topProcessSample{}, strings.Fields(`
pid cpu_pct rss_bytes memory_bytes threads fds disk_read_bytes_per_s disk_write_bytes_per_s
`))

func historyMetricColumns(metrics []historyMetric) string {
	var columns []string
	for _, metric := range metrics {
		kind := "INTEGER"
		if metric.kind == reflect.Float64 {
			kind = "REAL"
		}
		columns = append(columns, metric.name+" "+kind)
	}
	return strings.Join(columns, ", ")
}

func historyMetricNames(metrics []historyMetric) []string {
	names := make([]string, 0, len(metrics))
	for _, metric := range metrics {
		names = append(names, metric.name)
	}
	return names
}

func historyMetricSupported(sample topSample, name string) bool {
	switch name {
	case "network_errors_per_s", "network_drops_per_s":
		return sample.NetHealth
	case "disk_iops", "disk_await_ms":
		return sample.DiskHealth
	case "disk_busy_pct":
		return sample.DiskBusyOK
	case "psi_cpu_some_avg10_pct", "psi_memory_some_avg10_pct", "psi_io_some_avg10_pct":
		return sample.PSIValid
	}
	return true
}

func historyMetricValues(value any, metrics []historyMetric, supported func(string) bool) []any {
	values := make([]any, 0, len(metrics))
	reflected := reflect.ValueOf(value)
	for _, metric := range metrics {
		if supported != nil && !supported(metric.name) {
			values = append(values, nil)
			continue
		}
		if metric.field == -1 {
			sample := value.(topSample)
			values = append(values, roundTopValue(sample.CPUUser+sample.CPUSystem))
			continue
		}
		field := reflected.Field(metric.field)
		if field.Kind() == reflect.Pointer {
			if field.IsNil() {
				values = append(values, nil)
				continue
			}
			field = field.Elem()
		}
		if metric.kind == reflect.Float64 {
			values = append(values, field.Float())
		} else if metric.kind == reflect.Uint64 {
			values = append(values, field.Uint())
		} else {
			values = append(values, field.Int())
		}
	}
	return values
}

type historyTopSample struct {
	topSample
	RunID             string     `json:"run_id"`
	System            string     `json:"system,omitempty"`
	WindowS           float64    `json:"window_s"`
	ProcessFilter     string     `json:"process_filter"`
	ProcessesValid    bool       `json:"processes_valid"`
	ProcessObservedAt *time.Time `json:"process_observed_at,omitempty"`
	CoreCPU           []float64  `json:"core_cpu_pct,omitempty"`
	CPU               float64    `json:"cpu_pct"`
	NetworkValid      bool       `json:"network_valid"`
	DiskValid         bool       `json:"disk_valid"`
	SwapValid         bool       `json:"swap_valid"`
	sampleID          int64
}

func newHistoryTopSample(details hostDetails, previous resourceSnapshot, snapshot resourceSnapshot, rate resourceRate, filter string) historyTopSample {
	sample := historyTopSample{
		topSample: newTopSample(details, snapshot.TakenAt, rate),
		System:    details.System,
		WindowS:   snapshot.TakenAt.Sub(previous.TakenAt).Seconds(), ProcessFilter: filter,
		ProcessesValid: snapshot.ProcessesValid, CoreCPU: append([]float64(nil), rate.CoreCPU...),
		NetworkValid: !previous.NetMissing && !snapshot.NetMissing,
		DiskValid:    !previous.DiskMissing && !snapshot.DiskMissing,
		SwapValid:    !previous.SwapMissing && !snapshot.SwapMissing,
	}
	sample.CPU = roundTopValue(sample.CPUUser + sample.CPUSystem)
	if snapshot.ProcessesValid {
		sample.Processes = newTopProcessSamples(snapshot.Processes)
		for index, process := range snapshot.Processes {
			if !process.Started.IsZero() {
				started := process.Started.UTC()
				(*sample.Processes)[index].Started = &started
			}
			// 수집하지 않은 limits는 OS마다 같은 문구라 process 행 payload의 2/3를 차지했다.
			if process.Limits == nil {
				(*sample.Processes)[index].Limits = nil
			}
		}
		if filter != "" {
			sample.ProcessTotal = newTopProcessTotalSample(snapshot.ProcessTotal)
		}
		if !snapshot.ProcessesAt.IsZero() {
			at := snapshot.ProcessesAt.UTC()
			sample.ProcessObservedAt = &at
		}
	}
	return sample
}

func openHistoryDB(path string, write bool) (*sql.DB, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if path == "" || path == "-" {
		return nil, fmt.Errorf("%s", T("history.error.path"))
	}
	info, err := os.Stat(absolute)
	if write && errors.Is(err, os.ErrNotExist) {
		file, createErr := os.OpenFile(absolute, os.O_RDWR|os.O_CREATE|os.O_EXCL|syscall.O_NONBLOCK, 0o600)
		if errors.Is(createErr, os.ErrExist) {
			info, err = os.Stat(absolute)
		} else if createErr != nil {
			return nil, createErr
		} else {
			info, err = file.Stat()
			err = errors.Join(err, file.Close())
		}
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s", T("history.error.regular"))
	}
	mode := "ro"
	if write {
		mode = "rw"
	}
	uri := url.URL{Scheme: "file", Path: absolute}
	query := url.Values{"mode": {mode}, "_pragma": {fmt.Sprintf("busy_timeout(%d)", historyBusyTimeout.Milliseconds()), "foreign_keys(1)"}}
	if !write {
		query.Add("_pragma", "query_only(1)")
	}
	uri.RawQuery = query.Encode()
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := initializeHistoryDB(db, write); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func initializeHistoryDB(db *sql.DB, write bool) error {
	var application, version, tables int
	if err := db.QueryRow("PRAGMA application_id").Scan(&application); err != nil {
		return err
	}
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if application == historyApplicationID && version == historySchemaVersion {
		// 읽기는 스냅샷 표가 없는 DB도 그대로 읽는다. 쓰기로 열 때만 없는 표를 더한다.
		if !write {
			return nil
		}
		if err := historyUpgrade(db); err != nil {
			return err
		}
		return historyEnableWAL(db)
	}
	if application != 0 || version != 0 || !write {
		return fmt.Errorf("%s", T("history.error.schema"))
	}
	if err := db.QueryRow("SELECT count(*) FROM sqlite_schema WHERE name NOT LIKE 'sqlite_%'").Scan(&tables); err != nil {
		return err
	}
	if tables != 0 {
		return fmt.Errorf("%s", T("history.error.schema"))
	}
	statements := append(historyV1Statements(), historySnapshotStatements()...)
	statements = append(statements, historyStepIndexStatement(), fmt.Sprintf("PRAGMA application_id=%d", historyApplicationID))
	if err := historyMigrate(db, statements); err != nil {
		return err
	}
	return historyEnableWAL(db)
}

// historyUpgrade는 이전 edc가 만든 DB에 없는 표, index, column을 쓰기 잠금을 먼저 잡은 transaction 하나로 더한다. commit마다
// fsync하므로, 단계마다 commit하면 여러 writer가 동시에 처음 열 때 늦은 쪽이 그 commit을 모두 기다리다 디스크가 느리면 busy_timeout을
// 넘긴다. 잠금을 기다리는 동안 다른 writer가 이미 더했으면 IF NOT EXISTS와 duplicate column name이 아무것도 쓰지 않아, 늦은 쪽의
// commit은 fsync하지 않는다. 빠진 것이 없으면 잠금을 잡지 않으므로, 다른 writer가 기록하는 중에도 연다.
func historyUpgrade(db *sql.DB) (err error) {
	statements, err := historyUpgradeStatements(db)
	if err != nil || len(statements) == 0 {
		return err
	}
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			conn.ExecContext(ctx, "ROLLBACK")
		}
	}()
	for _, statement := range statements {
		if _, err := conn.ExecContext(ctx, statement); err != nil && !strings.Contains(err.Error(), "duplicate column name") {
			return err
		}
	}
	_, err = conn.ExecContext(ctx, "COMMIT")
	return err
}

func historyUpgradeStatements(db *sql.DB) ([]string, error) {
	var statements []string
	has, err := historyHasSnapshots(db)
	if err != nil {
		return nil, err
	}
	if !has {
		statements = historySnapshotStatements()
	} else {
		has, err := historyHasOverviewIndexes(db)
		if err != nil {
			return nil, err
		}
		if !has {
			statements = historyOverviewIndexStatements()
		}
	}
	if !historyHasProcessMemoryColumn(db) {
		statements = append(statements, "ALTER TABLE top_process_samples ADD COLUMN memory_bytes INTEGER")
	}
	columns, err := historyTableColumns(db, "top_samples")
	if err != nil {
		return nil, err
	}
	types := map[string]string{}
	for _, definition := range strings.Split(historyMetricColumns(historyHostMetrics), ", ") {
		name, kind, _ := strings.Cut(definition, " ")
		types[name] = kind
	}
	for _, column := range historyAddedTopColumns {
		if !columns[column] {
			statements = append(statements, "ALTER TABLE top_samples ADD COLUMN "+column+" "+types[column])
		}
	}
	return statements, nil
}

// historyMigrate는 statements를 한 transaction으로 실행하고 user_version을 현재 버전으로 둔다. 중간에 실패하면 아무것도 남지 않는다.
func historyMigrate(db *sql.DB, statements []string) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, statement := range append(statements, fmt.Sprintf("PRAGMA user_version=%d", historySchemaVersion)) {
		if _, err := tx.Exec(statement); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// historyV1Statements는 버전 1의 표다. 이미 기록된 DB와 같아야 하므로 바꾸지 않는다.
func historyV1Statements() []string {
	return []string{
		`CREATE TABLE runs (id TEXT PRIMARY KEY, command TEXT NOT NULL, hostname TEXT NOT NULL, started_ns INTEGER NOT NULL, ended_ns INTEGER, status TEXT NOT NULL, sample_count INTEGER NOT NULL DEFAULT 0, payload TEXT NOT NULL)`,
		`CREATE TABLE top_samples (id INTEGER PRIMARY KEY, run_id TEXT NOT NULL REFERENCES runs(id), time_ns INTEGER NOT NULL, payload TEXT NOT NULL, ` + historyMetricColumns(historyHostMetrics) + `)`,
		`CREATE TABLE top_process_samples (id INTEGER PRIMARY KEY, sample_id INTEGER NOT NULL REFERENCES top_samples(id), run_id TEXT NOT NULL REFERENCES runs(id), time_ns INTEGER NOT NULL, started TEXT, command TEXT NOT NULL, command_folded TEXT NOT NULL, payload TEXT NOT NULL, ` + historyMetricColumns(historyProcessMetrics) + `)`,
		`CREATE INDEX runs_time ON runs(started_ns DESC)`,
		`CREATE INDEX top_time ON top_samples(time_ns DESC, id DESC)`,
		`CREATE INDEX top_run_time ON top_samples(run_id, time_ns DESC, id DESC)`,
		`CREATE INDEX process_time ON top_process_samples(time_ns DESC, id DESC)`,
		`CREATE INDEX process_run_time ON top_process_samples(run_id, time_ns DESC, id DESC)`,
		`CREATE INDEX process_identity ON top_process_samples(pid, started, time_ns DESC)`,
	}
}

// historySnapshotStatements는 스냅샷 표다. snapshot_results는 결과 원본이라 보고서를 다시 만들 수 있고, snapshot_metrics는
// 결과의 숫자 지표를 probe와 키로 펼친 값, du_dirs는 du.scan이 남긴 큰 디렉터리다.
func historySnapshotStatements() []string {
	return append([]string{
		`CREATE TABLE IF NOT EXISTS snapshot_results (id INTEGER PRIMARY KEY, run_id TEXT NOT NULL REFERENCES runs(id), time_ns INTEGER NOT NULL, probe TEXT NOT NULL, status TEXT NOT NULL, payload TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS snapshot_metrics (id INTEGER PRIMARY KEY, run_id TEXT NOT NULL REFERENCES runs(id), time_ns INTEGER NOT NULL, probe TEXT NOT NULL, key TEXT NOT NULL, value REAL NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS du_dirs (id INTEGER PRIMARY KEY, run_id TEXT NOT NULL REFERENCES runs(id), time_ns INTEGER NOT NULL, root TEXT NOT NULL, path TEXT NOT NULL, bytes INTEGER NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS snapshot_results_run ON snapshot_results(run_id, id)`,
		`CREATE INDEX IF NOT EXISTS snapshot_metrics_series ON snapshot_metrics(probe, key, time_ns)`,
		`CREATE INDEX IF NOT EXISTS du_dirs_series ON du_dirs(root, path, time_ns)`,
	}, historyOverviewIndexStatements()...)
}

func historyOverviewIndexStatements() []string {
	return []string{
		`CREATE INDEX IF NOT EXISTS snapshot_metrics_run_time ON snapshot_metrics(run_id, time_ns)`,
		`CREATE INDEX IF NOT EXISTS du_dirs_run_time ON du_dirs(run_id, time_ns)`,
		`CREATE INDEX IF NOT EXISTS process_sample ON top_process_samples(sample_id)`,
	}
}

// historyStepIndexStatement의 index는 serve의 step 조회가 읽는 지표를 모두 담는다. 없으면 표본마다 수 KB인 payload 행을 읽어, 캐시에 없는
// 7일 기록이 10초를 넘긴다. 이전 DB에 만들 때도 그 행을 모두 읽으므로, historyUpgrade가 아니라 serve의 addStepIndex가 만든다.
func historyStepIndexStatement() string {
	return "CREATE INDEX IF NOT EXISTS top_time_metrics ON top_samples(time_ns, run_id, " + strings.Join(topServeStepMetrics, ", ") + ")"
}

func historyHasProcessMemoryColumn(db *sql.DB) bool {
	rows, err := db.Query("PRAGMA table_info(top_process_samples)")
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, kind string
		var notNull, primary int
		var value any
		if rows.Scan(&cid, &name, &kind, &notNull, &value, &primary) == nil && name == "memory_bytes" {
			return true
		}
	}
	return false
}

// historyTopColumnMissing은 읽기로 연 이전 DB에 이 지표의 column이 아직 없는지다. 없으면 그 지표의 기록도 없다.
func historyTopColumnMissing(db *sql.DB, metric string) bool {
	if !slices.Contains(historyAddedTopColumns, metric) {
		return false
	}
	columns, err := historyTableColumns(db, "top_samples")
	return err == nil && !columns[metric]
}

func historyTableColumns(db *sql.DB, table string) (map[string]bool, error) {
	rows, err := db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns := map[string]bool{}
	for rows.Next() {
		var cid, notNull, primary int
		var name, kind string
		var value any
		if err := rows.Scan(&cid, &name, &kind, &notNull, &value, &primary); err != nil {
			return nil, err
		}
		columns[name] = true
	}
	return columns, rows.Err()
}

func historyHasOverviewIndexes(db *sql.DB) (bool, error) {
	for _, name := range []string{"snapshot_metrics_run_time", "du_dirs_run_time", "process_sample"} {
		var found int
		if err := db.QueryRow(`SELECT count(*) FROM sqlite_schema WHERE type='index' AND name=?`, name).Scan(&found); err != nil {
			return false, err
		}
		if found == 0 {
			return false, nil
		}
	}
	return true, nil
}

func historyEnableWAL(db *sql.DB) error {
	var mode string
	// WAL로 바꾸는 pragma는 읽기 transaction을 쓰기로 올리므로, 다른 writer가 동시에 바꾸고 있으면 SQLite가 busy_timeout을 기다리지
	// 않고 바로 SQLITE_BUSY를 낸다. 한쪽이 바꾸고 나면 pragma는 아무것도 쓰지 않으므로 busy_timeout 동안 다시 시도한다.
	deadline := time.Now().Add(historyBusyTimeout)
	for {
		err := db.QueryRow("PRAGMA journal_mode=WAL").Scan(&mode)
		var sqliteErr *sqlite.Error
		if err == nil {
			break
		}
		if !errors.As(err, &sqliteErr) || sqliteErr.Code()&0xff != sqliteBusy || time.Now().After(deadline) {
			return err
		}
		time.Sleep(10 * time.Millisecond)
	}
	if mode != "wal" {
		return fmt.Errorf("%s", T("history.error.wal"))
	}
	_, err := db.Exec("PRAGMA synchronous=FULL")
	return err
}

type historyRun struct {
	ID          string     `json:"run_id"`
	Command     string     `json:"command"`
	Hostname    string     `json:"hostname"`
	StartedAt   time.Time  `json:"started_at"`
	EndedAt     *time.Time `json:"ended_at,omitempty"`
	Status      string     `json:"status"`
	SampleCount int        `json:"sample_count"`
	Version     string     `json:"version"`
	System      string     `json:"system"`
	OS          string     `json:"os"`
	Cores       int        `json:"cores"`
	MemoryTotal uint64     `json:"memory_total_bytes"`
	IntervalS   float64    `json:"interval_s"`
	Process     string     `json:"process_filter"`
	// Interfaces는 net 값에 더한 interface다. 비었으면 loopback을 뺀 모든 interface다.
	Interfaces string `json:"interface_filter,omitempty"`
	Detail     bool   `json:"detail"`
	// Trigger는 edc top --auto-record가 연 run의 이유다. 사람이 w나 -w로 연 run은 비어 있다.
	Trigger string `json:"trigger,omitempty"`
	// Source는 run을 연 쪽이다. edc top serve가 연 run만 값이 있고, serve의 보존 정리는 그 run만 지운다.
	Source string `json:"source,omitempty"`
	// ProcessLimit은 sample마다 CPU와 memory 순위에서 각각 남긴 process 수다. 없으면 목록을 줄이지 않았고, 0이면 process를 남기지 않았다.
	ProcessLimit *int `json:"process_limit,omitempty"`
	// Since, DuPaths, Report는 스냅샷 실행에만 있다. Report는 결과를 뺀 보고서이고 결과는 snapshot_results에 있다.
	Since   string          `json:"since,omitempty"`
	DuPaths []string        `json:"du_paths,omitempty"`
	Report  json.RawMessage `json:"report,omitempty"`
}

type topRecorder struct {
	automatic bool
	summary   topRecordingSummary
	db        *sql.DB
	runID     string
	queue     chan []byte
	stepIndex chan struct{}
	done      chan struct{}
	failed    chan struct{}
	mutex     sync.Mutex
	err       error
	finish    sync.Once
	closeErr  error
}

func newTopRecorder(path, version string, details hostDetails, interval time.Duration, filter, interfaces string, detail bool) (*topRecorder, error) {
	return newTriggeredTopRecorder(path, version, details, interval, filter, interfaces, detail, "", nil, historyRunOrigin{})
}

const historySourceServe = "serve"

// historyRunOrigin은 run을 연 쪽이 payload에 남기는 표식이다. 빈 값은 edc top이 연 run이다.
type historyRunOrigin struct {
	source       string
	processLimit *int
}

// newTriggeredTopRecorder는 trigger가 걸리기 전 backlog를 먼저 쓰는 run을 연다. backlog는 queue를 거치지 않는다.
// queue는 historyQueueSize칸이라 몇 분치 sample을 한 번에 넣으면 넘쳐 기록이 실패한다.
func newTriggeredTopRecorder(path, version string, details hostDetails, interval time.Duration, filter, interfaces string, detail bool, trigger string, backlog []historyTopSample, origin historyRunOrigin) (*topRecorder, error) {
	db, err := openHistoryDB(path, true)
	if err != nil {
		return nil, err
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		db.Close()
		return nil, err
	}
	started := time.Now().UTC()
	if len(backlog) > 0 {
		// 잠자기에서 깬 직후의 sample은 구간이 몇 시간일 수 있어 interval보다 길게 거슬러 올라가지 않는다.
		first := backlog[0]
		started = first.Time.Add(-min(time.Duration(first.WindowS*float64(time.Second)), interval)).UTC()
	}
	run := historyRun{ID: runID(started), Command: "top", Hostname: details.Hostname, StartedAt: started,
		Status: "unfinished", Version: version, System: details.System, OS: details.OS,
		Cores: details.Cores, MemoryTotal: details.MemoryTotal, IntervalS: interval.Seconds(), Process: filter, Interfaces: interfaces, Detail: detail, Trigger: trigger, Source: origin.source, ProcessLimit: origin.processLimit}
	pending := make([][]byte, 0, len(backlog))
	for _, sample := range backlog {
		sample.RunID = run.ID
		payload, err := json.Marshal(sample)
		if err != nil {
			db.Close()
			return nil, err
		}
		pending = append(pending, payload)
	}
	payload, err := json.Marshal(run)
	if err == nil {
		_, err = db.Exec("INSERT INTO runs(id, command, hostname, started_ns, status, payload) VALUES (?, ?, ?, ?, ?, ?)", run.ID, run.Command, run.Hostname, started.UnixNano(), run.Status, string(payload))
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	recorder := &topRecorder{automatic: trigger != "", summary: topRecordingSummary{runID: run.ID, path: absolute, trigger: trigger, started: run.StartedAt}, db: db, runID: run.ID, queue: make(chan []byte, historyQueueSize), stepIndex: make(chan struct{}, 1), done: make(chan struct{}), failed: make(chan struct{})}
	go recorder.writeLoop(pending)
	return recorder, nil
}

func (recorder *topRecorder) Err() error {
	recorder.mutex.Lock()
	defer recorder.mutex.Unlock()
	return recorder.err
}

func (recorder *topRecorder) fail(err error) {
	recorder.mutex.Lock()
	defer recorder.mutex.Unlock()
	if recorder.err == nil {
		recorder.err = err
		close(recorder.failed)
	}
}

func (recorder *topRecorder) Record(sample historyTopSample) error {
	if err := recorder.Err(); err != nil {
		return err
	}
	sample.RunID = recorder.runID
	payload, err := json.Marshal(sample)
	if err != nil {
		recorder.fail(err)
		return err
	}
	select {
	case recorder.queue <- payload:
		return recorder.Err()
	default:
		err := fmt.Errorf("%s", T("history.error.queue"))
		recorder.fail(err)
		return err
	}
}

func (recorder *topRecorder) writeLoop(backlog [][]byte) {
	defer close(recorder.done)
	if err := recorder.writeSamples(backlog); err != nil {
		recorder.fail(err)
		return
	}
	for {
		var pending [][]byte
		var err error
		open := true
		select {
		case <-recorder.stepIndex:
			pending, open, err = recorder.buildStepIndex()
		case payload, ok := <-recorder.queue:
			if !ok {
				return
			}
			pending = [][]byte{payload}
		}
		if recorder.Err() != nil {
			return
		}
		if err == nil {
			err = recorder.writeSamples(pending)
		}
		if err != nil {
			recorder.fail(err)
			return
		}
		if !open {
			return
		}
	}
}

// addStepIndex는 이전 edc가 만든 DB에 step 조회용 index를 더하도록 맡기고 바로 돌아온다.
func (recorder *topRecorder) addStepIndex() {
	select {
	case recorder.stepIndex <- struct{}{}:
	default:
	}
}

// buildStepIndex는 index를 만드는 동안 queue를 비워 그 sample을 돌려준다. DB가 수 GB면 수십 초가 걸려, 그대로 두면 queue가 넘쳐 기록이
// 실패한다. 그 사이 recorder를 닫으면 만들기를 그만두고 open으로 false를 준다. 모은 sample이 historyIndexBacklogLimit에 닿아도 그만두고
// 기록을 이어 간다. 그만둔 index는 다음 run을 열 때 다시 만든다.
func (recorder *topRecorder) buildStepIndex() (pending [][]byte, open bool, err error) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	built := make(chan error, 1)
	go func() {
		_, err := recorder.db.ExecContext(ctx, historyStepIndexStatement())
		built <- err
	}()
	size := 0
	for {
		select {
		case err := <-built:
			return pending, true, err
		case payload, ok := <-recorder.queue:
			if !ok {
				cancel()
				<-built
				return pending, false, nil
			}
			pending = append(pending, payload)
			if size += len(payload); size >= historyIndexBacklogLimit {
				cancel()
				if err := <-built; err != nil {
					fmt.Fprintln(os.Stderr, T("history.error.step_index", err))
				}
				return pending, true, nil
			}
		}
	}
}

func historyInsert(table string, columns []string) string {
	return "INSERT INTO " + table + "(" + strings.Join(columns, ", ") + ") VALUES (" + strings.TrimSuffix(strings.Repeat("?,", len(columns)), ",") + ")"
}

// writeSamples는 payload를 한 transaction으로 쓴다. backlog를 sample마다 commit하면 fsync가 수백 번 일어나고,
// 그동안 queue가 넘친다.
func (recorder *topRecorder) writeSamples(payloads [][]byte) error {
	if len(payloads) == 0 {
		return nil
	}
	tx, err := recorder.db.BeginTx(context.Background(), nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	summary := recorder.summary
	for _, payload := range payloads {
		var sample historyTopSample
		if err := json.Unmarshal(payload, &sample); err != nil {
			return err
		}
		summary = summary.observe(sample)
		if err := recorder.writeSample(tx, payload); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	recorder.summary = summary
	return nil
}

func (recorder *topRecorder) writeSample(tx *sql.Tx, payload []byte) error {
	var sample historyTopSample
	if err := json.Unmarshal(payload, &sample); err != nil {
		return err
	}
	// process는 top_process_samples에 한 행씩 남는다. top_samples payload에 같은 목록을 다시 넣으면 기록이 두 배 가까이 된다.
	stored := sample
	stored.Processes = nil
	samplePayload, err := json.Marshal(stored)
	if err != nil {
		return err
	}
	columns := append([]string{"run_id", "time_ns", "payload"}, historyMetricNames(historyHostMetrics)...)
	values := append([]any{recorder.runID, sample.Time.UnixNano(), string(samplePayload)}, historyMetricValues(sample.topSample, historyHostMetrics, sample.metricSupported)...)
	result, err := tx.Exec(historyInsert("top_samples", columns), values...)
	if err != nil {
		return err
	}
	id, err := result.LastInsertId()
	if err != nil {
		return err
	}
	if sample.Processes != nil {
		for _, process := range *sample.Processes {
			data, err := json.Marshal(historyProcessPayload{PPID: process.PPID, CWD: process.CWD, Limits: process.Limits, EBPF: process.EBPF})
			if err != nil {
				return err
			}
			var started any
			if process.Started != nil {
				started = process.Started.Format(time.RFC3339Nano)
			}
			columns := append([]string{"sample_id", "run_id", "time_ns", "started", "command", "command_folded", "payload"}, historyMetricNames(historyProcessMetrics)...)
			values := append([]any{id, recorder.runID, sample.Time.UnixNano(), started, process.Command, strings.ToLower(process.Command), string(data)}, historyMetricValues(process, historyProcessMetrics, func(name string) bool {
				return (name != "threads" || process.Threads != 0) && (name != "fds" || process.FDs != 0)
			})...)
			if _, err := tx.Exec(historyInsert("top_process_samples", columns), values...); err != nil {
				return err
			}
		}
	}
	_, err = tx.Exec("UPDATE runs SET sample_count=sample_count+1 WHERE id=?", recorder.runID)
	return err
}

func (recorder *topRecorder) Close(status string) error {
	recorder.finish.Do(func() {
		close(recorder.queue)
		<-recorder.done
		if recorder.Err() != nil {
			status = "error"
		}
		_, finishErr := recorder.db.Exec("UPDATE runs SET ended_ns=?, status=? WHERE id=?", time.Now().UTC().UnixNano(), status, recorder.runID)
		recorder.closeErr = errors.Join(recorder.Err(), finishErr, recorder.db.Close())
	})
	return recorder.closeErr
}

func historyFinite(value float64) bool { return !math.IsNaN(value) && !math.IsInf(value, 0) }

// historyProcessPayload는 top_process_samples의 column에 없는 값이다. column에 있는 값까지 payload에 다시 넣으면 DB가
// 약 1.4배로 커진다.
type historyProcessPayload struct {
	PPID   int               `json:"ppid,omitempty"`
	CWD    string            `json:"cwd,omitempty"`
	Limits *topProcessLimits `json:"limits,omitempty"`
	EBPF   *topProbeSample   `json:"ebpf,omitempty"`
}

// historyProcessJSON은 process 행 하나를 topProcessSample의 JSON으로 되돌리는 SQL 식이다. 이전 edc가 쓴 행은 payload에 모든 값이
// 있고 json_patch가 그 값을 우선한다. 읽기로 연 이전 DB에는 memory_bytes column이 없을 수 있어 그때는 뺀다.
func historyProcessJSON(alias string, memoryMissing bool) string {
	fields := []string{"'started', " + alias + ".started", "'command', " + alias + ".command"}
	for _, name := range historyMetricNames(historyProcessMetrics) {
		if name == "memory_bytes" && memoryMissing {
			continue
		}
		fields = append(fields, "'"+name+"', "+alias+"."+name)
	}
	return "json_patch(json_object(" + strings.Join(fields, ", ") + "), " + alias + ".payload)"
}

// historyStoredProcessesColumn은 sample의 process 행을 기록 순서대로 JSON 배열 하나로 읽는다. top_samples payload에는
// process 목록을 다시 넣지 않으므로 history top --json이 같은 목록을 내려면 여기서 붙인다. 한 query로 읽어야 연결이
// 하나뿐인 DB에서 행을 읽는 도중에 다른 query를 기다리지 않는다.
func historyStoredProcessesColumn(memoryMissing bool) string {
	return "(SELECT json_group_array(json(process)) FROM (SELECT " + historyProcessJSON("p", memoryMissing) + " AS process FROM top_process_samples p WHERE p.sample_id = top_samples.id ORDER BY p.id))"
}

// attachStoredProcesses는 process 목록을 읽은 sample에 행으로 남은 목록을 붙인다. 맞은 process가 없으면 빈 배열이고,
// 목록을 읽지 못한 sample에는 붙이지 않는다. 이전 기록처럼 payload에 이미 목록이 있으면 그대로 둔다.
func (sample *historyTopSample) attachStoredProcesses(stored sql.NullString) error {
	if !stored.Valid || !sample.ProcessesValid || sample.Processes != nil {
		return nil
	}
	processes := []topProcessSample{}
	if err := json.Unmarshal([]byte(stored.String), &processes); err != nil {
		return err
	}
	sample.Processes = &processes
	return nil
}

func (sample historyTopSample) metricSupported(name string) bool {
	switch name {
	case "cpu_iowait_pct":
		return sample.System != "darwin" && !sample.MemoryPressureSupported
	case "net_in_bytes_per_s", "net_out_bytes_per_s", "packets_in_per_s", "packets_out_per_s":
		return sample.NetworkValid
	case "disk_read_bytes_per_s", "disk_write_bytes_per_s":
		return sample.DiskValid
	case "swap_out_bytes_per_s":
		return sample.SwapValid
	}
	return historyMetricSupported(sample.topSample, name)
}

func sameHistoryPath(database, output string) bool {
	if database == "" || output == "" || output == "-" {
		return false
	}
	canonical := func(path string) string {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return path
		}
		if resolved, err := filepath.EvalSymlinks(absolute); err == nil {
			return resolved
		}
		if parent, err := filepath.EvalSymlinks(filepath.Dir(absolute)); err == nil {
			return filepath.Join(parent, filepath.Base(absolute))
		}
		return absolute
	}
	dbPath, outputPath := canonical(database), canonical(output)
	for _, path := range []string{dbPath, dbPath + "-wal", dbPath + "-shm", dbPath + "-journal"} {
		if path == outputPath {
			return true
		}
		dbInfo, dbErr := os.Stat(path)
		outInfo, outErr := os.Stat(output)
		if dbErr == nil && outErr == nil && os.SameFile(dbInfo, outInfo) {
			return true
		}
	}
	return false
}
