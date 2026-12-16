package edc

import (
	"fmt"
	"strings"
)

// topGroupColumns는 대화형 그룹 화면의 열 묶음이다. c로 바꾼다. 개요는 표 출력(topGroupCells)과 같은 칸이다. 다만 마운트
// 칸은 표 출력에만 있다. 개요에서는 disk 묶음과 상세 화면이 보인다.
type topGroupColumns int

const (
	topGroupColumnsOverview topGroupColumns = iota
	topGroupColumnsCPU
	topGroupColumnsMemory
	topGroupColumnsDisk
	topGroupColumnsNet
	topGroupColumnsPSI
	topGroupColumnSets
)

// topGroupDetailTop은 실시간 stream이 호스트마다 받는 CPU 상위 process 수다. 상세 화면이 보여 준다.
const topGroupDetailTop = 10

func (columns topGroupColumns) name() string {
	return []string{"overview", "cpu", "mem", "disk", "net", "psi"}[columns]
}

// topGroupColumn은 그룹 화면의 칸 하나다. tier 0은 늘 보이고, overview에서는 terminal이 넓어질수록 tier 순서대로 칸이 늘어난다.
// tier 순서는 edc top의 all 보기(topAllColumns)를 따른다. 표본에 코어별 CPU가 없어 hot core 칸은 없다.
// metric이 있으면 표 출력(topGroupCells)과 같은 값을 읽는다. 응답에 없는 지표가 0이 아니라 "-"로 나온다.
// trend가 있으면 값 대신 호스트의 추이를 그린다(topGroupHostCells).
type topGroupColumn struct {
	key    string
	tier   int
	cell   func(sample *topServeSample) string
	metric func(metrics topGroupMetrics) string
	trend  topGroupTrend
}

var (
	topGroupColumnIOPS     = topGroupColumn{key: "iops", tier: 2, cell: func(s *topServeSample) string { return topGroupCell(s.DiskIOPS, "%.0f") }}
	topGroupColumnAwait    = topGroupColumn{key: "await", tier: 2, cell: func(s *topServeSample) string { return topGroupCell(s.DiskAwait, "%.1f") }}
	topGroupColumnPackets  = topGroupColumn{key: "packets", tier: 3, cell: func(s *topServeSample) string { return fmt.Sprintf("%.0f/%.0f", s.PacketsIn, s.PacketsOut) }}
	topGroupColumnErrors   = topGroupColumn{key: "errors", tier: 4, cell: func(s *topServeSample) string { return topGroupCell(s.NetErrors, "%.1f") }}
	topGroupColumnDrops    = topGroupColumn{key: "drops", tier: 4, cell: func(s *topServeSample) string { return topGroupCell(s.NetDrops, "%.1f") }}
	topGroupColumnBusy     = topGroupColumn{key: "busy", tier: 5, cell: func(s *topServeSample) string { return topGroupCell(s.DiskBusy, "%.1f") }}
	topGroupColumnPSICPU   = topGroupColumn{key: "psi_cpu", tier: 6, cell: func(s *topServeSample) string { return topGroupCell(s.PSICPU, "%.1f") }}
	topGroupColumnPSIMem   = topGroupColumn{key: "psi_memory", tier: 6, cell: func(s *topServeSample) string { return topGroupCell(s.PSIMemory, "%.1f") }}
	topGroupColumnPSIIO    = topGroupColumn{key: "psi_io", tier: 6, cell: func(s *topServeSample) string { return topGroupCell(s.PSIIO, "%.1f") }}
	topGroupColumnSwapOut  = topGroupColumn{key: "swap_out", tier: 7, cell: func(s *topServeSample) string { return formatRate(s.SwapOut) }}
	topGroupColumnMemory   = topGroupColumn{key: "mem", metric: func(m topGroupMetrics) string { return topGroupCell(m.Memory, "%.1f") }}
	topGroupColumnLoad     = topGroupColumn{key: "load", metric: func(m topGroupMetrics) string { return topGroupCell(m.Load, "%.2f") }}
	topGroupColumnDiskRW   = topGroupColumn{key: "disk", metric: func(m topGroupMetrics) string { return topGroupPair(m.DiskRead, m.DiskWrite) }}
	topGroupColumnNetInOut = topGroupColumn{key: "net", metric: func(m topGroupMetrics) string { return topGroupPair(m.NetIn, m.NetOut) }}
	topGroupColumnDiskFree = topGroupColumn{key: "disk_free", metric: func(m topGroupMetrics) string { return topGroupDiskSpaceCell(m.DiskSpace) }}
)

