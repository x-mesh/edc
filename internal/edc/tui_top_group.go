package edc

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

const (
	topGroupStaleMin   = 5 * time.Second
	topGroupStaleCount = 3
	topGroupStateStale = "stale"
	topGroupStateIdle  = "waiting"
)

type topGroupOrder int

const (
	topGroupOrderInventory topGroupOrder = iota
	topGroupOrderCPU
	topGroupOrderMemory
	topGroupOrders
)

func (order topGroupOrder) name() string {
	return []string{"inventory", "cpu", "mem"}[order]
}

type topGroupHostRow struct {
	name   string
	result topGroupResult
	// last는 마지막 sample을 받은 때, interval은 그 호스트의 sample 간격이다. 간격은 연속한 sample의 time 차로 안다.
	last       time.Time
	interval   time.Duration
	sampleTime time.Time
	// trend는 최근 구간의 추이, cores는 마지막 표본의 코어 수다. load 추이의 맨 위 값으로 쓴다.
	// seeded는 serve 기록으로 화면을 열기 전의 구간을 채웠다는 뜻이다.
	trend  []topGroupTrendBucket
	cores  int
	seeded bool
}

type topGroupResultMsg struct {
	index  int
	result topGroupResult
	at     time.Time
}

type topGroupTickMsg time.Time

type topGroupModel struct {
	group     string
	hosts     []topGroupHostRow
	interval  time.Duration
	color     bool
	order     topGroupOrder
	filter    string
	filtering bool
	columns   topGroupColumns
	// cursor는 보이는 행 중 고른 행의 위치다. detail이 0 이상이면 그 호스트의 상세 화면을 연다.
	cursor int
	detail int
	now    time.Time
	width  int
	height int
}

func newTopGroupModel(group string, names []string, interval time.Duration, color bool) topGroupModel {
	hosts := make([]topGroupHostRow, len(names))
	for index, name := range names {
		hosts[index] = topGroupHostRow{name: name, interval: interval}
	}
	return topGroupModel{group: group, hosts: hosts, interval: interval, color: color, detail: -1, now: time.Now(), width: 80, height: 24}
}

func (model topGroupModel) Init() tea.Cmd { return model.tick() }

func (model topGroupModel) tick() tea.Cmd {
	return tea.Tick(time.Second, func(at time.Time) tea.Msg { return topGroupTickMsg(at) })
}

func (model topGroupModel) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	switch value := message.(type) {
	case tea.WindowSizeMsg:
		model.width, model.height = value.Width, value.Height
	case topGroupTickMsg:
		model.now = time.Time(value)
		return model, model.tick()
	case topGroupTrendSeedMsg:
		if value.index < 0 || value.index >= len(model.hosts) {
			return model, nil
		}
		hosts := append([]topGroupHostRow(nil), model.hosts...)
		hosts[value.index].seed(value.buckets)
		model.hosts = hosts
	case topGroupResultMsg:
		if value.index < 0 || value.index >= len(model.hosts) {
			return model, nil
		}
		hosts := append([]topGroupHostRow(nil), model.hosts...)
		host := hosts[value.index]
		host.result = value.result
		if value.result.State == topGroupStateOK {
			if sample := value.result.Sample; sample != nil {
				if gap := sample.Time.Sub(host.sampleTime); !host.sampleTime.IsZero() && gap > 0 {
					host.interval = gap
				}
				// 같은 표본이나 늦게 도착한 옛 표본은 추이에 넣지 않고, 기준 시각도 되돌리지 않는다.
				if sample.Time.After(host.sampleTime) {
					host.record(value.result)
					host.sampleTime = sample.Time
				}
			}
			host.last = value.at
		}
		hosts[value.index] = host
		model.hosts = hosts
		if value.at.After(model.now) {
			model.now = value.at
		}
	case tea.KeyPressMsg:
		return model.key(value)
	}
	return model, nil
}

