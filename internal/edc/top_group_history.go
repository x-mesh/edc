package edc

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"
)

const (
	topGroupHistoryLimit = 10000
	topGroupHistoryPage  = 200
	// 한 시각의 sample이 page보다 많으면 serve가 그 시각을 통째로 보내므로, 본문 상한은 page 크기보다 넉넉하게 둔다.
	topGroupHistoryBodyLimit = 64 << 20
	// serve는 page 하나를 topServeHistoryTimeout 안에 읽는다. 그보다 길게 기다려야 느린 page를 unreachable로 오인하지 않는다.
	topGroupHistoryTimeout = 3 * topServeHistoryTimeout
	topGroupStateNoHistory = "no_history"
	topGroupStateTruncated = "truncated"
	// topGroupStateUnsupported는 serve가 --step을 모르는 이전 판이라는 뜻이다.
	topGroupStateUnsupported = "unsupported"
)

type topGroupHistoryWindow struct {
	from, to time.Time
	limit    int
	step     time.Duration
}

// topGroupHistoryRange는 --since나 --from, --to를 요청할 구간으로 바꾼다. 모든 호스트와 page가 같은 구간을 쓴다.
func topGroupHistoryRange(since time.Duration, from, to string, now time.Time) (time.Time, time.Time, error) {
	if since > 0 {
		return now.Add(-since).UTC(), now.UTC(), nil
	}
	end, err := parseHistoryTime(to)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	if end.IsZero() {
		end = now.UTC()
	}
	start, err := parseHistoryTime(from)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	if start.IsZero() {
		start = end.Add(-topServeHistorySpan)
	}
	if !start.Before(end) {
		return time.Time{}, time.Time{}, fmt.Errorf("%s", T("history.error.time"))
	}
	return start, end, nil
}

// checkTopGroupHistory는 기간 옵션을 검사해 읽을 구간을 정한다. 잘못이면 stderr에 쓸 문구를 돌려준다.
func checkTopGroupHistory(given map[string]bool, group bool, since time.Duration, from, to string, limit int, step time.Duration, now time.Time) (history bool, start, end time.Time, problem string) {
	history = given["since"] || given["from"] || given["to"]
	if !group {
		for _, name := range []string{"since", "from", "to", "limit", "step"} {
			if given[name] {
				return false, start, end, T("observe.top.group_needed", "--"+name)
			}
		}
		return false, start, end, ""
	}
	if !history {
		for _, name := range []string{"limit", "step"} {
			if given[name] {
				return false, start, end, T("observe.top.history_needed", "--"+name)
			}
		}
		return false, start, end, ""
	}
	for _, name := range topGroupHistoryConflicts {
		if given[name] {
			return true, start, end, T("observe.top.history_conflict", "--"+name)
		}
	}
	switch {
	case given["since"] && (given["from"] || given["to"]):
		return true, start, end, T("observe.top.since_conflict")
	case given["since"] && since <= 0:
		return true, start, end, T("observe.top.since_minimum")
	case limit < 1:
		return true, start, end, T("observe.top.limit_minimum")
	case given["step"] && step < topServeHistoryStepMin:
		return true, start, end, T("observe.top.step_minimum", topServeHistoryStepMin)
	}
	start, end, err := topGroupHistoryRange(since, from, to, now)
	if err != nil {
		return true, start, end, T("history.error.time")
	}
	return true, start, end, ""
}

// topGroupHistoryConflicts는 --since, --from, --to와 함께 쓸 수 없는 옵션이다. 기록된 sample에는 process 순위가 없고, 구간은 한 번만 읽는다.
var topGroupHistoryConflicts = []string{"count", "interval", "interactive", "top", "sort"}

