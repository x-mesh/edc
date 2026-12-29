package edc

import (
	"bytes"
	"cmp"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/x-mesh/fastcompress/zstd"
)

// 블록은 payload 말고도 SQL column의 값과 명령별 요약을 담는다. 긴 기간의 조회가 payload JSON을 다시 해석하지
// 않게 한다.

// historyServeColumn은 이력 API가 payload에서 읽는 값을 담는 숨은 column이다. SQL 지표 column은 지원하지 않는
// 값이 NULL이라 API의 값과 다르다.
const historyServeColumn = "serve_metrics"

var historyServeKeys = []string{"cpu_user_pct", "cpu_system_pct", "memory_pct", "load1",
	"disk_read_bytes_per_s", "disk_write_bytes_per_s", "net_in_bytes_per_s", "net_out_bytes_per_s"}

// historyServePaths는 historyServeKeys를 읽는 json_extract의 인자다.
var historyServePaths = ", '$." + strings.Join(historyServeKeys, "', '$.") + "'"

var historyServeExpression = "json_extract(payload" + historyServePaths + ")"

const (
	historyValueNull byte = iota
	historyValueInt
	historyValueFloat
	historyValueText
)

// historyColumnSet은 값이 nil, int64, float64, string인 열의 모음이다.
type historyColumnSet struct {
	rows    int
	columns map[string][]any
}

func newHistoryColumnSet(rows int) historyColumnSet {
	return historyColumnSet{rows: rows, columns: map[string][]any{}}
}

func (set historyColumnSet) put(name string, row int, value any) {
	if set.columns[name] == nil {
		set.columns[name] = make([]any, set.rows)
	}
	if unsigned, ok := value.(uint64); ok {
		value = int64(unsigned)
	}
	set.columns[name][row] = value
}

func (set historyColumnSet) value(name string, row int) any {
	if values := set.columns[name]; values != nil {
		return values[row]
	}
	return nil
}

// encodeHistoryColumns는 열을 하나씩 이어 쓴다. 정수는 같은 열의 앞 정수와의 차이다. 열마다 길이를 앞에 두어
// decoder가 필요 없는 열을 건너뛴다.
func encodeHistoryColumns(set historyColumnSet) ([]byte, error) {
	plain := binary.AppendUvarint(nil, uint64(set.rows))
	plain = binary.AppendUvarint(plain, uint64(len(set.columns)))
	for _, name := range slices.Sorted(maps.Keys(set.columns)) {
		plain = binary.AppendUvarint(plain, uint64(len(name)))
		plain = append(plain, name...)
		var previous int64
		var body []byte
		for _, value := range set.columns[name] {
			switch value := value.(type) {
			case nil:
				body = append(body, historyValueNull)
			case int64:
				body = binary.AppendVarint(append(body, historyValueInt), value-previous)
				previous = value
			case float64:
				body = binary.LittleEndian.AppendUint64(append(body, historyValueFloat), math.Float64bits(value))
			case string:
				body = binary.AppendUvarint(append(body, historyValueText), uint64(len(value)))
				body = append(body, value...)
			default:
				return nil, fmt.Errorf("%w: column %q has %T", errHistoryBlock, name, value)
			}
		}
		plain = binary.AppendUvarint(plain, uint64(len(body)))
		plain = append(plain, body...)
	}
	return zstd.Encode(nil, plain, historyBlockLevel), nil
}

// want가 있으면 want가 고른 열만 푼다.
func decodeHistoryColumns(frame []byte, want func(string) bool) (historyColumnSet, error) {
	plain, err := zstd.Decode(frame)
	if err != nil {
		return historyColumnSet{}, fmt.Errorf("%w: %w", errHistoryBlock, err)
	}
	reader := bytes.NewReader(plain)
	invalid := fmt.Errorf("%w: truncated columns", errHistoryBlock)
	// 크기는 남은 바이트보다 클 수 없다. 손상된 frame이 큰 할당을 하지 않게 먼저 본다.
	size := func() (int, error) {
		value, err := binary.ReadUvarint(reader)
		if err != nil || value > uint64(reader.Len()) {
			return 0, invalid
		}
		return int(value), nil
	}
	text := func() (string, error) {
		length, err := size()
		if err != nil {
			return "", err
		}
		data := plain[len(plain)-reader.Len():][:length]
		reader.Seek(int64(length), io.SeekCurrent)
		return string(data), nil
	}
	rows, err := size()
	if err != nil {
		return historyColumnSet{}, err
	}
	columns, err := size()
	if err != nil {
		return historyColumnSet{}, err
	}
	set := newHistoryColumnSet(rows)
	for range columns {
		name, err := text()
		if err != nil {
			return historyColumnSet{}, err
		}
		length, err := size()
		if err != nil {
			return historyColumnSet{}, err
		}
		if want != nil && !want(name) {
			reader.Seek(int64(length), io.SeekCurrent)
			continue
		}
		end := reader.Len() - length
		values := make([]any, rows)
		var previous int64
		for i := range values {
			kind, err := reader.ReadByte()
			if err != nil {
				return historyColumnSet{}, invalid
			}
			switch kind {
			case historyValueNull:
			case historyValueInt:
				difference, err := binary.ReadVarint(reader)
				if err != nil {
					return historyColumnSet{}, invalid
				}
				previous += difference
				values[i] = previous
			case historyValueFloat:
				var bits [8]byte
				if n, _ := reader.Read(bits[:]); n != len(bits) {
					return historyColumnSet{}, invalid
				}
				values[i] = math.Float64frombits(binary.LittleEndian.Uint64(bits[:]))
			case historyValueText:
				value, err := text()
				if err != nil {
					return historyColumnSet{}, err
				}
				values[i] = value
			default:
				return historyColumnSet{}, invalid
			}
		}
		if reader.Len() != end {
			return historyColumnSet{}, invalid
		}
		set.columns[name] = values
	}
	return set, nil
}