// topGroupOverviewColumns는 overview의 칸 전체다. 기본 여섯 칸은 표 출력(topGroupCells)과 같은 지표를 같은 모양으로 쓴다.
var topGroupOverviewColumns = []topGroupColumn{
	{key: "cpu", metric: func(m topGroupMetrics) string { return topGroupCell(m.cpu(), "%.1f") }},
	topGroupTrendColumn("cpu_trend", 1, topGroupTrendCPU),
	topGroupColumnMemory, topGroupColumnSwapOut, topGroupColumnLoad,
	topGroupColumnDiskRW, topGroupColumnDiskFree, topGroupColumnIOPS, topGroupColumnAwait, topGroupColumnBusy,
	topGroupColumnNetInOut, topGroupColumnPackets, topGroupColumnErrors, topGroupColumnDrops,
	topGroupColumnPSICPU, topGroupColumnPSIMem, topGroupColumnPSIIO,
}

func (columns topGroupColumns) all() []topGroupColumn {
	switch columns {
	case topGroupColumnsCPU:
		return []topGroupColumn{
			{key: "cpu_user", metric: func(m topGroupMetrics) string { return topGroupCell(m.CPUUser, "%.1f") }},
			{key: "cpu_system", metric: func(m topGroupMetrics) string { return topGroupCell(m.CPUSystem, "%.1f") }},
			{key: "iowait", cell: func(s *topServeSample) string { return topGroupCell(s.CPUIOWait, "%.1f") }},
			topGroupColumnLoad,
			{key: "throttle", cell: func(s *topServeSample) string { return topGroupCell(s.CPUThrottlePct, "%.1f") }},
			{key: "procs", cell: func(s *topServeSample) string { return topGroupCell(s.ProcsCreated, "%.0f") }},
			topGroupTrendColumn("cpu_trend", 0, topGroupTrendCPU),
		}
	case topGroupColumnsMemory:
		return []topGroupColumn{
			topGroupColumnMemory,
			{key: "swap", cell: func(s *topServeSample) string {
				if s.SwapUsed == nil || s.SwapTotal == nil {
					return "-"
				}
				return formatBytes(*s.SwapUsed) + "/" + formatBytes(*s.SwapTotal)
			}},
			{key: "swap_out", cell: topGroupColumnSwapOut.cell},
			{key: "pressure", cell: func(s *topServeSample) string { return topGroupTextCell(s.MemoryPressure) }},
			{key: "compressor", cell: func(s *topServeSample) string { return topGroupBytesCell(s.Compressor) }},
			topGroupTrendColumn("mem_trend", 0, topGroupTrendMemory),
		}
	case topGroupColumnsDisk:
		return topGroupBaseColumns(topGroupColumnDiskRW, topGroupColumnDiskFree,
			topGroupColumn{key: "disk_free_mount", metric: func(m topGroupMetrics) string { return topGroupDiskMountCell(m.DiskSpace) }},
			topGroupColumnIOPS, topGroupColumnAwait, topGroupColumnBusy, topGroupTrendColumn("disk_trend", 0, topGroupTrendDisk))
	case topGroupColumnsNet:
		return topGroupBaseColumns(topGroupColumnNetInOut, topGroupColumnPackets, topGroupColumnErrors, topGroupColumnDrops, topGroupTrendColumn("net_trend", 0, topGroupTrendNet))
	case topGroupColumnsPSI:
		return topGroupBaseColumns(topGroupColumnPSICPU, topGroupColumnPSIMem,
			topGroupColumn{key: "psi_memory_full", cell: func(s *topServeSample) string { return topGroupCell(s.PSIMemoryFull, "%.1f") }},
			topGroupColumnPSIIO,
			topGroupColumn{key: "psi_io_full", cell: func(s *topServeSample) string { return topGroupCell(s.PSIIOFull, "%.1f") }})
	}
	return topGroupOverviewColumns
}

