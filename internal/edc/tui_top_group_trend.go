package edc

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// topGroupTrend는 추이를 그리는 지표다. 0은 추이 칸이 아니다.
type topGroupTrend int

const (
	topGroupTrendNone topGroupTrend = iota
	topGroupTrendCPU
	topGroupTrendMemory
	topGroupTrendLoad
	topGroupTrendDisk
	topGroupTrendNet
	topGroupTrends
)

const (
	// topGroupTrendStep은 막대 하나의 구간이다. 1초 값은 흔들림이 커서 추이로 읽히지 않는다.
	topGroupTrendStep = time.Minute
	// topGroupTrendLength는 호스트마다 남기는 구간 수다. 상세 화면이 이만큼 그린다.
	topGroupTrendLength = 60
	// topGroupTrendWidth는 목록의 추이 칸 너비다.
	topGroupTrendWidth = 12
)

// topGroupTrendBucket은 구간 하나에 받은 값의 합, 최댓값, 건수다. 막대는 평균을 그린다.
type topGroupTrendBucket struct {
	start time.Time
	stats [topGroupTrends]topGroupHistoryStat
}

type topGroupTrendSeedMsg struct {
	index   int
	buckets []topServeHistoryBucket
}

// record는 새 표본을 그 구간에 더한다. 앞 model이 같은 배열을 보므로 마지막 구간도 제자리에서 바꾸지 않고 새 slice를 만든다.
func (host *topGroupHostRow) record(result topGroupResult) {
	sample, metrics := result.Sample, result.metrics
	if sample.Cores > 0 {
		host.cores = sample.Cores
	}
	start := sample.Time.Truncate(topGroupTrendStep)
	trend := append([]topGroupTrendBucket(nil), host.trend...)
	if count := len(trend); count == 0 || trend[count-1].start.Before(start) {
		trend = append(trend, topGroupTrendBucket{start: start})
	} else if !trend[count-1].start.Equal(start) {
		// 시계가 뒤로 간 표본은 지난 구간에 넣지 않는다.
		return
	}
	last := &trend[len(trend)-1]
	last.stats[topGroupTrendCPU].add(metrics.cpu())
	last.stats[topGroupTrendMemory].add(metrics.Memory)
	last.stats[topGroupTrendLoad].add(metrics.Load)
	last.stats[topGroupTrendDisk].add(topGroupSum(metrics.DiskRead, metrics.DiskWrite))
	last.stats[topGroupTrendNet].add(topGroupSum(metrics.NetIn, metrics.NetOut))
	host.trend = trend[max(0, len(trend)-topGroupTrendLength):]
}

// seed는 serve가 기록한 구간으로 화면을 열기 전의 추이를 채운다. 같은 분은 serve 쪽이 더 많은 표본을 셌으므로 serve 쪽을 쓰고,
// 기록에 없는 분의 실시간 구간은 남긴다.
func (host *topGroupHostRow) seed(buckets []topServeHistoryBucket) {
	if len(buckets) == 0 {
		return
	}
	var trend []topGroupTrendBucket
	for _, bucket := range buckets {
		converted := topGroupTrendBucket{start: bucket.Start.Truncate(topGroupTrendStep)}
		for trendIndex, span := range map[topGroupTrend]topServeHistoryRange{topGroupTrendCPU: bucket.CPU, topGroupTrendMemory: bucket.Memory,
			topGroupTrendLoad: bucket.Load, topGroupTrendDisk: bucket.Disk, topGroupTrendNet: bucket.Net} {
			converted.stats[trendIndex] = topGroupHistoryStat{sum: span.Avg * float64(bucket.Count), max: span.Max, count: bucket.Count}
		}
		trend = append(trend, converted)
	}
	recorded := map[time.Time]bool{}
	for _, bucket := range trend {
		recorded[bucket.start] = true
	}
	for _, bucket := range host.trend {
		if !recorded[bucket.start] {
			trend = append(trend, bucket)
		}
	}
	sort.SliceStable(trend, func(left, right int) bool { return trend[left].start.Before(trend[right].start) })
	host.trend, host.seeded = trend[max(0, len(trend)-topGroupTrendLength):], true
}

