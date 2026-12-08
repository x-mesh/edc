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
	now       time.Time
	width     int
	height    int
}

func newTopGroupModel(group string, names []string, interval time.Duration, color bool) topGroupModel {
	hosts := make([]topGroupHostRow, len(names))
	for index, name := range names {
		hosts[index] = topGroupHostRow{name: name, interval: interval}
	}
	return topGroupModel{group: group, hosts: hosts, interval: interval, color: color, now: time.Now(), width: 80, height: 24}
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
				host.sampleTime = sample.Time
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
	switch key {
	case "q", "ctrl+c":
		return model, tea.Quit
	case "s":
		model.order = (model.order + 1) % topGroupOrders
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

// visible은 필터에 맞는 행의 순서다. 지표가 없는 행은 정렬에서 뒤로 간다.
func (model topGroupModel) visible() []int {
	var shown []int
	filter := strings.ToLower(model.filter)
	for index, host := range model.hosts {
		if filter == "" || strings.Contains(strings.ToLower(host.name), filter) {
			shown = append(shown, index)
		}
	}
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

func (model topGroupModel) View() tea.View {
	shown := model.visible()
	header := []string{T("topgroup.column.host"), T("topgroup.column.state"), T("topgroup.column.cpu"), T("topgroup.column.mem"),
		T("topgroup.column.load"), T("topgroup.column.disk"), T("topgroup.column.net"), T("topgroup.column.age")}
	rows := [][]string{header}
	for _, index := range shown {
		host := model.hosts[index]
		state, age := model.display(host)
		cells := topGroupCells(host.result.metrics)
		stateText := T("topgroup.state." + state)
		if host.result.Detail != "" && state != topGroupStateStale {
			stateText += " (" + viewSanitize(host.result.Detail) + ")"
		}
		rows = append(rows, append(append([]string{viewSanitize(host.name), stateText}, cells...), age))
	}
	widths := make([]int, len(header))
	for _, row := range rows {
		for column, cell := range row {
			widths[column] = max(widths[column], liveWidth(cell))
		}
	}
	widths[0], widths[1] = min(widths[0], 24), min(widths[1], 40)
	lines := []string{liveTitleHints(T("topgroup.title", viewSanitize(model.group), len(model.hosts)), model.color)}
	status := T("topgroup.sort_label", T("topgroup.order."+model.order.name()))
	switch {
	case model.filtering:
		status += "  " + T("topgroup.filter_input", viewSanitize(model.filter))
	case model.filter != "":
		status += "  " + T("topgroup.filter_label", viewSanitize(model.filter))
	}
	lines = append(lines, liveMuted(status, model.color), "")
	for position, row := range rows {
		var line strings.Builder
		for column, cell := range row {
			switch {
			case column < 2:
				line.WriteString(padRight(ansi.Truncate(cell, widths[column], "…"), widths[column]))
			default:
				line.WriteString(padLeft(cell, widths[column]))
			}
			line.WriteString("  ")
		}
		text := strings.TrimRight(line.String(), " ")
		if position == 0 && liveRich(model.color) {
			text = richBold(text)
		}
		lines = append(lines, text)
	}
	if len(shown) == 0 {
		lines = append(lines, liveMuted(T("topgroup.empty"), model.color))
	}
	lines = append(lines, "", liveKeyHints(T("topgroup.keys"), model.color))
	for index, line := range lines {
		lines[index] = ansi.Truncate(line, max(1, model.width), "…")
	}
	view := tea.NewView(strings.Join(lines, "\n") + "\n")
	view.AltScreen = true
	return view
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
	for index, target := range targets {
		go client.follow(streams, index, target, idle, program.Send)
	}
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