// topGroupHistoryLine은 --json의 한 줄이다. sample 줄과 --step의 bucket 줄은 state가 ok다.
// 실패하거나 limit에서 멈춘 호스트는 마지막에 sample과 bucket이 없는 줄을 하나 더 쓴다.
type topGroupHistoryLine struct {
	Host   string          `json:"host"`
	State  string          `json:"state"`
	Detail string          `json:"detail,omitempty"`
	Sample json.RawMessage `json:"sample,omitempty"`
	Bucket json.RawMessage `json:"bucket,omitempty"`
	// Next는 limit에서 멈췄을 때 이어 읽을 --from 시각이다.
	Next *time.Time `json:"next,omitempty"`
}

type topGroupHistoryReply struct {
	SchemaVersion int               `json:"schema_version"`
	Samples       []json.RawMessage `json:"samples"`
	StepS         float64           `json:"step_s"`
	Buckets       []json.RawMessage `json:"buckets"`
	Next          *time.Time        `json:"next"`
}

// topGroupHistorySample은 page의 항목 하나다. --step이면 bucket이 있고 metrics는 비어 있다.
type topGroupHistorySample struct {
	raw     json.RawMessage
	metrics topGroupMetrics
	bucket  *topServeHistoryBucket
}

func topGroupHistoryEnd(result topGroupResult) topGroupHistoryLine {
	return topGroupHistoryLine{Host: result.Host, State: result.State, Detail: result.Detail}
}

// historyPage는 /v1/history의 page 하나를 읽는다. 실패하면 line에 상태가 있다.
func (client topGroupClient) historyPage(ctx context.Context, target topGroupTarget, from, to time.Time, limit int, step time.Duration) ([]topGroupHistorySample, *time.Time, topGroupHistoryLine) {
	ctx, cancel := context.WithTimeout(ctx, topGroupHistoryTimeout)
	defer cancel()
	query := url.Values{
		"from":  {from.UTC().Format(time.RFC3339Nano)},
		"to":    {to.UTC().Format(time.RFC3339Nano)},
		"limit": {strconv.Itoa(limit)},
	}
	if step > 0 {
		query.Set("step", step.String())
	}
	failed := func(state, detail string) ([]topGroupHistorySample, *time.Time, topGroupHistoryLine) {
		return nil, nil, topGroupHistoryLine{Host: target.name, State: state, Detail: detail}
	}
	response, err := client.get(ctx, target.endpoint+topServeHistoryPath+"?"+query.Encode(), "application/json")
	if err != nil {
		return failed(topGroupStateDown, topGroupDownDetail(err))
	}
	defer response.Body.Close()
	// serve가 -w 없이 돌거나 /v1/history 이전 판이면 404다. invalid로 두면 원인을 알 수 없다.
	if response.StatusCode == http.StatusNotFound {
		return failed(topGroupStateNoHistory, T("topgroup.detail.no_history"))
	}
	// 이전 판 serve는 모르는 step에 400을 준다. from, to, limit, step은 serve와 같은 범위로 미리 검사했으므로 다른 원인은 없다.
	if step > 0 && response.StatusCode == http.StatusBadRequest {
		return failed(topGroupStateUnsupported, T("topgroup.detail.step_unsupported"))
	}
	if response.StatusCode != http.StatusOK {
		return nil, nil, topGroupHistoryEnd(topGroupStatusResult(target.name, response.StatusCode))
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, topGroupHistoryBodyLimit+1))
	if err != nil {
		return failed(topGroupStateDown, topGroupDownDetail(err))
	}
	if len(body) > topGroupHistoryBodyLimit {
		return failed(topGroupStateInvalid, T("topgroup.detail.too_large", topGroupHistoryBodyLimit))
	}
	var reply topGroupHistoryReply
	if json.Unmarshal(body, &reply) != nil {
		return failed(topGroupStateInvalid, T("topgroup.detail.decode"))
	}
	if reply.SchemaVersion != topServeSchemaVersion {
		return failed(topGroupStateSchema, T("topgroup.detail.schema", reply.SchemaVersion, topServeSchemaVersion))
	}
	if step > 0 {
		// step_s가 다르면 step을 무시하고 sample을 보낸 serve다.
		if reply.StepS != step.Seconds() {
			return failed(topGroupStateInvalid, T("topgroup.detail.decode"))
		}
		buckets := make([]topGroupHistorySample, 0, len(reply.Buckets))
		for _, raw := range reply.Buckets {
			var bucket topServeHistoryBucket
			if json.Unmarshal(raw, &bucket) != nil || bucket.Start.IsZero() || bucket.Count < 1 {
				return failed(topGroupStateInvalid, T("topgroup.detail.decode"))
			}
			buckets = append(buckets, topGroupHistorySample{raw: raw, bucket: &bucket})
		}
		return buckets, reply.Next, topGroupHistoryLine{}
	}
	samples := make([]topGroupHistorySample, 0, len(reply.Samples))
	for _, raw := range reply.Samples {
		var stamp struct {
			Time time.Time `json:"time"`
		}
		var metrics topGroupMetrics
		if json.Unmarshal(raw, &stamp) != nil || json.Unmarshal(raw, &metrics) != nil || stamp.Time.IsZero() {
			return failed(topGroupStateInvalid, T("topgroup.detail.decode"))
		}
		samples = append(samples, topGroupHistorySample{raw: raw, metrics: metrics})
	}
	return samples, reply.Next, topGroupHistoryLine{}
}