func (model topGroupModel) key(press tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := press.String()
	if model.filtering {
		switch key {
		case "ctrl+c":
			return model, tea.Quit
		case "enter":
			model.filtering = false
		case "esc":
			model.filtering, model.filter = false, ""
		case "backspace":
			if runes := []rune(model.filter); len(runes) > 0 {
				model.filter = string(runes[:len(runes)-1])
			}
		default:
			model.filter += press.Text
		}
		return model, nil
	}
	if model.detail >= 0 {
		switch key {
		case "q", "ctrl+c":
			return model, tea.Quit
		case "esc", "enter", "backspace":
			model.detail = -1
		}
		return model, nil
	}
	switch key {
	case "q", "ctrl+c":
		return model, tea.Quit
	case "s":
		model.order = (model.order + 1) % topGroupOrders
	case "c":
		model.columns = (model.columns + 1) % topGroupColumnSets
	case "up", "k":
		model.cursor = max(0, min(model.cursor, len(model.matching())-1)-1)
	case "down", "j":
		model.cursor = max(0, min(model.cursor+1, len(model.matching())-1))
	case "enter":
		if shown := model.visible(); len(shown) > 0 {
			model.detail = shown[min(model.cursor, len(shown)-1)]
		}
	case "/":
		model.filtering = true
	case "esc":
		model.filter = ""
	}
	return model, nil
}

// display는 행에 보일 상태와 나이다. 마지막 sample이 한도보다 오래됐으면 ok 대신 stale이다.
func (model topGroupModel) display(host topGroupHostRow) (state, age string) {
	state = host.result.State
	if state == "" {
		return topGroupStateIdle, "-"
	}
	if state != topGroupStateOK {
		return state, "-"
	}
	elapsed := model.now.Sub(host.last)
	limit := topGroupStaleCount * host.interval
	if limit < topGroupStaleMin {
		limit = topGroupStaleMin
	}
	if elapsed > limit {
		state = topGroupStateStale
	}
	return state, elapsed.Round(time.Second).String()
}

// matching은 필터에 맞는 행이고 inventory 순서다.
func (model topGroupModel) matching() []int {
	var matched []int
	filter := strings.ToLower(model.filter)
	for index, host := range model.hosts {
		if filter == "" || strings.Contains(strings.ToLower(host.name), filter) {
			matched = append(matched, index)
		}
	}
	return matched
}

// visible은 필터에 맞는 행의 순서다. 지표가 없는 행은 정렬에서 뒤로 간다.
func (model topGroupModel) visible() []int {
	shown := model.matching()
	value := func(index int) float64 {
		metrics := model.hosts[index].result.metrics
		switch model.order {
		case topGroupOrderCPU:
			if cpu := metrics.cpu(); cpu != nil {
				return *cpu
			}
		case topGroupOrderMemory:
			if metrics.Memory != nil {
				return *metrics.Memory
			}
		}
		return -1
	}
	if model.order != topGroupOrderInventory {
		sort.SliceStable(shown, func(a, b int) bool { return value(shown[a]) > value(shown[b]) })
	}
	return shown
}

// topGroupListFrame은 목록 화면에서 호스트 행이 아닌 줄 수다. 제목, 상태, 빈 줄, 머리글, 빈 줄, 도움말이다.
const topGroupListFrame = 6

// window는 화면 높이에 들어가는 호스트 행의 범위다. cursor가 가운데 오도록 하되 목록 끝을 넘지 않는다.
func (model topGroupModel) window(count, cursor int) (int, int) {
	room := max(1, model.height-topGroupListFrame)
	if count <= room {
		return 0, count
	}
	start := min(max(cursor-room/2, 0), count-room)
	return start, start + room
}

