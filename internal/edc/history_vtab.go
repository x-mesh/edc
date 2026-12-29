package edc

import (
	"cmp"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"

	"modernc.org/sqlite/vtab"
)

// 압축 블록이 있는 DB를 읽을 때는 top_samples와 top_process_samples를 같은 이름의 temp 가상 테이블로 가린다.
// 가상 테이블은 main의 행과 블록의 행을 함께 내므로 조회 SQL은 저장 방식을 알 필요가 없다. 쓰기 연결에는 만들지 않는다.

const historyVtabModule = "edc_history"

// historyBlockCache는 가상 테이블 하나가 풀어 둔 블록 수다. join은 같은 블록을 표본마다 다시 찾는다.
const historyBlockCache = 4

// plan의 bit다. historyPlanFull은 조회가 payload를 읽는다는 뜻이다. 읽지 않는 조회는 지표 열 frame만 푼다.
const (
	historyPlanDescending = 1 << iota
	historyPlanFull
)

var registerHistoryVtab = sync.OnceValue(func() error {
	return vtab.RegisterModule(nil, historyVtabModule, historyModule{})
})

// openHistoryBlockView는 path의 블록까지 읽는 읽기 전용 DB를 연다. temp 테이블은 연결마다 있어야 하므로,
// database/sql이 연결을 새로 만들 때도 connector가 다시 만든다.
func openHistoryBlockView(base *sql.DB, path, dsn string) (*sql.DB, error) {
	if err := registerHistoryVtab(); err != nil {
		return nil, err
	}
	var statements []string
	for _, table := range []string{"top_samples", "top_process_samples"} {
		statements = append(statements, fmt.Sprintf("CREATE VIRTUAL TABLE temp.%s USING %s(%s, '%s')", table, historyVtabModule, table, hex.EncodeToString([]byte(path))))
	}
	// query_only는 temp 테이블 생성도 막으므로 만든 뒤에 켠다.
	statements = append(statements, "PRAGMA query_only(1)")
	db := sql.OpenDB(historyConnector{driver: base.Driver(), dsn: dsn, statements: statements})
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

type historyConnector struct {
	driver     driver.Driver
	dsn        string
	statements []string
}

func (connector historyConnector) Driver() driver.Driver { return connector.driver }

func (connector historyConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := connector.driver.Open(connector.dsn)
	if err != nil {
		return nil, err
	}
	execer, ok := conn.(driver.ExecerContext)
	if !ok {
		conn.Close()
		return nil, fmt.Errorf("sqlite driver cannot execute statements")
	}
	for _, statement := range connector.statements {
		if _, err := execer.ExecContext(ctx, statement, nil); err != nil {
			conn.Close()
			return nil, err
		}
	}
	return conn, nil
}

type historyModule struct{}

func (module historyModule) Create(ctx vtab.Context, args []string) (vtab.Table, error) {
	return module.Connect(ctx, args)
}

func (historyModule) Connect(ctx vtab.Context, args []string) (vtab.Table, error) {
	if len(args) != 5 {
		return nil, fmt.Errorf("%s: invalid arguments", historyVtabModule)
	}
	name := args[3]
	path, err := hex.DecodeString(strings.Trim(args[4], "'"))
	if err != nil {
		return nil, err
	}
	uri := url.URL{Scheme: "file", Path: string(path)}
	uri.RawQuery = url.Values{"mode": {"ro"}, "_pragma": {fmt.Sprintf("busy_timeout(%d)", historyBusyTimeout.Milliseconds()), "query_only(1)"}}.Encode()
	// 가상 테이블 안에서 같은 연결에 query하면 교착한다. 별도의 handle을 쓰고, 중첩한 cursor가 서로 기다리지
	// 않도록 연결 수를 제한하지 않는다.
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, err
	}
	table := &historyVtab{db: db, name: name, processes: name == "top_process_samples", index: map[string]int{}}
	rows, err := db.Query("SELECT name, type FROM pragma_table_info(?)", name)
	if err != nil {
		db.Close()
		return nil, err
	}
	defer rows.Close()
	var definitions []string
	for rows.Next() {
		var column, kind string
		if err := rows.Scan(&column, &kind); err != nil {
			db.Close()
			return nil, err
		}
		table.index[column] = len(table.columns)
		table.columns = append(table.columns, column)
		definitions = append(definitions, column+" "+kind)
	}
	if err := rows.Err(); err != nil {
		db.Close()
		return nil, err
	}
	table.selection = slices.Clone(table.columns)
	if !table.processes {
		table.index[historyServeColumn] = len(table.columns)
		table.columns = append(table.columns, historyServeColumn)
		table.selection = append(table.selection, historyServeExpression)
		definitions = append(definitions, historyServeColumn+" TEXT HIDDEN")
	}
	if err := ctx.Declare("CREATE TABLE x(" + strings.Join(definitions, ", ") + ")"); err != nil {
		db.Close()
		return nil, err
	}
	return table, nil
}

