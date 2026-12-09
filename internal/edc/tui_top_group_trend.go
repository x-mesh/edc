package edc

import (
	"fmt"
	"math"
	"strings"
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
	// topGroupTrendLength는 호스트마다 남기는 표본 수다. 1초 간격이면 2분이다. 상세 화면이 이만큼 그린다.
	topGroupTrendLength = 120
	// topGroupTrendWidth는 목록의 추이 칸 너비다.
	topGroupTrendWidth = 12
)

// topGroupPoint는 표본 하나의 추이 값이다. 응답에 없는 지표는 NaN이고 빈칸으로 그린다.
type topGroupPoint [topGroupTrends]float64

func topGroupPointOf(metrics topGroupMetrics) topGroupPoint {
	value := func(pointer *float64) float64 {
		if pointer == nil {
			return math.NaN()
		}
		return *pointer
	}
	sum := func(left, right *float64) float64 {
		if left == nil || right == nil {
			return math.NaN()
		}
		return *left + *right
	}
	return topGroupPoint{topGroupTrendCPU: value(metrics.cpu()), topGroupTrendMemory: value(metrics.Memory), topGroupTrendLoad: value(metrics.Load),
		topGroupTrendDisk: sum(metrics.DiskRead, metrics.DiskWrite), topGroupTrendNet: sum(metrics.NetIn, metrics.NetOut)}
}

// record는 새 표본의 값을 history 끝에 붙이고 topGroupTrendLength개만 남긴다. 세 번째 인덱스로 용량을 막아,
// 이전 model이 가진 slice를 덮어쓰지 않고 새로 만든다.
func (host *topGroupHostRow) record(result topGroupResult) {
	start := max(0, len(host.history)-topGroupTrendLength+1)
	host.history = append(host.history[start:len(host.history):len(host.history)], topGroupPointOf(result.metrics))
	if result.Sample != nil && result.Sample.Cores > 0 {
		host.cores = result.Sample.Cores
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

// sparkline은 history의 마지막 width개를 그린다. 값이 ceiling을 넘으면 맨 위 막대다.
func (host topGroupHostRow) sparkline(trend topGroupTrend, width int) string {
	points := host.history[max(0, len(host.history)-width):]
	ceiling := host.ceiling(trend)
	if ceiling == 0 {
		for _, point := range points {
			if value := point[trend]; !math.IsNaN(value) {
				ceiling = math.Max(ceiling, value)
			}
		}
	}
	levels := []rune("▁▂▃▄▅▆▇█")
	var line strings.Builder
	for _, point := range points {
		value := point[trend]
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

// topGroupTrendColumn은 목록의 추이 칸이다. 값이 아니라 history를 그리므로 표본 하나로 만드는 text는 "-"다.
func topGroupTrendColumn(key string, tier int, trend topGroupTrend) topGroupColumn {
	return topGroupColumn{key: key, tier: tier, trend: trend, cell: func(*topServeSample) string { return "-" }}
}

// topGroupHostCells는 호스트 행의 칸이다. 추이 칸은 history를, 나머지는 마지막 결과를 그린다.
func topGroupHostCells(columns []topGroupColumn, host topGroupHostRow) []string {
	cells := topGroupRowCells(columns, host.result)
	for index, column := range columns {
		if column.trend != topGroupTrendNone {
			cells[index] = host.sparkline(column.trend, topGroupTrendWidth)
		}
	}
	return cells
}

// topGroupTrendLines는 상세 화면의 추이 줄이다. 지표마다 이름, 그래프, 마지막 값을 한 줄에 쓴다.
// 그래프는 오른쪽에 맞춰 가장 최근 값이 숫자 바로 앞에 온다.
func topGroupTrendLines(host topGroupHostRow, width int) []string {
	labels := []string{topGroupTrendCPU: T("topgroup.column.cpu"), topGroupTrendMemory: T("topgroup.column.mem"), topGroupTrendLoad: T("topgroup.column.load"),
		topGroupTrendDisk: T("topgroup.trend.disk"), topGroupTrendNet: T("topgroup.trend.net")}
	labelWidth := 0
	for _, label := range labels[1:] {
		labelWidth = max(labelWidth, liveWidth(label))
	}
	graph := min(topGroupTrendLength, max(1, width-labelWidth-14))
	lines := []string{T("topgroup.trend.title", len(host.history))}
	for trend := topGroupTrendCPU; trend < topGroupTrends; trend++ {
		last := "-"
		if count := len(host.history); count > 0 {
			if value := host.history[count-1][trend]; !math.IsNaN(value) {
				switch trend {
				case topGroupTrendDisk, topGroupTrendNet:
					last = formatRate(value)
				case topGroupTrendLoad:
					last = fmt.Sprintf("%.2f", value)
				default:
					last = fmt.Sprintf("%.1f", value)
				}
			}
		}
		lines = append(lines, padRight(labels[trend], labelWidth)+"  "+padLeft(host.sparkline(trend, graph), graph)+"  "+last)
	}
	return lines
}
