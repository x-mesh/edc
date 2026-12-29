package edc

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/x-mesh/fastcompress/zstd"
)

// historyBlockSchemaVersion은 top_blocks에 압축 블록이 있을 수 있는 DB의 user_version이다. 이전 edc는 블록의
// 기록을 빠뜨린 결과를 내는 대신 이 버전의 DB를 열지 못해야 한다.
const (
	historyBlockSchemaVersion = 2
	historyBlockFormat        = 1
	historyBlockLevel         = 1
	historyBlockSpan          = int64(time.Hour)
	// 정수 ID는 앞 값과의 차이로 저장한다. 그대로 두면 블록이 1.3배가 된다.
	historyBlockIDKey     = "_id"
	historyBlockSampleKey = "_s"
)

func historyBlockStatements() []string {
	return []string{
		`CREATE TABLE top_blocks (id INTEGER PRIMARY KEY, run_id TEXT NOT NULL REFERENCES runs(id), from_ns INTEGER NOT NULL, to_ns INTEGER NOT NULL, format INTEGER NOT NULL, samples INTEGER NOT NULL, process_rows INTEGER NOT NULL, min_sample_id INTEGER NOT NULL, max_sample_id INTEGER NOT NULL, max_process_id INTEGER NOT NULL, host BLOB NOT NULL, processes BLOB NOT NULL)`,
		`CREATE INDEX top_blocks_run_time ON top_blocks(run_id, from_ns)`,
		`CREATE INDEX top_blocks_time ON top_blocks(from_ns)`,
	}
}

// historyBlockRow는 top_samples나 top_process_samples의 행 하나다. host 행의 sampleID는 쓰지 않는다.
type historyBlockRow struct {
	id, sampleID, timeNS int64
	payload              []byte
}

type historyBlockObject = map[string]json.RawMessage

// encodeHistoryBlockHost와 encodeHistoryBlockProcesses는 행을 항목별 열로 모아 압축한다. 행은 ID 순서여야 한다.
func encodeHistoryBlockHost(rows []historyBlockRow) ([]byte, error) {
	objects, err := historyBlockObjects(rows)
	if err != nil {
		return nil, err
	}
	var plain bytes.Buffer
	var previousID int64
	if err := writeHistoryBlockColumns(&plain, objects, rows, &previousID, nil); err != nil {
		return nil, err
	}
	return zstd.Encode(nil, plain.Bytes(), historyBlockLevel), nil
}

// processes는 (pid, started)별로 묶는다. 같은 프로세스의 값이 이어져야 작게 압축된다.
func encodeHistoryBlockProcesses(rows []historyBlockRow) ([]byte, error) {
	objects, err := historyBlockObjects(rows)
	if err != nil {
		return nil, err
	}
	var order []string
	groups := map[string][]int{}
	for index, object := range objects {
		key := string(object["pid"]) + " " + string(object["started"])
		if _, ok := groups[key]; !ok {
			order = append(order, key)
		}
		groups[key] = append(groups[key], index)
	}
	var plain bytes.Buffer
	var previousID, previousSample int64
	for _, key := range order {
		members := make([]historyBlockObject, len(groups[key]))
		group := make([]historyBlockRow, len(groups[key]))
		for i, index := range groups[key] {
			members[i], group[i] = objects[index], rows[index]
		}
		if err := writeHistoryBlockColumns(&plain, members, group, &previousID, &previousSample); err != nil {
			return nil, err
		}
	}
	return zstd.Encode(nil, plain.Bytes(), historyBlockLevel), nil
}

func historyBlockObjects(rows []historyBlockRow) ([]historyBlockObject, error) {
	objects := make([]historyBlockObject, len(rows))
	for i, row := range rows {
		if err := json.Unmarshal(row.payload, &objects[i]); err != nil {
			return nil, err
		}
	}
	return objects, nil
}