// topGroupBaseColumns는 묶음 안에서 모든 칸을 늘 보이게 한다. overview에서 쓰는 tier는 묶음 화면에는 해당하지 않는다.
func topGroupBaseColumns(columns ...topGroupColumn) []topGroupColumn {
	for index := range columns {
		columns[index].tier = 0
	}
	return columns
}

// level은 칸 값이 edc top 임계값(topLimits)을 넘은 정도다. edc top이 색을 넣지 않는 칸과 표본이 없는 호스트는 정상이다.
func (column topGroupColumn) level(result topGroupResult) topLevel {
	sample, metrics := result.Sample, result.metrics
	if sample == nil {
		return topLevelNormal
	}
	limits := newTopLimits(sample.Cores, false)
	switch column.key {
	case "cpu":
		return topGroupLevel(metrics.cpu(), limits.cpu)
	case "cpu_user":
		return topGroupLevel(metrics.CPUUser, limits.cpu)
	case "cpu_system":
		return topGroupLevel(metrics.CPUSystem, limits.cpu)
	case "iowait":
		return topGroupLevel(sample.CPUIOWait, limits.io)
	case "load":
		return topGroupLevel(metrics.Load, limits.load)
	case "mem":
		return topGroupLevel(metrics.Memory, limits.memory)
	case "swap":
		if sample.SwapUsed == nil || sample.SwapTotal == nil || *sample.SwapTotal == 0 {
			return topLevelNormal
		}
		percent := float64(*sample.SwapUsed) / float64(*sample.SwapTotal) * 100
		return topGroupLevel(&percent, limits.swap)
	case "pressure":
		switch sample.MemoryPressure {
		case topMemoryPressureCritical.String():
			return topLevelDanger
		case topMemoryPressureWarn.String():
			return topLevelWarn
		}
	case "disk_free":
		if metrics.DiskSpace == nil {
			return topLevelNormal
		}
		used := 100 - metrics.DiskSpace.FreePct
		return topGroupLevel(&used, diskLimits)
	case "await":
		return topGroupLevel(sample.DiskAwait, limits.await)
	case "errors":
		return topGroupLevel(sample.NetErrors, limits.network)
	case "drops":
		return topGroupLevel(sample.NetDrops, limits.network)
	case "psi_cpu":
		return topGroupLevel(sample.PSICPU, limits.psi)
	case "psi_memory":
		return topGroupLevel(sample.PSIMemory, limits.psi)
	case "psi_memory_full":
		return topGroupLevel(sample.PSIMemoryFull, limits.psi)
	case "psi_io":
		return topGroupLevel(sample.PSIIO, limits.psi)
	case "psi_io_full":
		return topGroupLevel(sample.PSIIOFull, limits.psi)
	}
	return topLevelNormal
}

func topGroupLevel(value *float64, threshold topThreshold) topLevel {
	if value == nil {
		return topLevelNormal
	}
	return threshold.level(*value)
}

func (column topGroupColumn) text(result topGroupResult) string {
	if column.metric != nil {
		return column.metric(result.metrics)
	}
	if result.Sample == nil {
		return "-"
	}
	return column.cell(result.Sample)
}

func topGroupHeader(columns []topGroupColumn) []string {
	header := make([]string, len(columns))
	for index, column := range columns {
		header[index] = T("topgroup.column." + column.key)
	}
	return header
}