type historyVtab struct {
	db        *sql.DB
	name      string
	processes bool
	columns   []string
	// selection은 main의 행에서 columns를 만드는 식이다.
	selection []string
	index     map[string]int

	mutex sync.Mutex
	cache []*historyDecodedBlock
}

// historyVtabFilters는 블록과 행을 미리 거를 수 있는 column이다. 걸러도 SQLite가 조건을 다시 확인한다.
var historyVtabFilters = []string{"time_ns", "run_id", "id", "sample_id"}

var historyVtabOperators = map[vtab.ConstraintOp]string{vtab.OpEQ: "=", vtab.OpGT: ">", vtab.OpGE: ">=", vtab.OpLT: "<", vtab.OpLE: "<="}

func (table *historyVtab) BestIndex(info *vtab.IndexInfo) error {
	var plan []string
	cost := 1e9
	for i := range info.Constraints {
		constraint := &info.Constraints[i]
		operator, ok := historyVtabOperators[constraint.Op]
		if !ok || !constraint.Usable || constraint.Column < 0 {
			continue
		}
		column := table.columns[constraint.Column]
		if !slices.Contains(historyVtabFilters, column) || column != "time_ns" && operator != "=" {
			continue
		}
		constraint.ArgIndex = len(plan)
		plan = append(plan, column+" "+operator)
		switch {
		case column == "id" || column == "sample_id":
			cost = min(cost, 10)
		case column == "time_ns" && operator == "=":
			cost = min(cost, 100)
		default:
			cost = min(cost, 1e6)
		}
	}
	// 앞의 16진수는 조회가 읽는 column의 bit다. 블록에서는 그 열만 푼다.
	info.IdxStr, info.EstimatedCost = strconv.FormatUint(info.ColUsed, 16)+";"+strings.Join(plan, ","), cost
	// 시각순은 블록을 시간 구간 단위로 풀며 낼 수 있어, LIMIT이 차면 나머지 블록을 풀지 않는다.
	order := info.OrderBy
	if len(order) > 0 && order[0].Column == table.index["time_ns"] &&
		(len(order) == 1 || len(order) == 2 && order[1].Column == table.index["id"] && order[1].Desc == order[0].Desc) {
		info.OrderByConsumed = true
		if order[0].Desc {
			info.IdxNum = historyPlanDescending
		}
	}
	if info.ColUsed&(1<<table.index["payload"]) != 0 {
		info.IdxNum |= historyPlanFull
	}
	return nil
}

func (table *historyVtab) Open() (vtab.Cursor, error) { return &historyCursor{table: table}, nil }
func (table *historyVtab) Disconnect() error          { return table.db.Close() }
func (table *historyVtab) Destroy() error             { return table.db.Close() }

type historyConstraint struct {
	column, operator string
	value            driver.Value
}

type historyBlockMeta struct {
	id, fromNS, toNS int64
	runID            string
}

type historyDecodedBlock struct {
	meta historyBlockMeta
	full bool
	used uint64
	rows []historyDecodedRow
	// bySample은 top_samples에서는 id, top_process_samples에서는 sample_id로 행을 찾는다.
	bySample map[int64][]int
}

// historyDecodedRow의 values는 table의 columns 순서다. payload는 full로 푼 블록에만 있다.
type historyDecodedRow struct {
	id, sampleID, timeNS int64
	values               []any
	payload              []byte
}