// writeHistoryBlockColumns는 `["항목",[값,...]]` 줄을 쓴다. 첫 줄은 항상 _id라 decoder가 묶음의 시작을 안다.
// previousSample이 있으면 둘째 줄은 _s다.
func writeHistoryBlockColumns(output *bytes.Buffer, objects []historyBlockObject, rows []historyBlockRow, previousID, previousSample *int64) error {
	encoder := json.NewEncoder(output)
	encoder.SetEscapeHTML(false)
	delta := func(key string, previous *int64, value func(historyBlockRow) int64) error {
		values := make([]int64, len(rows))
		for i, row := range rows {
			values[i], *previous = value(row)-*previous, value(row)
		}
		return encoder.Encode([]any{key, values})
	}
	if err := delta(historyBlockIDKey, previousID, func(row historyBlockRow) int64 { return row.id }); err != nil {
		return err
	}
	if previousSample != nil {
		if err := delta(historyBlockSampleKey, previousSample, func(row historyBlockRow) int64 { return row.sampleID }); err != nil {
			return err
		}
	}
	keys := map[string]bool{}
	for _, object := range objects {
		for key := range object {
			keys[key] = true
		}
	}
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		column := make([]json.RawMessage, len(objects))
		for i, object := range objects {
			column[i] = object[key]
		}
		if err := encoder.Encode([]any{key, column}); err != nil {
			return err
		}
	}
	return nil
}

var errHistoryBlock = errors.New("invalid history block")

// decodeHistoryBlock은 압축한 frame의 행을 저장 순서대로 되돌린다. 값이 null인 항목은 payload에 넣지 않는다.
// timeNS는 채우지 않는다. skip의 항목은 해석하지 않고 payload에서도 뺀다.
func decodeHistoryBlock(frame []byte, skip ...string) ([]historyBlockRow, error) {
	var prefixes [][]byte
	for _, key := range skip {
		name, err := json.Marshal(key)
		if err != nil {
			return nil, err
		}
		prefixes = append(prefixes, append(append([]byte{'['}, name...), ','))
	}
	plain, err := zstd.Decode(frame)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errHistoryBlock, err)
	}
	var rows []historyBlockRow
	var payloads []*bytes.Buffer
	var start int
	var previousID, previousSample int64
	for len(plain) > 0 {
		line, rest, _ := bytes.Cut(plain, []byte("\n"))
		plain = rest
		if slices.ContainsFunc(prefixes, func(prefix []byte) bool { return bytes.HasPrefix(line, prefix) }) {
			continue
		}
		var pair [2]json.RawMessage
		var key string
		var values []json.RawMessage
		if err := errors.Join(json.Unmarshal(line, &pair), json.Unmarshal(pair[0], &key), json.Unmarshal(pair[1], &values)); err != nil {
			return nil, fmt.Errorf("%w: %w", errHistoryBlock, err)
		}
		if key == historyBlockIDKey {
			start = len(rows)
			rows = append(rows, make([]historyBlockRow, len(values))...)
			for range values {
				payloads = append(payloads, bytes.NewBufferString("{"))
			}
		}
		if len(values) != len(rows)-start {
			return nil, fmt.Errorf("%w: column %q", errHistoryBlock, key)
		}
		for i, value := range values {
			row := start + i
			if key == historyBlockIDKey || key == historyBlockSampleKey {
				difference, err := strconv.ParseInt(string(value), 10, 64)
				if err != nil {
					return nil, fmt.Errorf("%w: %w", errHistoryBlock, err)
				}
				if key == historyBlockIDKey {
					previousID += difference
					rows[row].id = previousID
				} else {
					previousSample += difference
					rows[row].sampleID = previousSample
				}
				continue
			}
			if string(value) == "null" {
				continue
			}
			name, err := json.Marshal(key)
			if err != nil {
				return nil, err
			}
			buffer := payloads[row]
			if buffer.Len() > 1 {
				buffer.WriteByte(',')
			}
			buffer.Write(name)
			buffer.WriteByte(':')
			buffer.Write(value)
		}
	}
	for i, buffer := range payloads {
		buffer.WriteByte('}')
		rows[i].payload = buffer.Bytes()
	}
	return rows, nil
}