func (model topGroupModel) View() tea.View {
	if model.detail >= 0 && model.detail < len(model.hosts) {
		return model.finish(model.detailView())
	}
	shown := model.visible()
	cursor := min(model.cursor, max(0, len(shown)-1))
	columns := model.layout(shown)
	rows, widths := model.table(shown, columns)
	lines := []string{liveTitleHints(T("topgroup.title", viewSanitize(model.group), len(model.hosts)), model.color)}
	status := T("topgroup.sort_label", T("topgroup.order."+model.order.name())) + "  " + T("topgroup.columns_label", model.columns.name())
	switch {
	case model.filtering:
		status += "  " + T("topgroup.filter_input", viewSanitize(model.filter))
	case model.filter != "":
		status += "  " + T("topgroup.filter_label", viewSanitize(model.filter))
	}
	first, last := model.window(len(shown), cursor)
	if last-first < len(shown) {
		status += fmt.Sprintf("  %d/%d", cursor+1, len(shown))
	}
	lines = append(lines, liveMuted(status, model.color), "")
	for position, row := range rows {
		if position > 0 && (position <= first || position > last) {
			continue
		}
		var line strings.Builder
		marker := "  "
		if position == cursor+1 {
			marker = liveSelectedBar + " "
		}
		line.WriteString(marker)
		for column, cell := range row {
			switch {
			case column < 2:
				line.WriteString(padRight(ansi.Truncate(cell, widths[column], "…"), widths[column]))
			case position > 0 && column-2 < len(columns):
				line.WriteString(model.tint(padLeft(cell, widths[column]), columns[column-2], model.hosts[shown[position-1]]))
			default:
				line.WriteString(padLeft(cell, widths[column]))
			}
			line.WriteString("  ")
		}
		text := strings.TrimRight(line.String(), " ")
		switch {
		case position == 0 && liveRich(model.color):
			text = richBold(text)
		case position == cursor+1:
			text = liveSelected(text, model.color)
		}
		lines = append(lines, text)
	}
	if len(shown) == 0 {
		lines = append(lines, liveMuted(T("topgroup.empty"), model.color))
	}
	lines = append(lines, "", liveKeyHints(T("topgroup.keys"), model.color))
	return model.finish(lines)
}

func (model topGroupModel) finish(lines []string) tea.View {
	for index, line := range lines {
		lines[index] = ansi.Truncate(line, max(1, model.width), "…")
	}
	view := tea.NewView(strings.Join(lines, "\n") + "\n")
	view.AltScreen = true
	return view
}

// tint는 칸에 edc top의 임계값 색을 입힌다. 오래된 값이나 받지 못한 호스트는 지금 상태가 아니므로 칠하지 않는다.
func (model topGroupModel) tint(cell string, column topGroupColumn, host topGroupHostRow) string {
	if column.trend != topGroupTrendNone {
		return topTint(cell, host.trendLevel(column.trend), model.tinted(host))
	}
	return topTint(cell, column.level(host.result), model.tinted(host))
}

func (model topGroupModel) tinted(host topGroupHostRow) bool {
	state, _ := model.display(host)
	return liveRich(model.color) && state == topGroupStateOK
}

// layout은 이 화면에 그릴 칸이다. overview는 terminal 너비에 들어가는 가장 높은 tier까지 칸을 늘리고, 다른 묶음은 칸 전체다.
func (model topGroupModel) layout(shown []int) []topGroupColumn {
	columns := model.columns.all()
	if model.columns != topGroupColumnsOverview {
		return columns
	}
	results := make([]topGroupResult, len(shown))
	for position, index := range shown {
		results[position] = model.hosts[index].result
	}
	return topGroupFit(columns, results, func(chosen []topGroupColumn) bool {
		_, widths := model.table(shown, chosen)
		// 행은 선택 표시 2칸에 칸마다 너비와 사이 2칸이 붙고, 끝의 공백은 잘린다.
		total := 0
		for _, width := range widths {
			total += width + 2
		}
		return model.width > 0 && total <= model.width
	})
}

// table은 머리글과 행, 그리고 칸마다의 너비다. HOST와 STATE는 24칸에서 자른다. 긴 원인은 상세 화면에서 본다.
func (model topGroupModel) table(shown []int, columns []topGroupColumn) ([][]string, []int) {
	header := append(append([]string{T("topgroup.column.host"), T("topgroup.column.state")}, topGroupHeader(columns)...), T("topgroup.column.age"))
	rows := [][]string{header}
	for _, index := range shown {
		host := model.hosts[index]
		state, age := model.display(host)
		stateText := T("topgroup.state." + state)
		if host.result.Detail != "" && state != topGroupStateStale {
			stateText += " (" + viewSanitize(host.result.Detail) + ")"
		}
		cells := topGroupHostCells(columns, host)
		rows = append(rows, append(append([]string{viewSanitize(host.name), stateText}, cells...), age))
	}
	widths := make([]int, len(header))
	for _, row := range rows {
		for column, cell := range row {
			widths[column] = max(widths[column], liveWidth(cell))
		}
	}
	widths[0], widths[1] = min(widths[0], 24), min(widths[1], 24)
	return rows, widths
}

