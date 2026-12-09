package edc

import (
	"fmt"
	"strings"
)

// topGroupColumns는 대화형 그룹 화면의 열 묶음이다. c로 바꾼다. 개요는 표 출력(topGroupCells)과 같은 칸이다.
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

func (columns topGroupColumns) header() []string {
	keys := map[topGroupColumns][]string{
		topGroupColumnsOverview: {"cpu", "mem", "load", "disk", "net"},
		topGroupColumnsCPU:      {"cpu_user", "cpu_system", "iowait", "load", "throttle", "procs"},
		topGroupColumnsMemory:   {"mem", "swap", "swap_out", "pressure", "compressor"},
		topGroupColumnsDisk:     {"disk", "iops", "await", "busy"},
		topGroupColumnsNet:      {"net", "packets", "errors", "drops"},
		topGroupColumnsPSI:      {"psi_cpu", "psi_memory", "psi_memory_full", "psi_io", "psi_io_full"},
	}[columns]
	header := make([]string, len(keys))
	for index, key := range keys {
		header[index] = T("topgroup.column." + key)
	}
	return header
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

// cells는 이 묶음의 칸이다. 표본이 없는 호스트는 모두 "-"다. 재지 못한 지표(nil)도 "-"로 0과 구분한다.
func (columns topGroupColumns) cells(result topGroupResult) []string {
	if columns == topGroupColumnsOverview {
		return topGroupCells(result.metrics)
	}
	sample := result.Sample
	if sample == nil {
		cells := make([]string, len(columns.header()))
		for index := range cells {
			cells[index] = "-"
		}
		return cells
	}
	rate := func(value float64) *float64 { return &value }
	switch columns {
	case topGroupColumnsCPU:
		return []string{topGroupCell(rate(sample.CPUUser), "%.1f"), topGroupCell(rate(sample.CPUSystem), "%.1f"), topGroupCell(sample.CPUIOWait, "%.1f"),
			topGroupCell(rate(sample.Load1), "%.2f"), topGroupCell(sample.CPUThrottlePct, "%.1f"), topGroupCell(sample.ProcsCreated, "%.0f")}
	case topGroupColumnsMemory:
		swap := "-"
		if sample.SwapUsed != nil && sample.SwapTotal != nil {
			swap = formatBytes(*sample.SwapUsed) + "/" + formatBytes(*sample.SwapTotal)
		}
		return []string{topGroupCell(rate(sample.MemoryPct), "%.1f"), swap, formatRate(sample.SwapOut), topGroupTextCell(sample.MemoryPressure), topGroupBytesCell(sample.Compressor)}
	case topGroupColumnsDisk:
		return []string{topGroupPair(rate(sample.DiskRead), rate(sample.DiskWrite)), topGroupCell(sample.DiskIOPS, "%.0f"), topGroupCell(sample.DiskAwait, "%.1f"), topGroupCell(sample.DiskBusy, "%.1f")}
	case topGroupColumnsNet:
		return []string{topGroupPair(rate(sample.NetIn), rate(sample.NetOut)), fmt.Sprintf("%.0f/%.0f", sample.PacketsIn, sample.PacketsOut),
			topGroupCell(sample.NetErrors, "%.1f"), topGroupCell(sample.NetDrops, "%.1f")}
	default:
		return []string{topGroupCell(sample.PSICPU, "%.1f"), topGroupCell(sample.PSIMemory, "%.1f"), topGroupCell(sample.PSIMemoryFull, "%.1f"),
			topGroupCell(sample.PSIIO, "%.1f"), topGroupCell(sample.PSIIOFull, "%.1f")}
	}
}

// detailLines는 상세 화면의 지표 줄이다. 개요를 뺀 묶음마다 한 줄에 "이름 값"을 잇는다.
func topGroupDetailLines(result topGroupResult) []string {
	var lines []string
	for columns := topGroupColumnsCPU; columns < topGroupColumnSets; columns++ {
		header, cells := columns.header(), columns.cells(result)
		parts := make([]string, len(header))
		for index := range header {
			parts[index] = header[index] + " " + cells[index]
		}
		lines = append(lines, padRight(columns.name(), 5)+"  "+strings.Join(parts, "   "))
	}
	return lines
}

// topGroupProcessRows는 상세 화면의 process 표다. 메모리는 phys_footprint나 RSS+swap을, 없으면 RSS를 쓴다.
func topGroupProcessRows(sample *topServeSample) [][]string {
	if sample == nil || sample.Processes == nil {
		return nil
	}
	rows := [][]string{{T("topgroup.column.pid"), T("topgroup.column.cpu"), T("topgroup.column.memory_bytes"), T("topgroup.column.command")}}
	for _, process := range *sample.Processes {
		memory := process.MemoryBytes
		if memory == nil {
			memory = process.RSSBytes
		}
		rows = append(rows, []string{fmt.Sprint(process.PID), fmt.Sprintf("%.1f", process.CPU), topGroupBytesCell(memory), viewSanitize(process.Command)})
	}
	return rows
}