// history는 호스트 하나의 구간을 next가 없을 때까지, 또는 limit건까지 page로 읽어 sample마다 emit을 부른다.
// 돌려주는 줄은 끝난 상태이고, 오류는 emit의 오류다.
func (client topGroupClient) history(ctx context.Context, target topGroupTarget, window topGroupHistoryWindow, emit func(topGroupHistorySample) error) (topGroupHistoryLine, error) {
	cursor, count := window.from, 0
	for {
		samples, next, failure := client.historyPage(ctx, target, cursor, window.to, min(topGroupHistoryPage, window.limit-count), window.step)
		if failure.State != "" {
			return failure, nil
		}
		for _, sample := range samples {
			if err := emit(sample); err != nil {
				return topGroupHistoryLine{}, err
			}
		}
		count += len(samples)
		if next == nil {
			return topGroupHistoryLine{Host: target.name, State: topGroupStateOK}, nil
		}
		// 빈 page에 next가 붙으면 count가 늘지 않아 limit에 닿지 않는다. serve는 그런 page를 보내지 않는다.
		if len(samples) == 0 || !next.After(cursor) || !next.Before(window.to) {
			return topGroupHistoryLine{Host: target.name, State: topGroupStateInvalid, Detail: T("topgroup.detail.stalled")}, nil
		}
		cursor = *next
		if count >= window.limit {
			at := cursor.UTC()
			detail := T("topgroup.detail.truncated", window.limit, at.Format(time.RFC3339Nano))
			if step := topGroupHistoryStepHours(window); window.step == 0 && step > 0 {
				detail = T("topgroup.detail.truncated_samples", window.limit, step, at.Format(time.RFC3339Nano))
			}
			return topGroupHistoryLine{Host: target.name, State: topGroupStateTruncated, Detail: detail, Next: &at}, nil
		}
	}
}

// topGroupHistoryStepHours는 window 전체가 limit개 이하의 구간에 들어가는 가장 짧은 --step을 시간 단위로 준다. --step에서는 limit이 구간 수를
// 세므로, 더 짧은 step을 권하면 다시 truncated가 된다. 구간은 UTC 기준 step 배수에서 시작한다. 맞는 step이 없으면 0이다.
func topGroupHistoryStepHours(window topGroupHistoryWindow) int64 {
	hour := time.Hour.Nanoseconds()
	first, last := window.from.UnixNano()/hour, (window.to.UnixNano()-1)/hour
	for _, step := range []int64{1, 2, 3, 6, 12, 24, 48, 96, 168, 336, 672} {
		if last/step-first/step < int64(window.limit) {
			return step
		}
	}
	return 0
}

type topGroupHistoryStat struct {
	sum, max float64
	count    int
}

func (stat *topGroupHistoryStat) add(value *float64) {
	if value == nil {
		return
	}
	if stat.count == 0 || *value > stat.max {
		stat.max = *value
	}
	stat.sum += *value
	stat.count++
}