// trendSeed는 serve 기록에서 지난 topGroupTrendLength개 구간을 읽는다. -w 없이 도는 serve나 step을 모르는 이전 판이면
// ok가 false이고, 화면은 연 때부터 쌓는다. 상세 화면 제목이 어느 쪽인지 보인다.
func (client topGroupClient) trendSeed(ctx context.Context, target topGroupTarget, now time.Time) ([]topServeHistoryBucket, bool) {
	from := now.Truncate(topGroupTrendStep).Add(-(topGroupTrendLength - 1) * topGroupTrendStep)
	samples, _, failure := client.historyPage(ctx, target, from, now, topGroupTrendLength, topGroupTrendStep)
	if failure.State != "" {
		return nil, false
	}
	buckets := make([]topServeHistoryBucket, 0, len(samples))
	for _, sample := range samples {
		buckets = append(buckets, *sample.bucket)
	}
	return buckets, true
}

// seedTrends는 호스트마다 serve 기록을 따로 읽어 index와 함께 보낸다. 늦게 답하는 호스트가 다른 호스트를 기다리게 하지 않는다.
func (client topGroupClient) seedTrends(ctx context.Context, targets []topGroupTarget, now time.Time, send func(tea.Msg)) {
	for index, target := range targets {
		go func() {
			if buckets, ok := client.trendSeed(ctx, target, now); ok {
				send(topGroupTrendSeedMsg{index: index, buckets: buckets})
			}
		}()
	}
}

// ceiling은 막대의 맨 위 값이다. 백분율은 100, load는 코어 수로 고정해 작은 흔들림이 막대 전체로 커 보이지 않게 한다.
// 단위가 없는 속도는 보이는 구간의 최댓값이다.
func (host topGroupHostRow) ceiling(trend topGroupTrend) float64 {
	switch trend {
	case topGroupTrendCPU, topGroupTrendMemory:
		return 100
	case topGroupTrendLoad:
		return float64(max(1, host.cores))
	}
	return 0
}

// shown은 width칸 그래프에 들어가는 구간과 첫 칸의 시각이다. 가로축은 시간이라 빈 분도 한 칸을 차지한다.
func (host topGroupHostRow) shown(width int) ([]topGroupTrendBucket, time.Time) {
	if len(host.trend) == 0 || width <= 0 {
		return nil, time.Time{}
	}
	first := host.trend[len(host.trend)-1].start.Add(-time.Duration(width-1) * topGroupTrendStep)
	if oldest := host.trend[0].start; oldest.After(first) {
		first = oldest
	}
	start := sort.Search(len(host.trend), func(index int) bool { return !host.trend[index].start.Before(first) })
	return host.trend[start:], first
}

// averages는 그래프 칸마다의 평균이다. 표본이 없는 칸은 NaN이다.
func (host topGroupHostRow) averages(trend topGroupTrend, width int) []float64 {
	buckets, first := host.shown(width)
	if len(buckets) == 0 {
		return nil
	}
	values := make([]float64, int(buckets[len(buckets)-1].start.Sub(first)/topGroupTrendStep)+1)
	for index := range values {
		values[index] = math.NaN()
	}
	for _, bucket := range buckets {
		if stat := bucket.stats[trend]; stat.count > 0 {
			values[int(bucket.start.Sub(first)/topGroupTrendStep)] = stat.sum / float64(stat.count)
		}
	}
	return values
}

// sparkline은 구간 평균을 그린다. 값이 ceiling을 넘으면 맨 위 막대다.
func (host topGroupHostRow) sparkline(trend topGroupTrend, width int) string {
	values := host.averages(trend, width)
	ceiling := host.ceiling(trend)
	if ceiling == 0 {
		for _, value := range values {
			if !math.IsNaN(value) {
				ceiling = math.Max(ceiling, value)
			}
		}
	}
	levels := []rune("▁▂▃▄▅▆▇█")
	var line strings.Builder
	for _, value := range values {
		switch {
		case math.IsNaN(value):
			line.WriteRune(' ')
		case ceiling <= 0:
			line.WriteRune(levels[0])
		default:
			index := int(math.Round(math.Min(1, math.Max(0, value/ceiling)) * float64(len(levels)-1)))
			line.WriteRune(levels[index])
		}
	}
	return line.String()
}