// historyCommandSummary는 블록 하나에서 command_folded가 같은 프로세스 행의 합이다.
type historyCommandSummary struct {
	Folded  string   `json:"f"`
	Command string   `json:"c"`
	Memory  *float64 `json:"m,omitempty"`
	CPUSum  float64  `json:"s"`
	CPURows int      `json:"n"`
	Started []string `json:"t,omitempty"`
}

type historyCommandTotals map[string]*historyCommandSummary

// add는 행이나 블록 요약 하나를 더한다. SQL의 MIN, MAX, AVG, COUNT(DISTINCT)처럼 NULL은 세지 않는다.
func (totals historyCommandTotals) add(item historyCommandSummary) {
	total := totals[item.Folded]
	if total == nil {
		total = &historyCommandSummary{Folded: item.Folded, Command: item.Command}
		totals[item.Folded] = total
	}
	total.Command = min(total.Command, item.Command)
	if item.Memory != nil && (total.Memory == nil || *item.Memory > *total.Memory) {
		memory := *item.Memory
		total.Memory = &memory
	}
	total.CPUSum += item.CPUSum
	total.CPURows += item.CPURows
	for _, started := range item.Started {
		if !slices.Contains(total.Started, started) {
			total.Started = append(total.Started, started)
		}
	}
}

func (totals historyCommandTotals) addRow(command, folded, memory, cpu, started any) {
	item := historyCommandSummary{}
	item.Command, _ = command.(string)
	item.Folded, _ = folded.(string)
	switch value := memory.(type) {
	case int64:
		number := float64(value)
		item.Memory = &number
	case float64:
		item.Memory = &value
	}
	if value, ok := cpu.(float64); ok {
		item.CPUSum, item.CPURows = value, 1
	}
	if value, ok := started.(string); ok {
		item.Started = []string{value}
	}
	totals.add(item)
}

// addColumns는 [from, to)에 있는 프로세스 행을 더한다.
func (totals historyCommandTotals) addColumns(set historyColumnSet, from, to int64) {
	for i := range set.rows {
		at, _ := set.value("time_ns", i).(int64)
		if at < from || at >= to {
			continue
		}
		memory := set.value("memory_bytes", i)
		if memory == nil {
			memory = set.value("rss_bytes", i)
		}
		command, _ := set.value("command", i).(string)
		totals.addRow(command, strings.ToLower(command), memory, set.value("cpu_pct", i), set.value("started", i))
	}
}

type historyEncodedBlock struct {
	host, processes, hostColumns, processColumns, summary []byte
}