// span은 serve가 구간마다 보내는 평균과 최대다. 값이 없으면 0이지만, serve의 표본에는 이 지표가 늘 있다.
func (stat topGroupHistoryStat) span() topServeHistoryRange {
	if stat.count == 0 {
		return topServeHistoryRange{}
	}
	return topServeHistoryRange{Avg: stat.sum / float64(stat.count), Max: stat.max}
}

func (stat topGroupHistoryStat) cell(format func(float64) string) string {
	if stat.count == 0 {
		return "-"
	}
	return format(stat.sum/float64(stat.count)) + "/" + format(stat.max)
}

func topGroupSum(first, second *float64) *float64 {
	if first == nil || second == nil {
		return nil
	}
	total := *first + *second
	return &total
}

// topGroupHistorySummary는 표 한 줄이다. sample을 쌓지 않고 합, 최댓값, 건수만 더한다. --step이면 받은 구간을 buckets에 둔다.
type topGroupHistorySummary struct {
	end                          topGroupHistoryLine
	samples                      int
	cpu, memory, load, disk, net topGroupHistoryStat
	buckets                      []topServeHistoryBucket
}

func (summary *topGroupHistorySummary) add(metrics topGroupMetrics) {
	summary.samples++
	summary.cpu.add(metrics.cpu())
	summary.memory.add(metrics.Memory)
	summary.load.add(metrics.Load)
	summary.disk.add(topGroupSum(metrics.DiskRead, metrics.DiskWrite))
	summary.net.add(topGroupSum(metrics.NetIn, metrics.NetOut))
}

// runTopGroupHistory는 모든 호스트의 구간을 함께 읽는다. JSON은 받는 대로 sample마다 한 줄을 쓰고, 표는 끝난 뒤 호스트마다 요약 한 줄을 쓴다.
// 모든 호스트가 ok나 truncated면 0, 아니면 1이다. 끝나기 전에 멈춰도 1이다.
func runTopGroupHistory(ctx context.Context, options topGroupOptions, client topGroupClient, targets []topGroupTarget, writer io.Writer) int {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	window := topGroupHistoryWindow{from: options.from, to: options.to, limit: options.limit, step: options.step}
	summaries := make([]topGroupHistorySummary, len(targets))
	encoder := json.NewEncoder(writer)
	var lock sync.Mutex
	var writeErr error
	write := func(line topGroupHistoryLine) error {
		lock.Lock()
		defer lock.Unlock()
		if writeErr != nil {
			return writeErr
		}
		if err := encoder.Encode(line); err != nil {
			// 출력이 닫히면 남은 호스트의 page도 멈춘다.
			writeErr = err
			cancel()
		}
		return writeErr
	}
	slots := make(chan struct{}, topGroupParallel)
	var group sync.WaitGroup
	for index, target := range targets {
		group.Add(1)
		slots <- struct{}{}
		go func() {
			defer group.Done()
			defer func() { <-slots }()
			summary := &summaries[index]
			end, err := client.history(ctx, target, window, func(sample topGroupHistorySample) error {
				if sample.bucket != nil {
					summary.buckets = append(summary.buckets, *sample.bucket)
					if options.json {
						return write(topGroupHistoryLine{Host: target.name, State: topGroupStateOK, Bucket: sample.raw})
					}
					return nil
				}
				summary.add(sample.metrics)
				if options.json {
					return write(topGroupHistoryLine{Host: target.name, State: topGroupStateOK, Sample: sample.raw})
				}
				return nil
			})
			// 취소된 요청은 호스트의 실패가 아니므로 끝줄을 쓰지 않는다.
			if err != nil || ctx.Err() != nil {
				return
			}
			summary.end = end
			if options.json && end.State != topGroupStateOK {
				write(end)
			}
		}()
	}
	group.Wait()
	if writeErr != nil {
		fmt.Fprintln(options.stderr, T("topgroup.error.write", writeErr))
		return 1
	}
	// Ctrl-C로 멈추면 끝나지 않은 호스트가 있으므로 결과가 온전하지 않다.
	if ctx.Err() != nil {
		return 1
	}
	if !options.json {
		write := writeTopGroupHistoryTable
		if options.step > 0 {
			write = func(writer io.Writer, summaries []topGroupHistorySummary, header bool) error {
				return writeTopGroupHistoryBuckets(writer, summaries, header, options.step, time.Local)
			}
		}
		if err := write(writer, summaries, !options.noHeader); err != nil {
			fmt.Fprintln(options.stderr, T("topgroup.error.write", err))
			return 1
		}
	}
	for _, summary := range summaries {
		if summary.end.State != topGroupStateOK && summary.end.State != topGroupStateTruncated {
			return 1
		}
	}
	return 0
}