func topGroupRowCells(columns []topGroupColumn, result topGroupResult) []string {
	cells := make([]string, len(columns))
	for index, column := range columns {
		cells[index] = column.text(result)
	}
	return cells
}

// topGroupFit은 fits가 받아들이는 가장 높은 tier까지의 칸이다. 보이는 모든 호스트에서 "-"인 칸은 넓어도 더하지 않는다.
// 예를 들어 Mac만 있는 그룹에는 PSI 칸이 없다. tier 0 칸은 값이 없어도 늘 둔다.
func topGroupFit(columns []topGroupColumn, results []topGroupResult, fits func([]topGroupColumn) bool) []topGroupColumn {
	var useful []topGroupColumn
	top := 0
	for _, column := range columns {
		measured := column.tier == 0 || column.trend != topGroupTrendNone
		for _, result := range results {
			if !measured && column.text(result) != "-" {
				measured = true
			}
		}
		if measured {
			useful = append(useful, column)
			top = max(top, column.tier)
		}
	}
	for tier := top; tier >= 0; tier-- {
		var chosen []topGroupColumn
		for _, column := range useful {
			if column.tier <= tier {
				chosen = append(chosen, column)
			}
		}
		if tier == 0 || fits(chosen) {
			return chosen
		}
	}
	return nil
}

func topGroupBytesCell(value *uint64) string {
	if value == nil {
		return "-"
	}
	return formatBytes(*value)
}

func topGroupTextCell(value string) string {
	if value == "" {
		return "-"
	}
	return viewSanitize(value)
}

// detailLines는 상세 화면의 지표 줄이다. 개요를 뺀 묶음마다 "이름 값"을 잇고, width를 넘으면 묶음 이름 너비만큼 들여 다음 줄로 넘긴다.
// 상세 화면에는 가로 스크롤이 없어, 자르면 뒤쪽 지표를 볼 수 없다.
// color가 참이면 값에 임계값 색을 입힌다. 너비는 색을 뺀 글자로 잰다.
func topGroupDetailLines(result topGroupResult, width int, color bool) []string {
	const indent = 7
	var lines []string
	for columns := topGroupColumnsCPU; columns < topGroupColumnSets; columns++ {
		var all []topGroupColumn
		for _, column := range columns.all() {
			if column.trend == topGroupTrendNone {
				all = append(all, column)
			}
		}
		header, cells := topGroupHeader(all), topGroupRowCells(all, result)
		line := padRight(columns.name(), indent-2) + "  "
		for index := range header {
			part := header[index] + " " + topTint(cells[index], all[index].level(result), color)
			switch {
			case index == 0:
				line += part
			case width > 0 && liveWidth(line)+3+liveWidth(part) > width:
				lines = append(lines, line)
				line = strings.Repeat(" ", indent) + part
			default:
				line += "   " + part
			}
		}
		lines = append(lines, line)
	}
	return lines
}

// topGroupProcessRows는 상세 화면의 process 표다. 메모리는 phys_footprint나 RSS+swap을, 없으면 RSS를 쓴다.
func topGroupProcessRows(sample *topServeSample) [][]string {
	if sample == nil || sample.Processes == nil || len(*sample.Processes) == 0 {
		return nil
	}
	rows := [][]string{{T("topgroup.column.pid"), T("topgroup.column.cpu"), T("topgroup.column.memory_bytes"), T("topgroup.column.command")}}
	// 이전 serve는 쿼리보다 많이 보낼 수 있다. 화면은 stream에 요청한 수만 보인다.
	processes := *sample.Processes
	for _, process := range processes[:min(len(processes), topGroupDetailTop)] {
		memory := process.MemoryBytes
		if memory == nil {
			memory = process.RSSBytes
		}
		rows = append(rows, []string{fmt.Sprint(process.PID), fmt.Sprintf("%.1f", process.CPU), topGroupBytesCell(memory), viewSanitize(process.Command)})
	}
	return rows
}