// trendLevel은 추이 칸의 색이다. 1초 값이 잠깐 튄 것으로 칠하지 않도록 마지막 구간의 평균을 임계값과 견준다.
func (host topGroupHostRow) trendLevel(trend topGroupTrend) topLevel {
	if len(host.trend) == 0 {
		return topLevelNormal
	}
	stat := host.trend[len(host.trend)-1].stats[trend]
	if stat.count == 0 {
		return topLevelNormal
	}
	average := stat.sum / float64(stat.count)
	limits := newTopLimits(host.cores, false)
	switch trend {
	case topGroupTrendCPU:
		return limits.cpu.level(average)
	case topGroupTrendMemory:
		return limits.memory.level(average)
	case topGroupTrendLoad:
		return limits.load.level(average)
	}
	return topLevelNormal
}

// topGroupTrendColumn은 목록의 추이 칸이다. 값이 아니라 구간을 그리므로 표본 하나로 만드는 text는 "-"다.
func topGroupTrendColumn(key string, tier int, trend topGroupTrend) topGroupColumn {
	return topGroupColumn{key: key, tier: tier, trend: trend, cell: func(*topServeSample) string { return "-" }}
}

// topGroupHostCells는 호스트 행의 칸이다. 추이 칸은 구간을, 나머지는 마지막 결과를 그린다.
func topGroupHostCells(columns []topGroupColumn, host topGroupHostRow) []string {
	cells := topGroupRowCells(columns, host.result)
	for index, column := range columns {
		if column.trend != topGroupTrendNone {
			cells[index] = host.sparkline(column.trend, topGroupTrendWidth)
		}
	}
	return cells
}

// topGroupTrendLines는 상세 화면의 추이 줄이다. 지표마다 이름, 그래프, 그린 구간 전체의 평균과 최댓값을 쓴다.
// 그래프는 오른쪽에 맞춰 가장 최근 구간이 숫자 바로 앞에 온다.
func topGroupTrendLines(host topGroupHostRow, width int) []string {
	labels := []string{topGroupTrendCPU: T("topgroup.column.cpu"), topGroupTrendMemory: T("topgroup.column.mem"), topGroupTrendLoad: T("topgroup.column.load"),
		topGroupTrendDisk: T("topgroup.trend.disk"), topGroupTrendNet: T("topgroup.trend.net")}
	labelWidth := 0
	for _, label := range labels[1:] {
		labelWidth = max(labelWidth, liveWidth(label))
	}
	graph := min(topGroupTrendLength, max(1, width-labelWidth-30))
	buckets, _ := host.shown(graph)
	minutes := len(host.averages(topGroupTrendCPU, graph))
	source := "topgroup.trend.since_open"
	if host.seeded {
		source = "topgroup.trend.recorded"
	}
	title := T("topgroup.trend.title", int(topGroupTrendStep/time.Minute), minutes) + " · " + T(source)
	lines := strings.Split(ansi.Wrap(title, max(1, width), ""), "\n")
	for trend := topGroupTrendCPU; trend < topGroupTrends; trend++ {
		var total topGroupHistoryStat
		for _, bucket := range buckets {
			stat := bucket.stats[trend]
			if stat.count == 0 {
				continue
			}
			if total.count == 0 || stat.max > total.max {
				total.max = stat.max
			}
			total.sum += stat.sum
			total.count += stat.count
		}
		summary := "-"
		if total.count > 0 {
			format := func(value float64) string { return fmt.Sprintf("%.1f", value) }
			switch trend {
			case topGroupTrendDisk, topGroupTrendNet:
				format = formatRate
			case topGroupTrendLoad:
				format = func(value float64) string { return fmt.Sprintf("%.2f", value) }
			}
			summary = T("topgroup.trend.summary", format(total.sum/float64(total.count)), format(total.max))
		}
		lines = append(lines, padRight(labels[trend], labelWidth)+"  "+padLeft(host.sparkline(trend, graph), graph)+"  "+summary)
	}
	return lines
}