func writeTopGroupHistoryTable(writer io.Writer, summaries []topGroupHistorySummary, header bool) error {
	rows := make([][]string, 0, len(summaries)+1)
	if header {
		rows = append(rows, []string{T("topgroup.column.host"), T("topgroup.column.state"), T("topgroup.column.samples"),
			T("topgroup.column.cpu_range"), T("topgroup.column.mem_range"), T("topgroup.column.load_range"),
			T("topgroup.column.disk_range"), T("topgroup.column.net_range"), T("topgroup.column.detail")})
	}
	percent := func(value float64) string { return fmt.Sprintf("%.1f", value) }
	load := func(value float64) string { return fmt.Sprintf("%.2f", value) }
	for _, summary := range summaries {
		rows = append(rows, []string{
			viewSanitize(summary.end.Host), T("topgroup.state." + summary.end.State), strconv.Itoa(summary.samples),
			summary.cpu.cell(percent), summary.memory.cell(percent), summary.load.cell(load),
			summary.disk.cell(formatRate), summary.net.cell(formatRate), viewSanitize(summary.end.Detail),
		})
	}
	return writeTopGroupRows(writer, rows)
}

// writeTopGroupHistoryBuckets는 --step의 표다. 호스트마다 구간 시각 순서로 한 행씩 쓴다. 구간이 없거나 ok로 끝나지 않은 호스트는 상태와 원인을 담은 행을 하나 더 쓴다.
func writeTopGroupHistoryBuckets(writer io.Writer, summaries []topGroupHistorySummary, header bool, step time.Duration, location *time.Location) error {
	rows := [][]string{}
	if header {
		rows = append(rows, []string{T("topgroup.column.host"), T("topgroup.column.state"), T("topgroup.column.start"), T("topgroup.column.samples"),
			T("topgroup.column.cpu_range"), T("topgroup.column.mem_range"), T("topgroup.column.load_range"),
			T("topgroup.column.disk_range"), T("topgroup.column.net_range"), T("topgroup.column.detail")})
	}
	layout := "01-02 15:04"
	if step%time.Minute != 0 {
		layout = "01-02 15:04:05"
	}
	span := func(value topServeHistoryRange, format func(float64) string) string {
		return format(value.Avg) + "/" + format(value.Max)
	}
	percent := func(value float64) string { return fmt.Sprintf("%.1f", value) }
	load := func(value float64) string { return fmt.Sprintf("%.2f", value) }
	for _, summary := range summaries {
		host := viewSanitize(summary.end.Host)
		for _, bucket := range summary.buckets {
			rows = append(rows, []string{host, T("topgroup.state." + topGroupStateOK), bucket.Start.In(location).Format(layout), strconv.Itoa(bucket.Count),
				span(bucket.CPU, percent), span(bucket.Memory, percent), span(bucket.Load, load),
				span(bucket.Disk, formatRate), span(bucket.Net, formatRate), ""})
		}
		if summary.end.State != topGroupStateOK || len(summary.buckets) == 0 {
			rows = append(rows, []string{host, T("topgroup.state." + summary.end.State), "-", "-", "-", "-", "-", "-", "-", viewSanitize(summary.end.Detail)})
		}
	}
	return writeTopGroupRows(writer, rows)
}