// historyVtabRow는 main의 행이면 values를, 블록의 행이면 block을 갖는다.
type historyVtabRow struct {
	id, timeNS int64
	values     []any
	runID      string
	block      *historyDecodedRow
}

type historyCursor struct {
	table      *historyVtab
	tx         *sql.Tx
	descending bool
	full       bool
	used       uint64
	// hot은 main에 행이 있는 구간이다.
	hot         map[int64]bool
	constraints []historyConstraint
	windows     []int64
	blocks      map[int64][]historyBlockMeta
	rows        []historyVtabRow
	position    int
}

func (cursor *historyCursor) Filter(plan int, planText string, values []vtab.Value) error {
	cursor.Close()
	cursor.descending, cursor.full = plan&historyPlanDescending != 0, plan&historyPlanFull != 0
	cursor.constraints, cursor.windows, cursor.blocks, cursor.rows, cursor.position = nil, nil, map[int64][]historyBlockMeta{}, nil, 0
	cursor.hot = map[int64]bool{}
	used, planText, _ := strings.Cut(planText, ";")
	columns, err := strconv.ParseUint(used, 16, 64)
	if err != nil {
		return err
	}
	cursor.used = columns
	if planText != "" {
		for i, term := range strings.Split(planText, ",") {
			column, operator, _ := strings.Cut(term, " ")
			// 다른 type의 값은 거르는 데 쓰지 않는다. SQLite가 조건을 확인한다.
			switch values[i].(type) {
			case int64:
				if column != "run_id" {
					cursor.constraints = append(cursor.constraints, historyConstraint{column, operator, values[i]})
				}
			case string:
				if column == "run_id" {
					cursor.constraints = append(cursor.constraints, historyConstraint{column, operator, values[i]})
				}
			}
		}
	}
	// 압축은 행을 블록으로 옮긴다. 목록과 행을 한 transaction에서 읽어야 그 사이의 압축으로 행이 빠지지 않는다.
	tx, err := cursor.table.db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	cursor.tx = tx
	if err := cursor.listWindows(); err != nil {
		return err
	}
	return cursor.fill()
}

// timeBounds는 조건이 허용하는 time_ns의 범위다.
func (cursor *historyCursor) timeBounds() (int64, int64) {
	from, to := int64(math.MinInt64), int64(math.MaxInt64)
	for _, constraint := range cursor.constraints {
		if constraint.column != "time_ns" {
			continue
		}
		value := constraint.value.(int64)
		if constraint.operator != "<" && constraint.operator != "<=" && value > from {
			from = value
		}
		if constraint.operator != ">" && constraint.operator != ">=" && value < to {
			to = value
		}
	}
	return from, to
}

func (cursor *historyCursor) where() ([]string, []any) {
	var conditions []string
	var values []any
	for _, constraint := range cursor.constraints {
		conditions = append(conditions, constraint.column+constraint.operator+"?")
		values = append(values, constraint.value)
	}
	return conditions, values
}

func historyWhere(conditions []string) string {
	if len(conditions) == 0 {
		return ""
	}
	return " WHERE " + strings.Join(conditions, " AND ")
}