// encodeHistoryBlock은 한 실행의 한 시간 구간을 블록으로 만든다. 행은 ID 순서여야 한다.
func encodeHistoryBlock(host, processes []historyBlockRow) (historyEncodedBlock, error) {
	var block historyEncodedBlock
	var err error
	if block.host, err = encodeHistoryBlockHost(host); err != nil {
		return block, err
	}
	if block.processes, err = encodeHistoryBlockProcesses(processes); err != nil {
		return block, err
	}
	hostSet := newHistoryColumnSet(len(host))
	for i, row := range host {
		var sample historyTopSample
		var object historyBlockObject
		if err := json.Unmarshal(row.payload, &sample); err != nil {
			return block, err
		}
		if err := json.Unmarshal(row.payload, &object); err != nil {
			return block, err
		}
		hostSet.put("id", i, row.id)
		hostSet.put("time_ns", i, row.timeNS)
		values := historyHostValues(sample)
		for column, name := range historyMetricNames(historyHostMetrics) {
			hostSet.put(name, i, values[column])
		}
		served := make([]json.RawMessage, len(historyServeKeys))
		for column, key := range historyServeKeys {
			served[column] = object[key]
		}
		data, err := json.Marshal(served)
		if err != nil {
			return block, err
		}
		hostSet.put(historyServeColumn, i, string(data))
	}
	// 지표 열도 payload처럼 프로세스별로 이어 써야 작다. 같은 문자열과 가까운 값이 붙는다.
	samples := make([]topProcessSample, len(processes))
	keys := make([]string, len(processes))
	first := map[string]int{}
	for i, row := range processes {
		if err := json.Unmarshal(row.payload, &samples[i]); err != nil {
			return block, err
		}
		keys[i] = fmt.Sprint(samples[i].PID, " ", historyProcessStarted(samples[i]))
		if _, ok := first[keys[i]]; !ok {
			first[keys[i]] = i
		}
	}
	order := make([]int, len(processes))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(first[keys[a]], first[keys[b]]) })
	processSet := newHistoryColumnSet(len(processes))
	for i, index := range order {
		row, process := processes[index], samples[index]
		processSet.put("id", i, row.id)
		processSet.put("sample_id", i, row.sampleID)
		processSet.put("time_ns", i, row.timeNS)
		processSet.put("started", i, historyProcessStarted(process))
		processSet.put("command", i, process.Command)
		values := historyProcessValues(process)
		for column, name := range historyMetricNames(historyProcessMetrics) {
			processSet.put(name, i, values[column])
		}
	}
	if block.hostColumns, err = encodeHistoryColumns(hostSet); err != nil {
		return block, err
	}
	if block.processColumns, err = encodeHistoryColumns(processSet); err != nil {
		return block, err
	}
	totals := historyCommandTotals{}
	totals.addColumns(processSet, math.MinInt64, math.MaxInt64)
	summary := make([]*historyCommandSummary, 0, len(totals))
	for _, folded := range slices.Sorted(maps.Keys(totals)) {
		summary = append(summary, totals[folded])
	}
	data, err := json.Marshal(summary)
	if err != nil {
		return block, err
	}
	block.summary = zstd.Encode(nil, data, historyBlockLevel)
	return block, nil
}

// historyBlockOverviewProcesses는 구간 안에 다 든 블록은 요약으로, 걸친 블록과 행으로 남은 기록은 행으로 더해
// overview의 명령 순위를 만든다. condition은 main의 행에 거는 조건이다.
func historyBlockOverviewProcesses(db *sql.DB, run string, from, to int64, condition string, values []any) ([]historyOverviewProcess, error) {
	// 압축이 행을 블록으로 옮기는 중에도 한 시점을 읽는다.
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	totals := historyCommandTotals{}
	hot, err := tx.Query("SELECT command, command_folded, COALESCE(memory_bytes, rss_bytes), cpu_pct, started FROM main.top_process_samples WHERE "+condition, values...)
	if err != nil {
		return nil, err
	}
	defer hot.Close()
	for hot.Next() {
		var command, folded, memory, cpu, started any
		if err := hot.Scan(&command, &folded, &memory, &cpu, &started); err != nil {
			return nil, err
		}
		totals.addRow(command, folded, memory, cpu, started)
	}
	if err := hot.Err(); err != nil {
		return nil, err
	}
	query := "SELECT summary, CASE WHEN from_ns>=? AND to_ns<? THEN NULL ELSE process_columns END FROM main.top_blocks WHERE to_ns>=? AND from_ns<?"
	arguments := []any{from, to, from, to}
	if run != "" {
		query += " AND run_id=?"
		arguments = append(arguments, run)
	}
	blocks, err := tx.Query(query, arguments...)
	if err != nil {
		return nil, err
	}
	defer blocks.Close()
	for blocks.Next() {
		var summary, partial []byte
		if err := blocks.Scan(&summary, &partial); err != nil {
			return nil, err
		}
		if partial != nil {
			set, err := decodeHistoryColumns(partial, nil)
			if err != nil {
				return nil, err
			}
			totals.addColumns(set, from, to)
			continue
		}
		data, err := zstd.Decode(summary)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", errHistoryBlock, err)
		}
		var items []historyCommandSummary
		if err := json.Unmarshal(data, &items); err != nil {
			return nil, fmt.Errorf("%w: %w", errHistoryBlock, err)
		}
		for _, item := range items {
			totals.add(item)
		}
	}
	if err := blocks.Err(); err != nil {
		return nil, err
	}
	memory := func(total *historyCommandSummary) float64 {
		if total.Memory == nil {
			return math.Inf(-1)
		}
		return *total.Memory
	}
	ranked := slices.SortedFunc(maps.Values(totals), func(a, b *historyCommandSummary) int {
		return cmp.Or(cmp.Compare(memory(b), memory(a)), cmp.Compare(a.Folded, b.Folded))
	})
	var processes []historyOverviewProcess
	for _, total := range ranked[:min(len(ranked), 10)] {
		process := historyOverviewProcess{Command: total.Command, Restarts: len(total.Started) - 1}
		if total.Memory != nil {
			process.Peak = *total.Memory
		}
		if total.CPURows > 0 {
			process.CPU = total.CPUSum / float64(total.CPURows)
		}
		processes = append(processes, process)
	}
	return processes, nil
}