// detailView는 호스트 하나의 지표 전체와 CPU 상위 process다.
func (model topGroupModel) detailView() []string {
	host := model.hosts[model.detail]
	state, age := model.display(host)
	stateText := T("topgroup.state." + state)
	if host.result.Detail != "" && state != topGroupStateStale {
		stateText += " (" + viewSanitize(host.result.Detail) + ")"
	}
	lines := []string{liveTitleHints(T("topgroup.detail_title", viewSanitize(host.name)), model.color)}
	// 연결 실패 원인은 길다. 목록에서는 잘리므로 여기서는 줄을 바꿔 전부 보인다.
	for _, line := range strings.Split(ansi.Wrap(T("topgroup.detail_state", stateText, age), max(1, model.width), ""), "\n") {
		lines = append(lines, liveMuted(line, model.color))
	}
	lines = append(lines, "")
	lines = append(lines, topGroupDetailLines(host.result, model.width, model.tinted(host))...)
	lines = append(lines, "")
	lines = append(lines, topGroupTrendLines(host, model.width)...)
	lines = append(lines, "")
	rows := topGroupProcessRows(host.result.Sample)
	if len(rows) == 0 {
		lines = append(lines, liveMuted(T("topgroup.no_processes"), model.color))
	}
	widths := make([]int, 4)
	for _, row := range rows {
		for column, cell := range row[:3] {
			widths[column] = max(widths[column], liveWidth(cell))
		}
	}
	indent := widths[0] + widths[1] + widths[2] + 6
	for position, row := range rows {
		prefix := padLeft(row[0], widths[0]) + "  " + padLeft(row[1], widths[1]) + "  " + padLeft(row[2], widths[2]) + "  "
		// 긴 명령은 명령 열에서 줄을 바꾼다. 상세 화면에는 가로 스크롤이 없다.
		// 명령 열이 너무 좁으면 명령을 다음 줄부터 화면 너비로 바꿔 쓴다.
		room, margin := model.width-indent, indent
		if room < 16 {
			room, margin = max(1, model.width-2), 2
		}
		command := strings.Split(ansi.Hardwrap(row[3], room, true), "\n")
		if margin != indent {
			prefix, command = strings.TrimRight(prefix, " "), append([]string{""}, command...)
		}
		text := prefix + command[0]
		if position == 0 && liveRich(model.color) {
			text = richBold(text)
		}
		lines = append(lines, text)
		for _, rest := range command[1:] {
			lines = append(lines, strings.Repeat(" ", margin)+rest)
		}
	}
	return append(lines, "", liveKeyHints(T("topgroup.detail_keys"), model.color))
}

func runTopGroupLive(ctx context.Context, options topGroupOptions, client topGroupClient, targets []topGroupTarget) int {
	names := make([]string, len(targets))
	for index, target := range targets {
		names[index] = target.name
	}
	model := newTopGroupModel(options.group, names, options.interval, richEnabled(os.Stdout))
	program := tea.NewProgram(model, tea.WithInput(os.Stdin), tea.WithOutput(os.Stdout))
	streams, cancel := context.WithCancel(ctx)
	defer cancel()
	idle := topGroupIdleLimit(options.interval)
	client.streamQuery = fmt.Sprintf("?top=%d&sort=cpu", topGroupDetailTop)
	for index, target := range targets {
		go client.follow(streams, index, target, idle, program.Send)
	}
	client.seedTrends(streams, targets, time.Now(), program.Send)
	go func() {
		<-streams.Done()
		program.Quit()
	}()
	if _, err := program.Run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}