// listWindows는 조건에 맞을 수 있는 시간 구간과 그 구간의 블록을 모은다.
func (cursor *historyCursor) listWindows() error {
	from, to := cursor.timeBounds()
	conditions, values := []string{"to_ns>=?", "from_ns<=?"}, []any{from, to}
	for _, constraint := range cursor.constraints {
		switch {
		case constraint.column == "run_id":
			conditions, values = append(conditions, "run_id=?"), append(values, constraint.value)
		case constraint.column == "sample_id" || constraint.column == "id" && !cursor.table.processes:
			conditions, values = append(conditions, "min_sample_id<=?", "max_sample_id>=?"), append(values, constraint.value, constraint.value)
		}
	}
	rows, err := cursor.tx.Query("SELECT id, run_id, from_ns, to_ns, format FROM top_blocks"+historyWhere(conditions)+" ORDER BY id", values...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var meta historyBlockMeta
		var format int
		if err := rows.Scan(&meta.id, &meta.runID, &meta.fromNS, &meta.toNS, &format); err != nil {
			return err
		}
		if format != historyBlockFormat {
			return fmt.Errorf("%w: format %d", errHistoryBlock, format)
		}
		window := meta.fromNS / historyBlockSpan
		cursor.blocks[window] = append(cursor.blocks[window], meta)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for window := range cursor.blocks {
		cursor.windows = append(cursor.windows, window)
	}
	hotConditions, hotValues := cursor.where()
	hot, err := cursor.tx.Query(fmt.Sprintf("SELECT DISTINCT time_ns/%d FROM main.%s%s", historyBlockSpan, cursor.table.name, historyWhere(hotConditions)), hotValues...)
	if err != nil {
		return err
	}
	defer hot.Close()
	for hot.Next() {
		var window int64
		if err := hot.Scan(&window); err != nil {
			return err
		}
		cursor.windows = append(cursor.windows, window)
		cursor.hot[window] = true
	}
	slices.Sort(cursor.windows)
	cursor.windows = slices.Compact(cursor.windows)
	if cursor.descending {
		slices.Reverse(cursor.windows)
	}
	return hot.Err()
}

// fill은 행이 있는 다음 구간을 읽는다.
func (cursor *historyCursor) fill() error {
	for cursor.position >= len(cursor.rows) && len(cursor.windows) > 0 {
		window := cursor.windows[0]
		cursor.windows = cursor.windows[1:]
		cursor.rows, cursor.position = cursor.rows[:0], 0
		if cursor.hot[window] {
			if err := cursor.readHot(window); err != nil {
				return err
			}
		}
		for _, meta := range cursor.blocks[window] {
			if err := cursor.readBlock(meta); err != nil {
				return err
			}
		}
		slices.SortFunc(cursor.rows, func(a, b historyVtabRow) int {
			order := cmp.Or(cmp.Compare(a.timeNS, b.timeNS), cmp.Compare(a.id, b.id))
			if cursor.descending {
				return -order
			}
			return order
		})
	}
	return nil
}

func (cursor *historyCursor) readHot(window int64) error {
	conditions, values := cursor.where()
	conditions = append(conditions, "time_ns>=?", "time_ns<?")
	values = append(values, window*historyBlockSpan, (window+1)*historyBlockSpan)
	rows, err := cursor.tx.Query("SELECT "+strings.Join(cursor.table.selection, ", ")+" FROM main."+cursor.table.name+historyWhere(conditions), values...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		row := historyVtabRow{values: make([]any, len(cursor.table.columns))}
		targets := make([]any, len(row.values))
		for i := range targets {
			targets[i] = &row.values[i]
		}
		if err := rows.Scan(targets...); err != nil {
			return err
		}
		row.id, _ = row.values[cursor.table.index["id"]].(int64)
		row.timeNS, _ = row.values[cursor.table.index["time_ns"]].(int64)
		cursor.rows = append(cursor.rows, row)
	}
	return rows.Err()
}

func (cursor *historyCursor) readBlock(meta historyBlockMeta) error {
	block, err := cursor.table.decoded(cursor.tx, meta, cursor.used, cursor.full)
	if err != nil {
		return err
	}
	from, to := cursor.timeBounds()
	add := func(index int) {
		row := &block.rows[index]
		if row.timeNS >= from && row.timeNS <= to {
			cursor.rows = append(cursor.rows, historyVtabRow{id: row.id, timeNS: row.timeNS, runID: meta.runID, block: row})
		}
	}
	for _, constraint := range cursor.constraints {
		if constraint.column == "sample_id" || constraint.column == "id" && !cursor.table.processes {
			for _, index := range block.bySample[constraint.value.(int64)] {
				add(index)
			}
			return nil
		}
	}
	for index := range block.rows {
		add(index)
	}
	return nil
}

// decoded는 블록을 풀거나 풀어 둔 것을 돌려준다. 블록은 바뀌지 않지만 지운 블록의 ID는 다시 쓰일 수 있어
// 목록의 값 전체로 찾는다.
func (table *historyVtab) decoded(tx *sql.Tx, meta historyBlockMeta, used uint64, full bool) (*historyDecodedBlock, error) {
	table.mutex.Lock()
	defer table.mutex.Unlock()
	for i, block := range table.cache {
		if block.meta == meta && (block.full || !full) && used&^block.used == 0 {
			table.cache = append(slices.Delete(table.cache, i, i+1), block)
			return block, nil
		}
	}
	rows, err := table.readRows(tx, meta.id, used, full)
	if err != nil {
		return nil, err
	}
	block := &historyDecodedBlock{meta: meta, full: full, used: used, rows: rows, bySample: map[int64][]int{}}
	for i, row := range rows {
		block.bySample[row.sampleID] = append(block.bySample[row.sampleID], i)
	}
	if len(table.cache) == historyBlockCache {
		table.cache = slices.Delete(table.cache, 0, 1)
	}
	table.cache = append(table.cache, block)
	return block, nil
}

func (table *historyVtab) readRows(tx *sql.Tx, id int64, used uint64, full bool) ([]historyDecodedRow, error) {
	columns, frame := "host_columns", "host"
	if table.processes {
		columns, frame = "process_columns", "processes"
	}
	var packed, payloads []byte
	selection := columns + ", NULL"
	if full {
		selection = columns + ", " + frame
	}
	if err := tx.QueryRow("SELECT "+selection+" FROM top_blocks WHERE id=?", id).Scan(&packed, &payloads); err != nil {
		return nil, err
	}
	stored, err := decodeHistoryColumns(packed, func(name string) bool {
		// 행을 찾고 순서를 정하는 열은 늘 읽는다. command_folded는 command에서 만든다.
		if name == "id" || name == "time_ns" || name == "sample_id" {
			return true
		}
		column, ok := table.index[name]
		if name == "command" && used&(1<<table.index["command_folded"]) != 0 {
			return true
		}
		// ColUsed의 마지막 bit는 그 뒤의 모든 column이다.
		return ok && used&(1<<min(column, 63)) != 0
	})
	if err != nil {
		return nil, err
	}
	rows := make([]historyDecodedRow, stored.rows)
	for i := range rows {
		rows[i].values = make([]any, len(table.columns))
	}
	// 저장한 뒤 table에 더한 column은 블록에 없어 NULL이다.
	for name, values := range stored.columns {
		if column, ok := table.index[name]; ok {
			for i, value := range values {
				rows[i].values[column] = value
			}
		}
	}
	for i := range rows {
		rows[i].id, _ = stored.value("id", i).(int64)
		rows[i].timeNS, _ = stored.value("time_ns", i).(int64)
		rows[i].sampleID = rows[i].id
		if table.processes {
			rows[i].sampleID, _ = stored.value("sample_id", i).(int64)
			// command_folded는 저장하지 않고 command에서 만든다.
			command, _ := stored.value("command", i).(string)
			rows[i].values[table.index["command_folded"]] = strings.ToLower(command)
		}
	}
	if !full {
		return rows, nil
	}
	decoded, err := decodeHistoryBlock(payloads)
	if err != nil {
		return nil, err
	}
	byID := make(map[int64][]byte, len(decoded))
	for _, row := range decoded {
		byID[row.id] = row.payload
	}
	for i := range rows {
		if rows[i].payload = byID[rows[i].id]; rows[i].payload == nil {
			return nil, fmt.Errorf("%w: row without a payload", errHistoryBlock)
		}
	}
	return rows, nil
}

func (cursor *historyCursor) Next() error {
	cursor.position++
	return cursor.fill()
}

func (cursor *historyCursor) Eof() bool { return cursor.position >= len(cursor.rows) }

func (cursor *historyCursor) Rowid() (int64, error) { return cursor.rows[cursor.position].id, nil }

func (cursor *historyCursor) Column(column int) (vtab.Value, error) {
	row := &cursor.rows[cursor.position]
	if row.block == nil {
		return row.values[column], nil
	}
	switch cursor.table.columns[column] {
	case "run_id":
		return row.runID, nil
	case "payload":
		return string(row.block.payload), nil
	default:
		return row.block.values[column], nil
	}
}

func (cursor *historyCursor) Close() error {
	if cursor.tx == nil {
		return nil
	}
	err := cursor.tx.Rollback()
	cursor.tx = nil
	return err
}
