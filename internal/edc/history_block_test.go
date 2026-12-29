package edc

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/x-mesh/fastcompress/zstd"
)

var historyBlockFixtureStart = time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC)

// historyBlockFixture는 시간이 겹치는 두 실행을 3시간 넘게 기록한다. 하나는 serve가 연 실행이다.
func historyBlockFixture(t *testing.T, path string) {
	t.Helper()
	details := hostDetails{Hostname: "fixture", Cores: 8, MemoryTotal: 1 << 34}
	for run, origin := range []historyRunOrigin{{source: historySourceServe}, {}} {
		var samples []historyTopSample
		for i := range 40 {
			at := historyBlockFixtureStart.Add(time.Duration(i)*5*time.Minute + time.Duration(run)*7*time.Second + 123456789*time.Nanosecond)
			started := historyBlockFixtureStart.Add(-time.Hour + 987654321*time.Nanosecond)
			processes := []topProcess{
				{PID: 10, Command: "Nginx", Started: started, CPU: float64(i), RSS: uint64(1000 + i*100), Memory: uint64(2000 + i), MemoryValid: true, Threads: 4, FDs: 9, CWD: "/srv/<a>&b"},
				{PID: 20, Command: "postgres", Started: started, CPU: 3.5, RSS: 1 << 33},
			}
			if i%7 == 0 {
				processes = processes[:1]
			}
			if i%11 == 0 {
				processes = []topProcess{}
			}
			previous := resourceSnapshot{TakenAt: at.Add(-time.Second)}
			current := resourceSnapshot{TakenAt: at, ProcessesValid: i%13 != 5, ProcessesAt: at.Add(-500 * time.Millisecond), Processes: processes}
			rate := resourceRate{CPUUser: float64(i), CPUSystem: 1.25, MemoryPercent: float64(50 + i%40), CoreCPU: []float64{1, 2}}
			samples = append(samples, newHistoryTopSample(details, previous, current, rate, ""))
		}
		recorder, err := newTriggeredTopRecorder(path, "test", details, 5*time.Minute, "", "", false, "", samples, origin)
		if err != nil {
			t.Fatal(err)
		}
		if err := recorder.Close("finished"); err != nil {
			t.Fatal(err)
		}
	}
}

// compactHistoryFixture는 keep보다 이른 행을 실행과 시간 구간별 블록으로 옮긴다.
func compactHistoryFixture(t *testing.T, path string, keep time.Time) {
	t.Helper()
	db, err := openHistoryDB(path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, statement := range historyBlockStatements() {
		exec(statement)
	}
	type block struct {
		run    string
		window int64
	}
	var blocks []block
	rows, err := db.Query("SELECT DISTINCT run_id, time_ns/? FROM top_samples WHERE time_ns<?", historyBlockSpan, keep.UnixNano())
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var b block
		if err := rows.Scan(&b.run, &b.window); err != nil {
			t.Fatal(err)
		}
		blocks = append(blocks, b)
	}
	rows.Close()
	read := func(query string, b block) []historyBlockRow {
		t.Helper()
		rows, err := db.Query(query, b.run, b.window*historyBlockSpan, (b.window+1)*historyBlockSpan)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []historyBlockRow
		for rows.Next() {
			var row historyBlockRow
			if err := rows.Scan(&row.id, &row.sampleID, &row.timeNS, &row.payload); err != nil {
				t.Fatal(err)
			}
			out = append(out, row)
		}
		return out
	}
	const within = " WHERE run_id=? AND time_ns>=? AND time_ns<? ORDER BY id"
	for _, b := range blocks {
		samples := read("SELECT id, id, time_ns, payload FROM top_samples"+within, b)
		processes := read("SELECT id, sample_id, time_ns, payload FROM top_process_samples"+within, b)
		encoded, err := encodeHistoryBlock(samples, processes)
		if err != nil {
			t.Fatal(err)
		}
		var maxProcess int64
		for _, process := range processes {
			maxProcess = process.id
		}
		exec("INSERT INTO top_blocks(run_id, from_ns, to_ns, format, samples, process_rows, min_sample_id, max_sample_id, max_process_id, host, processes, host_columns, process_columns, summary) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)",
			b.run, samples[0].timeNS, samples[len(samples)-1].timeNS, historyBlockFormat, len(samples), len(processes), samples[0].id, samples[len(samples)-1].id, maxProcess,
			encoded.host, encoded.processes, encoded.hostColumns, encoded.processColumns, encoded.summary)
		for _, table := range []string{"top_process_samples", "top_samples"} {
			exec("DELETE FROM "+table+within[:strings.Index(within, " ORDER BY")], b.run, b.window*historyBlockSpan, (b.window+1)*historyBlockSpan)
		}
	}
	exec(fmt.Sprintf("PRAGMA user_version=%d", historyBlockSchemaVersion))
}

// historyBlockRows는 query의 결과를 비교할 수 있는 문자열로 읽는다. payload는 항목 순서가 달라도 같아야 한다.
func historyBlockRows(t *testing.T, db *sql.DB, query string, args ...any) []string {
	t.Helper()
	rows, err := db.Query(query, args...)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for rows.Next() {
		values := make([]any, len(columns))
		targets := make([]any, len(columns))
		for i := range values {
			targets[i] = &values[i]
		}
		if err := rows.Scan(targets...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		for i, value := range values {
			text, ok := value.(string)
			if !ok || !strings.HasPrefix(text, "{") && !strings.HasPrefix(text, "[") {
				continue
			}
			var decoded any
			if err := json.Unmarshal([]byte(text), &decoded); err != nil {
				t.Fatal(err)
			}
			canonical, err := json.Marshal(historyBlockWithoutNulls(decoded))
			if err != nil {
				t.Fatal(err)
			}
			values[i] = string(canonical)
		}
		out = append(out, fmt.Sprintf("%#v", values))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return out
}

func historyBlockWithoutNulls(value any) any {
	switch value := value.(type) {
	case map[string]any:
		for key, item := range value {
			if item == nil {
				delete(value, key)
				continue
			}
			value[key] = historyBlockWithoutNulls(item)
		}
	case []any:
		for i, item := range value {
			value[i] = historyBlockWithoutNulls(item)
		}
	}
	return value
}

func historyBlockDatabases(t *testing.T, keep time.Duration) (*sql.DB, *sql.DB) {
	t.Helper()
	directory := t.TempDir()
	plainPath, blockPath := filepath.Join(directory, "plain.db"), filepath.Join(directory, "blocks.db")
	historyBlockFixture(t, plainPath)
	data, err := os.ReadFile(plainPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blockPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	compactHistoryFixture(t, blockPath, historyBlockFixtureStart.Add(keep))
	var databases []*sql.DB
	for _, path := range []string{plainPath, blockPath} {
		db, err := openHistoryDB(path, false)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		databases = append(databases, db)
	}
	return databases[0], databases[1]
}

func TestHistoryBlocksAnswerLikeRows(t *testing.T) {
	// 모두 블록인 DB와, 최근 한 시간이 행으로 남은 DB를 본다.
	for name, keep := range map[string]time.Duration{"all blocks": 24 * time.Hour, "rows and blocks": 2 * time.Hour} {
		t.Run(name, func(t *testing.T) {
			plain, blocks := historyBlockDatabases(t, keep)
			testHistoryBlockEquivalence(t, plain, blocks, keep)
		})
	}
}

func testHistoryBlockEquivalence(t *testing.T, plain, blocks *sql.DB, keep time.Duration) {
	var stored int
	if err := blocks.QueryRow("SELECT count(*) FROM main.top_samples").Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if want := 80 - int(min(keep, 4*time.Hour)/(5*time.Minute))*2; stored != max(want, 0) {
		t.Fatalf("rows left in main.top_samples = %d, want %d", stored, max(want, 0))
	}
	var run, serveRun string
	if err := plain.QueryRow("SELECT id FROM runs WHERE json_extract(payload, '$.source') IS NULL").Scan(&run); err != nil {
		t.Fatal(err)
	}
	if err := plain.QueryRow("SELECT id FROM runs WHERE json_extract(payload, '$.source')=?", historySourceServe).Scan(&serveRun); err != nil {
		t.Fatal(err)
	}
	from, to := historyBlockFixtureStart.Add(55*time.Minute), historyBlockFixtureStart.Add(2*time.Hour+10*time.Minute)
	low, high := 10.0, 30.0
	filter, err := parseTopProcessFilter("nginx,20")
	if err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"top", "process"} {
		for i, options := range []historyOptions{
			{}, {limit: 1}, {limit: 7}, {run: run}, {from: from, to: to}, {from: from, limit: 3},
			{metric: "cpu_pct", min: &low, max: &high}, {metric: "rss_bytes", min: &low}, {process: filter}, {sampleID: 1}, {sampleID: 41, run: serveRun},
		} {
			if command == "top" && (options.metric == "rss_bytes" || options.process.active() || options.sampleID != 0) {
				continue
			}
			for _, jsonOutput := range []bool{true, false} {
				var want, got strings.Builder
				if err := printHistory(&want, plain, command, options, jsonOutput); err != nil {
					t.Fatal(err)
				}
				if err := printHistory(&got, blocks, command, options, jsonOutput); err != nil {
					t.Fatal(err)
				}
				if want.String() != got.String() {
					t.Errorf("%s #%d json=%v differs:\nrows   %s\nblocks %s", command, i, jsonOutput, want.String(), got.String())
				}
				if i == 0 && !strings.Contains(got.String(), "fixture") && !strings.Contains(got.String(), "ostgres") {
					t.Fatalf("%s returned nothing: %q", command, got.String())
				}
			}
		}
	}
	for _, query := range []string{
		"SELECT * FROM top_samples ORDER BY time_ns, id",
		"SELECT * FROM top_process_samples ORDER BY time_ns DESC, id DESC",
		"SELECT * FROM top_samples ORDER BY time_ns DESC, id DESC LIMIT 5",
		"SELECT count(*), min(time_ns), max(time_ns), count(DISTINCT run_id), avg(cpu_pct), max(memory_pct), count(disk_read_bytes_per_s) FROM top_samples",
		"SELECT memory_pct FROM top_samples ORDER BY memory_pct LIMIT 1 OFFSET 30",
		"SELECT command_folded, max(COALESCE(memory_bytes,rss_bytes)), avg(cpu_pct), count(DISTINCT started), count(threads), count(fds) FROM top_process_samples GROUP BY command_folded ORDER BY command_folded",
		"SELECT s.id, p.id, p.pid FROM top_samples s LEFT JOIN top_process_samples p ON p.run_id=s.run_id AND p.time_ns=s.time_ns AND p.sample_id=s.id ORDER BY s.id, p.id",
		"SELECT id, " + historyStoredProcessesColumn + " FROM top_samples ORDER BY id",
		// 같은 연결에서 좁은 열을 읽은 뒤 넓은 열을 읽어 풀어 둔 블록을 다시 쓰지 않는지 본다.
		"SELECT time_ns FROM top_process_samples ORDER BY time_ns, id",
		"SELECT command_folded FROM top_process_samples ORDER BY time_ns, id",
		"SELECT pid, rss_bytes, command FROM top_process_samples ORDER BY time_ns, id",
		"SELECT EXISTS(SELECT 1 FROM top_samples), EXISTS(SELECT 1 FROM top_process_samples)",
		"SELECT id FROM top_samples WHERE id IN (1, 2, 41, 999) ORDER BY id",
	} {
		if want, got := historyBlockRows(t, plain, query), historyBlockRows(t, blocks, query); len(want) == 0 || !reflect.DeepEqual(want, got) {
			t.Errorf("%s:\nrows   %v\nblocks %v", query, want, got)
		}
	}
	for _, options := range []historyTrendOptions{{metric: "cpu_pct"}, {metric: "memory_pct", run: run, from: from, to: to}} {
		query, values := historyTrendQuery(options)
		if want, got := historyBlockRows(t, plain, query, values...), historyBlockRows(t, blocks, query, values...); len(want) == 0 || !reflect.DeepEqual(want, got) {
			t.Errorf("trend %+v:\nrows   %v\nblocks %v", options, want, got)
		}
	}
	for _, options := range []historyTrendOptions{{metric: "rss_bytes", process: filter}, {metric: "cpu_pct", process: filter, run: run, from: from, to: to}} {
		query, values := historyProcessTrendQuery(options)
		if want, got := historyBlockRows(t, plain, query, values...), historyBlockRows(t, blocks, query, values...); len(want) == 0 || !reflect.DeepEqual(want, got) {
			t.Errorf("process trend %+v:\nrows   %v\nblocks %v", options, want, got)
		}
	}
	same := func(name string, read func(*sql.DB) (any, error)) {
		t.Helper()
		want, err := read(plain)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got, err := read(blocks)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !reflect.DeepEqual(want, got) {
			t.Errorf("%s:\nrows   %+v\nblocks %+v", name, want, got)
		}
	}
	for _, bounds := range [][2]time.Time{{historyBlockFixtureStart, historyBlockFixtureStart.Add(5 * time.Hour)}, {from, to}} {
		for _, only := range []string{"", serveRun} {
			same("overview "+bounds[0].Format(time.Kitchen)+" "+only, func(db *sql.DB) (any, error) {
				return loadHistoryOverview(db, historyOverviewOptions{run: only, from: bounds[0], to: bounds[1]})
			})
		}
	}
	same("growth", func(db *sql.DB) (any, error) {
		return historyGrowthProcesses(db, historyBlockFixtureStart, historyBlockFixtureStart.Add(5*time.Hour), filter)
	})
	same("names", func(db *sql.DB) (any, error) { return historyProcessNames(db, "samples") })
	same("sources", func(db *sql.DB) (any, error) { return historyTrendSources(db) })
	same("process sample", func(db *sql.DB) (any, error) { return loadHistoryProcessSample(db, serveRun, 2) })
	for _, raw := range []string{
		"from=2026-10-05T00:00:00Z&to=2026-10-05T04:00:00Z",
		"from=2026-10-05T00:55:00Z&to=2026-10-05T02:10:00Z&limit=3",
		"from=2026-10-05T00:00:00Z&to=2026-10-05T04:00:00Z&step=1h",
	} {
		query, ok := parseTopServeHistoryQuery(raw, historyBlockFixtureStart.Add(5*time.Hour))
		if !ok {
			t.Fatalf("bad query %s", raw)
		}
		same("serve "+raw, func(db *sql.DB) (any, error) {
			return (&topServeHistory{db: db, name: "fixture"}).read(context.Background(), query)
		})
	}
}

func TestHistoryBlockCommandsAnswerLikeRows(t *testing.T) {
	directory := t.TempDir()
	plainPath, blockPath := filepath.Join(directory, "plain.db"), filepath.Join(directory, "blocks.db")
	historyBlockFixture(t, plainPath)
	data, err := os.ReadFile(plainPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blockPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	compactHistoryFixture(t, blockPath, historyBlockFixtureStart.Add(2*time.Hour))
	output := func(args []string) string {
		t.Helper()
		reader, writer, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout := os.Stdout
		os.Stdout = writer
		done := make(chan []byte)
		go func() {
			data, _ := io.ReadAll(reader)
			done <- data
		}()
		code := runHistory(args)
		os.Stdout = stdout
		writer.Close()
		if code != 0 {
			t.Fatalf("history %v exit = %d", args, code)
		}
		return string(<-done)
	}
	for _, args := range [][]string{
		{"list"}, {"top", "--limit", "9"}, {"process", "--process", "nginx"}, {"overview", "--from", "2026-10-05T00:00:00Z", "--to", "2026-10-05T04:00:00Z"},
		{"overview", "--from", "2026-10-05T00:55:00Z", "--to", "2026-10-05T02:10:00Z"},
		{"trend", "--metric", "cpu_pct"}, {"trend", "--process", "postgres", "--metric", "rss_bytes"},
		{"growth", "--from", "2026-10-05T00:00:00Z", "--to", "2026-10-05T04:00:00Z"},
	} {
		want, got := output(append(append([]string{}, args...), plainPath)), output(append(append([]string{}, args...), blockPath))
		if want = strings.ReplaceAll(want, plainPath, blockPath); want == "" || want != got {
			t.Errorf("history %v:\nrows   %s\nblocks %s", args, want, got)
		}
	}
}

func TestHistoryBlocksRefuseWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "blocks.db")
	historyBlockFixture(t, path)
	compactHistoryFixture(t, path, historyBlockFixtureStart.Add(24*time.Hour))
	if db, err := openHistoryDB(path, true); err == nil {
		db.Close()
		t.Fatal("opened a database with blocks for writing")
	}
}

func TestHistoryBlockFrames(t *testing.T) {
	// 2^53을 넘는 정수는 float을 거치면 값이 달라진다.
	rows := []historyBlockRow{
		{id: 7, sampleID: 3, payload: []byte(`{"pid":1,"rss_bytes":18446744073709551615,"command":"a\nb"}`)},
		{id: 9, sampleID: 4, payload: []byte(`{"pid":2,"command":"<x>"}`)},
		{id: 10, sampleID: 4, payload: []byte(`{"pid":1,"rss_bytes":9007199254740993,"command":"a\nb"}`)},
	}
	frame, err := encodeHistoryBlockProcesses(rows)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := decodeHistoryBlock(frame)
	if err != nil {
		t.Fatal(err)
	}
	got := map[int64]string{}
	for _, row := range decoded {
		got[row.id*10+row.sampleID] = string(row.payload)
	}
	want := map[int64]string{
		73:  `{"command":"a\nb","pid":1,"rss_bytes":18446744073709551615}`,
		94:  `{"command":"<x>","pid":2}`,
		104: `{"command":"a\nb","pid":1,"rss_bytes":9007199254740993}`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("decoded = %q, want %q", got, want)
	}
	empty, err := encodeHistoryBlockProcesses(nil)
	if err != nil {
		t.Fatal(err)
	}
	if decoded, err := decodeHistoryBlock(empty); err != nil || len(decoded) != 0 {
		t.Fatalf("empty block = %v, %v", decoded, err)
	}
	if _, err := decodeHistoryBlock(frame[:len(frame)/2]); err == nil {
		t.Fatal("truncated frame decoded")
	}
}

func TestHistoryColumnsRoundTrip(t *testing.T) {
	set := newHistoryColumnSet(4)
	for i, value := range []any{int64(math.MaxInt64), int64(math.MinInt64), nil, int64(0)} {
		set.put("int", i, value)
	}
	for i, value := range []any{1.5, "", "한글", nil} {
		set.put("mixed", i, value)
	}
	frame, err := encodeHistoryColumns(set)
	if err != nil {
		t.Fatal(err)
	}
	got, err := decodeHistoryColumns(frame, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, set) {
		t.Fatalf("decoded = %#v, want %#v", got, set)
	}
	only, err := decodeHistoryColumns(frame, func(name string) bool { return name == "mixed" })
	if err != nil {
		t.Fatal(err)
	}
	if len(only.columns) != 1 || !reflect.DeepEqual(only.columns["mixed"], set.columns["mixed"]) {
		t.Fatalf("selected = %#v", only.columns)
	}
	plain, err := zstd.Decode(frame)
	if err != nil {
		t.Fatal(err)
	}
	for length := range len(plain) {
		if _, err := decodeHistoryColumns(zstd.Encode(nil, plain[:length], historyBlockLevel), nil); err == nil {
			t.Fatalf("decoded %d of %d bytes", length, len(plain))
		}
	}
}
