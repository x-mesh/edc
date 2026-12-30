package edc

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func topGroupTestModel() (topGroupModel, time.Time) {
	model := newTopGroupModel("fleet", []string{"alpha", "beta", "gamma"}, time.Second, false)
	start := time.Unix(1700000000, 0)
	model.now = start
	return model, start
}

func topGroupOKResult(name string, cpu, memory float64, at time.Time) topGroupResult {
	user, system := cpu, 0.0
	return topGroupResult{Host: name, State: "ok", Sample: &topServeSample{SchemaVersion: 1, Name: name},
		metrics: topGroupMetrics{CPUUser: &user, CPUSystem: &system, Memory: &memory}}
}

func topGroupSend(model topGroupModel, message tea.Msg) topGroupModel {
	next, _ := model.Update(message)
	return next.(topGroupModel)
}

func topGroupKey(model topGroupModel, text string) topGroupModel {
	return topGroupSend(model, tea.KeyPressMsg{Code: []rune(text)[0], Text: text})
}

func topGroupRowNames(model topGroupModel) []string {
	var names []string
	for _, index := range model.visible() {
		names = append(names, model.hosts[index].name)
	}
	return names
}

func TestTopGroupModelMarksRowStale(t *testing.T) {
	model, start := topGroupTestModel()
	model = topGroupSend(model, topGroupResultMsg{index: 0, result: topGroupOKResult("alpha", 5, 5, start), at: start})
	for _, test := range []struct {
		after time.Duration
		want  string
	}{{4 * time.Second, "ok"}, {5 * time.Second, "ok"}, {6 * time.Second, "stale"}} {
		model = topGroupSend(model, topGroupTickMsg(start.Add(test.after)))
		if state, _ := model.display(model.hosts[0]); state != test.want {
			t.Fatalf("after %v: %s", test.after, state)
		}
	}
	view := model.View().Content
	if !strings.Contains(view, "stale") || !strings.Contains(view, "6s") {
		t.Fatalf("view:\n%s", view)
	}
}

func TestTopGroupModelStaleLimitFollowsHostInterval(t *testing.T) {
	model, start := topGroupTestModel()
	for step := 0; step < 2; step++ {
		at := start.Add(time.Duration(step) * 4 * time.Second)
		result := topGroupOKResult("alpha", 1, 1, at)
		result.Sample.Time = at
		model = topGroupSend(model, topGroupResultMsg{index: 0, result: result, at: at})
	}
	last := start.Add(4 * time.Second)
	for _, test := range []struct {
		after time.Duration
		want  string
	}{{11 * time.Second, "ok"}, {13 * time.Second, "stale"}} {
		model = topGroupSend(model, topGroupTickMsg(last.Add(test.after)))
		if state, _ := model.display(model.hosts[0]); state != test.want {
			t.Fatalf("after %v: %s", test.after, state)
		}
	}
}

func TestTopGroupModelSortsOnS(t *testing.T) {
	model, start := topGroupTestModel()
	for index, values := range [][2]float64{{10, 90}, {80, 20}, {40, 50}} {
		name := model.hosts[index].name
		model = topGroupSend(model, topGroupResultMsg{index: index, result: topGroupOKResult(name, values[0], values[1], start), at: start})
	}
	steps := [][]string{{"alpha", "beta", "gamma"}, {"beta", "gamma", "alpha"}, {"alpha", "gamma", "beta"}, {"alpha", "beta", "gamma"}}
	for step, want := range steps {
		if step > 0 {
			model = topGroupKey(model, "s")
		}
		if got := topGroupRowNames(model); strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("step %d: %v want %v", step, got, want)
		}
	}
}

func TestTopGroupListKeepsTheCursorOnScreen(t *testing.T) {
	names := make([]string, 60)
	for index := range names {
		names[index] = fmt.Sprintf("host-%02d", index+1)
	}
	model := newTopGroupModel("fleet", names, time.Second, false)
	model = topGroupSend(model, tea.WindowSizeMsg{Width: 120, Height: 24})
	check := func(when, host, position string) {
		t.Helper()
		lines := strings.Split(strings.TrimRight(model.View().Content, "\n"), "\n")
		selected := ""
		for _, line := range lines {
			if strings.HasPrefix(line, liveSelectedBar) {
				selected = strings.Fields(line)[1]
			}
		}
		if len(lines) > model.height || selected != host || !strings.Contains(lines[1], position) || !strings.Contains(lines[len(lines)-1], "Enter") {
			t.Fatalf("%s: %d lines, selected %q, want %q at %s\n%s", when, len(lines), selected, host, position, strings.Join(lines, "\n"))
		}
	}
	check("first", "host-01", "1/60")
	for range 40 {
		model = topGroupKey(model, "j")
	}
	check("middle", "host-41", "41/60")
	for range 100 {
		model = topGroupKey(model, "j")
	}
	check("last", "host-60", "60/60")
	model = topGroupKey(model, "k")
	check("one up from the last", "host-59", "59/60")
	model = topGroupSend(model, tea.WindowSizeMsg{Width: 120, Height: 10})
	check("small terminal", "host-59", "59/60")

	// 필터로 목록이 줄면 cursor는 새 목록의 끝에서 이어진다.
	for _, key := range []string{"/", "h", "o", "s", "t", "-", "0"} {
		model = topGroupKey(model, key)
	}
	model = topGroupSend(model, tea.KeyPressMsg{Code: tea.KeyEnter})
	model = topGroupKey(model, "k")
	check("one up after a filter", "host-08", "8/9")
}

func TestTopGroupCursorStopsAtTheFilteredEndsInEachOrder(t *testing.T) {
	model, start := topGroupTestModel()
	for index, cpu := range []float64{10, 90, 50} {
		model = topGroupSend(model, topGroupResultMsg{index: index, result: topGroupOKResult(model.hosts[index].name, cpu, cpu, start), at: start})
	}
	for order := range topGroupOrders {
		model.order = order
		for _, test := range []struct {
			filter string
			last   int
		}{{"", 2}, {"ET", 0}, {"none", 0}} {
			model.filter, model.cursor = test.filter, 0
			for range 5 {
				model = topGroupKey(model, "j")
			}
			if model.cursor != test.last {
				t.Errorf("%s, filter %q: cursor = %d, want %d", order.name(), test.filter, model.cursor, test.last)
			}
			for range 5 {
				model = topGroupKey(model, "k")
			}
			if model.cursor != 0 {
				t.Errorf("%s, filter %q: cursor = %d after going up", order.name(), test.filter, model.cursor)
			}
		}
	}
}

func TestTopGroupCursorFollowsTheShownOrder(t *testing.T) {
	model, start := topGroupTestModel()
	for index, metrics := range [][2]float64{{10, 50}, {90, 10}, {50, 90}} {
		model = topGroupSend(model, topGroupResultMsg{index: index, result: topGroupOKResult(model.hosts[index].name, metrics[0], metrics[1], start), at: start})
	}
	for order, want := range map[topGroupOrder][]string{
		topGroupOrderInventory: {"alpha", "beta", "gamma"},
		topGroupOrderCPU:       {"beta", "gamma", "alpha"},
		topGroupOrderMemory:    {"gamma", "alpha", "beta"},
	} {
		model.order, model.cursor = order, 0
		check := func(cursor int) {
			t.Helper()
			opened := topGroupSend(model, tea.KeyPressMsg{Code: tea.KeyEnter})
			if shown := topGroupRowNames(model); !slices.Equal(shown, want) || model.cursor != cursor || opened.detail < 0 || opened.hosts[opened.detail].name != want[cursor] {
				t.Fatalf("%s order: rows %v, cursor %d, detail %d, want %v with %s selected", order.name(), shown, model.cursor, opened.detail, want, want[cursor])
			}
		}
		check(0)
		for _, step := range []struct {
			key    string
			cursor int
		}{{"j", 1}, {"j", 2}, {"k", 1}, {"k", 0}} {
			model = topGroupKey(model, step.key)
			check(step.cursor)
		}
	}
}

// 정렬은 메모리를 더 할당하므로, 정렬 순서에서도 할당이 inventory 순서와 같으면 cursor 이동이 정렬하지 않은 것이다.
func TestTopGroupCursorMovesWithoutSorting(t *testing.T) {
	model, _ := topGroupTestModel()
	for _, key := range []string{"j", "k"} {
		press := tea.KeyPressMsg{Code: rune(key[0]), Text: key}
		allocations := func(order topGroupOrder) float64 {
			model.order = order
			return testing.AllocsPerRun(100, func() { model.Update(press) })
		}
		want := allocations(topGroupOrderInventory)
		for _, order := range []topGroupOrder{topGroupOrderCPU, topGroupOrderMemory} {
			if got := allocations(order); got != want {
				t.Errorf("%s in %s order: %v allocations, want %v", key, order.name(), got, want)
			}
		}
	}
}

func TestTopGroupModelFiltersOnSlash(t *testing.T) {
	model, _ := topGroupTestModel()
	model = topGroupKey(model, "/")
	if !model.filtering {
		t.Fatal("/ did not open the filter")
	}
	model = topGroupKey(model, "A")
	model = topGroupKey(model, "m")
	if got := topGroupRowNames(model); strings.Join(got, ",") != "gamma" {
		t.Fatalf("filtered rows %v", got)
	}
	model = topGroupSend(model, tea.KeyPressMsg{Code: tea.KeyBackspace})
	if got := topGroupRowNames(model); len(got) != 3 || model.filter != "A" {
		t.Fatalf("after backspace %q %v", model.filter, got)
	}
	model = topGroupSend(model, tea.KeyPressMsg{Code: tea.KeyEnter})
	if model.filtering || model.filter != "A" {
		t.Fatalf("enter %+v", model)
	}
	model = topGroupSend(model, tea.KeyPressMsg{Code: tea.KeyEscape})
	if model.filter != "" || len(topGroupRowNames(model)) != 3 {
		t.Fatalf("esc left filter %q", model.filter)
	}
	if !strings.Contains(topGroupKey(topGroupKey(model, "/"), "z").View().Content, T("topgroup.empty")) {
		t.Fatal("an empty match shows no notice")
	}
}

func TestTopGroupModelQuits(t *testing.T) {
	model, _ := topGroupTestModel()
	for _, press := range []tea.KeyPressMsg{{Code: 'q', Text: "q"}, {Code: 'c', Mod: tea.ModCtrl}} {
		if _, command := model.Update(press); command == nil {
			t.Fatalf("%v did not quit", press)
		}
	}
	typing := topGroupKey(model, "/")
	if next, command := typing.Update(tea.KeyPressMsg{Code: 'q', Text: "q"}); command != nil || next.(topGroupModel).filter != "q" {
		t.Fatal("q must type into the filter")
	}
}

func TestTopGroupModelEscapesHostText(t *testing.T) {
	model := newTopGroupModel("fleet\x1b[2J", []string{"evil\x1b]0;title\x07host", "plain"}, time.Second, false)
	model = topGroupSend(model, topGroupResultMsg{index: 1, result: topGroupResult{Host: "plain", State: "unreachable", Detail: "dial\x1b[31m failed\x1b[0m\r"}, at: model.now})
	view := model.View().Content
	if strings.Contains(view, "\x1b") || strings.Contains(view, "\x07") {
		t.Fatalf("view holds an escape: %q", view)
	}
	if !strings.Contains(view, "unreachable") {
		t.Fatalf("state missing:\n%s", view)
	}
	// 목록의 STATE 열은 좁아서 원인이 잘린다. 원인 전체는 상세 화면에서 본다.
	model = topGroupSend(model, tea.KeyPressMsg{Code: tea.KeyDown})
	model = topGroupSend(model, tea.KeyPressMsg{Code: tea.KeyEnter})
	detail := model.View().Content
	if strings.Contains(detail, "\x1b") || strings.Contains(detail, "\x07") || !strings.Contains(detail, "dial failed") {
		t.Fatalf("detail: %q", detail)
	}
}

func TestTopGroupModelStateIsNotOnlyColor(t *testing.T) {
	model := newTopGroupModel("fleet", []string{"a"}, time.Second, true)
	for _, state := range []string{"unreachable", "unauthorized", "not_ready", "schema_mismatch", "invalid"} {
		model = topGroupSend(model, topGroupResultMsg{index: 0, result: topGroupResult{Host: "a", State: state}, at: model.now})
		if !strings.Contains(model.View().Content, T("topgroup.state."+state)) {
			t.Fatalf("%s is not named", state)
		}
	}
}

func TestTopGroupModelCyclesColumnsOnC(t *testing.T) {
	model, start := topGroupTestModel()
	model = topGroupSend(model, topGroupResultMsg{index: 0, result: topGroupOKResult("alpha", 5, 5, start), at: start})
	want := []string{T("topgroup.column.cpu"), T("topgroup.column.cpu_user"), T("topgroup.column.swap_out"), T("topgroup.column.iops"),
		T("topgroup.column.packets"), T("topgroup.column.psi_io_full"), T("topgroup.column.cpu")}
	for step, header := range want {
		if step > 0 {
			model = topGroupKey(model, "c")
		}
		if view := model.View().Content; !strings.Contains(view, header) {
			t.Fatalf("step %d (%s): no %q in\n%s", step, model.columns.name(), header, view)
		}
	}
}

// 묶음마다 칸 수가 머리글 수와 같아야 표가 어긋나지 않는다. 표본이 없는 호스트도 마찬가지다.
func TestTopGroupColumnsMatchHeader(t *testing.T) {
	_, start := topGroupTestModel()
	for columns := topGroupColumnsOverview; columns < topGroupColumnSets; columns++ {
		for _, result := range []topGroupResult{topGroupOKResult("alpha", 5, 5, start), {Host: "beta", State: topGroupStateDown}} {
			if cells, header := topGroupRowCells(columns.all(), result), topGroupHeader(columns.all()); len(cells) != len(header) {
				t.Errorf("%s: %d cells, %d headers", columns.name(), len(cells), len(header))
			}
		}
	}
}

func TestTopGroupModelOpensDetailOnEnter(t *testing.T) {
	model, start := topGroupTestModel()
	for index, name := range []string{"alpha", "beta", "gamma"} {
		result := topGroupOKResult(name, 5, 5, start)
		memory := uint64(64 << 20)
		result.Sample.Processes = &[]topProcessSample{{PID: 42, Command: name + "-worker", CPU: 12.5, MemoryBytes: &memory}}
		model = topGroupSend(model, topGroupResultMsg{index: index, result: result, at: start})
	}
	model = topGroupSend(model, tea.KeyPressMsg{Code: tea.KeyDown})
	model = topGroupSend(model, tea.KeyPressMsg{Code: tea.KeyEnter})
	view := model.View().Content
	if model.detail != 1 || !strings.Contains(view, "beta-worker") || !strings.Contains(view, "12.5") || strings.Contains(view, "alpha-worker") {
		t.Fatalf("detail %d:\n%s", model.detail, view)
	}
	for _, set := range []string{"cpu", "mem", "disk", "net", "psi"} {
		if !strings.Contains(view, set+" ") {
			t.Fatalf("no %s line:\n%s", set, view)
		}
	}
	model = topGroupSend(model, tea.KeyPressMsg{Code: tea.KeyEscape})
	if model.detail != -1 || !strings.Contains(model.View().Content, "gamma") {
		t.Fatalf("Esc did not return to the list: %d", model.detail)
	}
	// 커서는 보이는 행 수를 넘지 않는다.
	for range 5 {
		model = topGroupSend(model, tea.KeyPressMsg{Code: tea.KeyDown})
	}
	model = topGroupSend(model, tea.KeyPressMsg{Code: tea.KeyEnter})
	if model.detail != 2 {
		t.Fatalf("detail after moving past the end: %d", model.detail)
	}
}

func TestTopGroupDetailWithoutProcesses(t *testing.T) {
	model, start := topGroupTestModel()
	model = topGroupSend(model, topGroupResultMsg{index: 0, result: topGroupOKResult("alpha", 5, 5, start), at: start})
	model = topGroupSend(model, tea.KeyPressMsg{Code: tea.KeyEnter})
	if view := model.View().Content; !strings.Contains(view, T("topgroup.no_processes")) {
		t.Fatalf("view:\n%s", view)
	}
}

// topGroupFullResult는 Linux 호스트처럼 PSI와 disk busy까지 채운 표본이다. linux가 false면 macOS처럼 둘 다 비운다.
func topGroupFullResult(name string, linux bool, at time.Time) topGroupResult {
	result := topGroupOKResult(name, 30, 40, at)
	value := 1.5
	sample := result.Sample
	sample.DiskIOPS, sample.DiskAwait, sample.NetErrors, sample.NetDrops = &value, &value, &value, &value
	sample.PacketsIn, sample.PacketsOut, sample.SwapOut = 1200, 3400, 2048
	result.metrics.DiskSpace = &topDiskSpace{Mount: "/var/lib/docker", FreePct: 8, FreeBytes: 5 << 30, Time: at}
	if linux {
		sample.DiskBusy, sample.PSICPU, sample.PSIMemory, sample.PSIIO = &value, &value, &value, &value
	}
	return result
}

func topGroupLayoutKeys(model topGroupModel) []string {
	var keys []string
	for _, column := range model.layout(model.visible()) {
		keys = append(keys, column.key)
	}
	return keys
}

// overview는 넓을수록 edc top의 tier 순서대로 칸이 늘고, 어느 너비에서도 행이 화면을 넘지 않는다.
func TestTopGroupOverviewWidensWithTerminal(t *testing.T) {
	model, start := topGroupTestModel()
	for index, name := range []string{"alpha", "beta", "gamma"} {
		model = topGroupSend(model, topGroupResultMsg{index: index, result: topGroupFullResult(name, true, start), at: start})
	}
	base := []string{"cpu", "mem", "load", "disk", "disk_free", "net"}
	previous := 0
	for width := 40; width <= 300; width++ {
		model = topGroupSend(model, tea.WindowSizeMsg{Width: width, Height: 40})
		keys := topGroupLayoutKeys(model)
		if len(keys) < previous {
			t.Fatalf("width %d: %d columns after %d", width, len(keys), previous)
		}
		previous = len(keys)
		// 기본 여섯 칸도 들어가지 않는 너비에서만 행이 잘릴 수 있다.
		_, widths := model.table(model.visible(), model.layout(model.visible()))
		total := 0
		for _, column := range widths {
			total += column + 2
		}
		if total > width {
			if len(keys) != len(base) {
				t.Fatalf("width %d: %v do not fit", width, keys)
			}
			continue
		}
		for _, line := range strings.Split(model.View().Content, "\n")[:6] {
			if strings.Contains(line, "…") || ansi.StringWidth(line) > width {
				t.Fatalf("width %d, %v: a row is cut\n%s", width, keys, model.View().Content)
			}
		}
	}
	keys := topGroupLayoutKeys(model)
	for _, key := range []string{"iops", "await", "busy", "packets", "errors", "drops", "psi_cpu", "psi_memory", "psi_io", "swap_out"} {
		if !slices.Contains(keys, key) {
			t.Fatalf("width 300: no %s in %v", key, keys)
		}
	}
	for _, width := range []int{0, 50} {
		model.width = width
		if keys := topGroupLayoutKeys(model); !slices.Equal(keys, base) {
			t.Fatalf("width %d: %v", width, keys)
		}
	}
}

// tier는 edc top과 같은 순서로 붙는다. disk iops가 패킷보다, 패킷이 PSI보다 먼저 나온다.
func TestTopGroupOverviewAddsColumnsInTierOrder(t *testing.T) {
	model, start := topGroupTestModel()
	model = topGroupSend(model, topGroupResultMsg{index: 0, result: topGroupFullResult("alpha", true, start), at: start})
	seen := map[string]int{}
	for width := 40; width <= 300; width++ {
		model = topGroupSend(model, tea.WindowSizeMsg{Width: width, Height: 40})
		for _, key := range topGroupLayoutKeys(model) {
			if _, ok := seen[key]; !ok {
				seen[key] = width
			}
		}
	}
	for _, pair := range [][2]string{{"iops", "packets"}, {"packets", "errors"}, {"errors", "busy"}, {"busy", "psi_cpu"}, {"psi_cpu", "swap_out"}} {
		if seen[pair[0]] == 0 || seen[pair[0]] > seen[pair[1]] {
			t.Fatalf("%s at %d, %s at %d", pair[0], seen[pair[0]], pair[1], seen[pair[1]])
		}
	}
}

// 보이는 모든 호스트에서 "-"인 칸은 넓어도 붙지 않는다. Linux 호스트가 하나라도 있으면 붙는다.
func TestTopGroupOverviewSkipsColumnsNoHostMeasures(t *testing.T) {
	model, start := topGroupTestModel()
	model = topGroupSend(model, tea.WindowSizeMsg{Width: 300, Height: 40})
	model = topGroupSend(model, topGroupResultMsg{index: 0, result: topGroupFullResult("alpha", false, start), at: start})
	model = topGroupSend(model, topGroupResultMsg{index: 1, result: topGroupResult{Host: "beta", State: topGroupStateDown}, at: start})
	keys := topGroupLayoutKeys(model)
	if slices.Contains(keys, "psi_cpu") || slices.Contains(keys, "busy") || !slices.Contains(keys, "iops") {
		t.Fatalf("macOS only: %v", keys)
	}
	model = topGroupSend(model, topGroupResultMsg{index: 2, result: topGroupFullResult("gamma", true, start), at: start})
	if keys := topGroupLayoutKeys(model); !slices.Contains(keys, "psi_cpu") || !slices.Contains(keys, "busy") {
		t.Fatalf("with a Linux host: %v", keys)
	}
	// 필터로 Linux 호스트가 숨으면 PSI 칸도 빠진다.
	model.filter = "alpha"
	if keys := topGroupLayoutKeys(model); slices.Contains(keys, "psi_cpu") {
		t.Fatalf("filtered to alpha: %v", keys)
	}
}

// 다른 묶음은 너비와 상관없이 칸 전체를 보인다.
func TestTopGroupSetsIgnoreWidth(t *testing.T) {
	model, start := topGroupTestModel()
	model = topGroupSend(model, topGroupResultMsg{index: 0, result: topGroupFullResult("alpha", false, start), at: start})
	model = topGroupSend(model, tea.WindowSizeMsg{Width: 300, Height: 40})
	for range 5 {
		model = topGroupKey(model, "c")
	}
	if keys := topGroupLayoutKeys(model); len(keys) != len(topGroupColumnsPSI.all()) {
		t.Fatalf("psi set: %v", keys)
	}
}

// 상세 화면은 좁은 terminal에서도 모든 지표와 긴 원인을 줄을 바꿔 보인다.
func TestTopGroupDetailWrapsToWidth(t *testing.T) {
	model, start := topGroupTestModel()
	result := topGroupFullResult("alpha", true, start)
	result.Detail = "dial tcp 192.0.2.10:9797: connect: connection refused after three attempts"
	model = topGroupSend(model, topGroupResultMsg{index: 0, result: result, at: start})
	model = topGroupSend(model, tea.KeyPressMsg{Code: tea.KeyEnter})
	for _, width := range []int{40, 60, 80} {
		model = topGroupSend(model, tea.WindowSizeMsg{Width: width, Height: 40})
		view := model.View().Content
		for _, line := range strings.Split(view, "\n") {
			if strings.Contains(line, "…") || ansi.StringWidth(line) > width {
				t.Fatalf("width %d: cut line %q\n%s", width, line, view)
			}
		}
		flat := strings.Join(strings.Fields(view), " ")
		for columns := topGroupColumnsCPU; columns < topGroupColumnSets; columns++ {
			for _, column := range columns.all() {
				label := T("topgroup.column." + column.key)
				if column.trend == topGroupTrendNone && !strings.Contains(flat, label) {
					t.Fatalf("width %d: no %q\n%s", width, label, view)
				}
			}
		}
		if !strings.Contains(flat, "after three attempts") {
			t.Fatalf("width %d: reason cut\n%s", width, view)
		}
	}
}

// 빈 목록도 목록이 없을 때와 같은 안내를 보인다.
func TestTopGroupDetailEmptyProcessList(t *testing.T) {
	model, start := topGroupTestModel()
	result := topGroupOKResult("alpha", 5, 5, start)
	result.Sample.Processes = &[]topProcessSample{}
	model = topGroupSend(model, topGroupResultMsg{index: 0, result: result, at: start})
	model = topGroupSend(model, tea.KeyPressMsg{Code: tea.KeyEnter})
	view := model.View().Content
	if !strings.Contains(view, T("topgroup.no_processes")) || strings.Contains(view, T("topgroup.column.command")) {
		t.Fatalf("view:\n%s", view)
	}
}

// memory_bytes가 없으면 RSS를 보이고, 명령의 escape는 지운다.
func TestTopGroupDetailProcessFallsBackToRSS(t *testing.T) {
	model, start := topGroupTestModel()
	result := topGroupOKResult("alpha", 5, 5, start)
	rss := uint64(3 << 30)
	result.Sample.Processes = &[]topProcessSample{{PID: 7, Command: "evil\x1b]0;title\x07worker", CPU: 1, RSSBytes: &rss}}
	model = topGroupSend(model, topGroupResultMsg{index: 0, result: result, at: start})
	model = topGroupSend(model, tea.KeyPressMsg{Code: tea.KeyEnter})
	view := model.View().Content
	if !strings.Contains(view, formatBytes(rss)) || !strings.Contains(view, "worker") || strings.ContainsAny(view, "\x1b\x07") {
		t.Fatalf("view: %q", view)
	}
}

// 각 칸은 edc top과 같은 임계값으로 단계를 나눈다. load는 코어 수를 따른다.
func TestTopGroupColumnLevels(t *testing.T) {
	_, start := topGroupTestModel()
	result := topGroupFullResult("alpha", true, start)
	sample := result.Sample
	sample.Cores = 4
	user, system, memory, load := 60.0, 35.0, 92.0, 4.5
	result.metrics.CPUUser, result.metrics.CPUSystem, result.metrics.Memory, result.metrics.Load = &user, &system, &memory, &load
	iowait, await, errors, drops, psi, psiFull := 12.0, 60.0, 0.5, 60.0, 30.0, 11.0
	sample.CPUIOWait, sample.DiskAwait, sample.NetErrors, sample.NetDrops, sample.PSIIO, sample.PSIIOFull = &iowait, &await, &errors, &drops, &psi, &psiFull
	psiCPU, psiMemory, psiMemoryFull := 5.0, 12.0, 26.0
	sample.PSICPU, sample.PSIMemory, sample.PSIMemoryFull = &psiCPU, &psiMemory, &psiMemoryFull
	swapUsed, swapTotal := uint64(85), uint64(100)
	sample.SwapUsed, sample.SwapTotal, sample.MemoryPressure = &swapUsed, &swapTotal, "warn"
	want := map[string]topLevel{
		"cpu": topLevelDanger, "cpu_user": topLevelNormal, "cpu_system": topLevelNormal, "iowait": topLevelWarn,
		"load": topLevelDanger, "mem": topLevelWarn, "swap": topLevelWarn, "pressure": topLevelWarn,
		"await": topLevelDanger, "errors": topLevelNormal, "drops": topLevelDanger, "psi_io": topLevelDanger, "psi_io_full": topLevelWarn,
		"psi_cpu": topLevelNormal, "psi_memory": topLevelWarn, "psi_memory_full": topLevelDanger, "iops": topLevelNormal, "busy": topLevelNormal, "swap_out": topLevelNormal, "disk": topLevelNormal,
	}
	seen := map[string]bool{}
	for set := topGroupColumnsOverview; set < topGroupColumnSets; set++ {
		for _, column := range set.all() {
			if level, ok := want[column.key]; ok {
				seen[column.key] = true
				if got := column.level(result); got != level {
					t.Errorf("%s: level %d, want %d", column.key, got, level)
				}
			}
		}
	}
	if len(seen) != len(want) {
		t.Fatalf("columns checked: %v", seen)
	}
	// 코어가 많으면 같은 load도 정상이다. 표본이 없으면 칠하지 않는다.
	sample.Cores = 16
	if level := topGroupColumnLoad.level(result); level != topLevelNormal {
		t.Fatalf("load 4.5 on 16 cores: %d", level)
	}
	if level := topGroupColumnMemory.level(topGroupResult{Host: "beta", State: topGroupStateDown}); level != topLevelNormal {
		t.Fatalf("down host: %d", level)
	}
	sample.MemoryPressure = "critical"
	for _, column := range topGroupColumnsMemory.all() {
		if column.key == "pressure" && column.level(result) != topLevelDanger {
			t.Fatalf("critical pressure: %d", column.level(result))
		}
	}
}

// 목록과 상세 화면은 임계값을 넘은 칸에만 색을 입힌다. 오래된 값과 색을 끈 화면에는 입히지 않는다.
func TestTopGroupViewTintsOverThreshold(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	model := newTopGroupModel("fleet", []string{"alpha", "beta", "gamma"}, time.Second, true)
	start := time.Unix(1700000000, 0)
	model.now = start
	for index, cpu := range []float64{5, 95, 5} {
		model = topGroupSend(model, topGroupResultMsg{index: index, result: topGroupOKResult([]string{"alpha", "beta", "gamma"}[index], cpu, 40, start), at: start})
	}
	red := richPaint("95.0", richRed, false)
	line := func(view, host string) string {
		for _, line := range strings.Split(view, "\n") {
			if strings.Contains(ansi.Strip(line), " "+host+" ") {
				return line
			}
		}
		t.Fatalf("no %s row:\n%s", host, view)
		return ""
	}
	view := model.View().Content
	if !strings.Contains(line(view, "beta"), red) {
		t.Fatalf("beta not red: %q", line(view, "beta"))
	}
	if gamma := line(view, "gamma"); strings.Contains(gamma, "\x1b") {
		t.Fatalf("gamma tinted: %q", gamma)
	}
	model = topGroupSend(model, tea.KeyPressMsg{Code: tea.KeyDown})
	model = topGroupSend(model, tea.KeyPressMsg{Code: tea.KeyEnter})
	detail := model.View().Content
	if !strings.Contains(detail, red) {
		t.Fatalf("detail not red: %q", detail)
	}
	// 임계값 아래인 MEM% 40.0은 상세 화면에서도 기본색이다.
	if strings.Contains(detail, "\x1b[38;2;255;84;96m40.0") || !strings.Contains(detail, T("topgroup.column.mem")+" 40.0") {
		t.Fatalf("detail tints a normal value: %q", detail)
	}
	model = topGroupSend(model, tea.KeyPressMsg{Code: tea.KeyEscape})
	model = topGroupSend(model, tea.KeyPressMsg{Code: tea.KeyUp})
	if !strings.Contains(line(model.View().Content, "beta"), red) {
		t.Fatalf("beta not red after Esc")
	}
	model = topGroupSend(model, topGroupTickMsg(start.Add(time.Hour)))
	if view := model.View().Content; strings.Contains(line(view, "beta"), red) {
		t.Fatalf("stale beta still red: %q", line(view, "beta"))
	}
	model.color = false
	model.now = start
	if view := model.View().Content; strings.Contains(view, "\x1b") {
		t.Fatalf("color off: %q", view)
	}
}

func topGroupTrendResult(name string, cpu float64, at time.Time) topGroupResult {
	result := topGroupOKResult(name, cpu, 50, at)
	result.Sample.Time, result.Sample.Cores = at, 4
	load, read, write := 2.0, 100.0, 300.0
	result.metrics.Load, result.metrics.DiskRead, result.metrics.DiskWrite = &load, &read, &write
	return result
}

// topGroupTrendFeed는 at부터 interval마다 cpus를 차례로 보낸다.
func topGroupTrendFeed(model topGroupModel, at time.Time, interval time.Duration, cpus ...float64) topGroupModel {
	for _, cpu := range cpus {
		model = topGroupSend(model, topGroupResultMsg{index: 0, result: topGroupTrendResult("alpha", cpu, at), at: at})
		at = at.Add(interval)
	}
	return model
}

// 표본은 1분 구간에 평균과 최댓값으로 쌓이고, 같은 표본은 한 번만, 구간은 topGroupTrendLength개만 남는다.
// 이전 model과 한 model에서 갈라진 두 model은 서로의 구간을 바꾸지 않는다.
func TestTopGroupTrendBucketsByMinute(t *testing.T) {
	model, _ := topGroupTestModel()
	start := time.Unix(1700000040, 0) // 분 경계
	model = topGroupTrendFeed(model, start, 20*time.Second, 10, 20, 60)
	model = topGroupSend(model, topGroupResultMsg{index: 0, result: topGroupTrendResult("alpha", 60, start.Add(40*time.Second)), at: start})
	trend := model.hosts[0].trend
	if len(trend) != 1 || trend[0].stats[topGroupTrendCPU].count != 3 || trend[0].stats[topGroupTrendCPU].sum != 90 || trend[0].stats[topGroupTrendCPU].max != 60 {
		t.Fatalf("one minute: %+v", trend)
	}
	before := model
	model = topGroupTrendFeed(model, start.Add(time.Minute), 30*time.Second, 1, 2)
	if len(model.hosts[0].trend) != 2 || before.hosts[0].trend[0].stats[topGroupTrendCPU].count != 3 || len(before.hosts[0].trend) != 1 {
		t.Fatalf("earlier model changed: %+v", before.hosts[0].trend)
	}
	left := topGroupTrendFeed(model, start.Add(time.Minute+50*time.Second), time.Second, 100)
	right := topGroupTrendFeed(model, start.Add(time.Minute+50*time.Second), time.Second, 0)
	if left.hosts[0].trend[1].stats[topGroupTrendCPU].max != 100 || right.hosts[0].trend[1].stats[topGroupTrendCPU].max != 2 {
		t.Fatalf("branches share a bucket: left %+v right %+v", left.hosts[0].trend[1], right.hosts[0].trend[1])
	}
	model = topGroupTrendFeed(model, start.Add(2*time.Minute), time.Minute, make([]float64, topGroupTrendLength+5)...)
	if count := len(model.hosts[0].trend); count != topGroupTrendLength {
		t.Fatalf("%d buckets", count)
	}
	if model.hosts[0].cores != 4 {
		t.Fatalf("cores %d", model.hosts[0].cores)
	}
}

// 막대는 구간 평균이다. 백분율은 0~100, load는 코어 수로 고정하고, 속도는 보이는 구간의 최댓값이 맨 위다.
// 가로축은 시간이라 표본이 없는 분은 빈칸이다.
func TestTopGroupSparklineScales(t *testing.T) {
	start := time.Unix(1700000040, 0)
	host := topGroupHostRow{cores: 4}
	add := func(minute int, cpu, load, disk float64) {
		bucket := topGroupTrendBucket{start: start.Add(time.Duration(minute) * time.Minute)}
		for trend, value := range map[topGroupTrend]float64{topGroupTrendCPU: cpu, topGroupTrendLoad: load, topGroupTrendDisk: disk} {
			// 평균은 value, 최댓값은 그보다 크다. 막대가 최댓값이 아니라 평균을 그리는지 본다.
			bucket.stats[trend] = topGroupHistoryStat{sum: 2 * value, max: 2 * value, count: 2}
		}
		host.trend = append(host.trend, bucket)
	}
	add(0, 0, 0, 0)
	add(1, 50, 2, 5)
	add(3, 100, 4, 10)
	add(4, 150, 8, 10)
	for trend, want := range map[topGroupTrend]string{topGroupTrendCPU: "▁▅ ██", topGroupTrendLoad: "▁▅ ██", topGroupTrendDisk: "▁▅ ██"} {
		if got := host.sparkline(trend, 10); got != want {
			t.Errorf("trend %d: %q, want %q", trend, got, want)
		}
	}
	if got := host.sparkline(topGroupTrendCPU, 3); got != " ██" {
		t.Errorf("last three minutes: %q", got)
	}
	if got := host.sparkline(topGroupTrendNet, 10); got != "     " {
		t.Errorf("no net: %q", got)
	}
}

// serve 기록은 화면을 열기 전의 구간을 채운다. 겹치는 분은 serve 쪽을 쓰고, 그 뒤에 받은 구간은 남는다.
func TestTopGroupTrendSeedMergesRecordedMinutes(t *testing.T) {
	model, _ := topGroupTestModel()
	start := time.Unix(1700000040, 0)
	model = topGroupTrendFeed(model, start.Add(2*time.Minute+30*time.Second), time.Minute, 70, 80)
	recorded := func(minute int, cpu float64) topServeHistoryBucket {
		return topServeHistoryBucket{Start: start.Add(time.Duration(minute) * time.Minute), Count: 60,
			CPU: topServeHistoryRange{Avg: cpu, Max: cpu + 5}, Memory: topServeHistoryRange{Avg: 40, Max: 41}}
	}
	model = topGroupSend(model, topGroupTrendSeedMsg{index: 0, buckets: []topServeHistoryBucket{recorded(0, 10), recorded(1, 20), recorded(2, 30)}})
	host := model.hosts[0]
	var averages []float64
	for _, bucket := range host.trend {
		stat := bucket.stats[topGroupTrendCPU]
		averages = append(averages, stat.sum/float64(stat.count))
	}
	if !host.seeded || fmt.Sprint(averages) != "[10 20 30 80]" || host.trend[2].stats[topGroupTrendCPU].count != 60 {
		t.Fatalf("merged %v seeded %v", averages, host.seeded)
	}
	if model = topGroupSend(model, topGroupTrendSeedMsg{index: 3}); len(model.hosts[0].trend) != 4 {
		t.Fatal("seed for a missing host changed the model")
	}
}

// trendSeed는 기록하는 serve에서 1분 구간을 받고, 기록이 없는 serve에서는 ok가 false다.
func TestTopGroupTrendSeedReadsServeHistory(t *testing.T) {
	now := time.Now().UTC()
	base := now.Truncate(time.Minute).Add(-3 * time.Minute)
	cpus := make([]float64, 120)
	for index := range cpus {
		cpus[index] = float64(10 + index/60*40)
	}
	recorded, _ := topGroupHistoryHandler(t, "rec", base, cpus)
	client, _ := newTopGroupClient("", topGroupTestToken)
	var targets []topGroupTarget
	for name, handler := range map[string]http.Handler{"rec": recorded, "plain": topGroupServe(http.StatusNotFound, []byte("404 page not found\n"))} {
		server := httptest.NewServer(handler)
		t.Cleanup(server.Close)
		if name == "rec" {
			targets = append([]topGroupTarget{{name: name, endpoint: server.URL}}, targets...)
		} else {
			targets = append(targets, topGroupTarget{name: name, endpoint: server.URL})
		}
	}
	buckets, ok := client.trendSeed(context.Background(), targets[0], now)
	if !ok || len(buckets) != 2 || buckets[0].Count != 60 || buckets[1].CPU.Avg <= buckets[0].CPU.Avg {
		t.Fatalf("recorded: ok %v %+v", ok, buckets)
	}
	if _, ok := client.trendSeed(context.Background(), targets[1], now); ok {
		t.Fatal("a serve without history seeded the trend")
	}
}

// 목록의 추이 칸은 마지막 구간의 평균으로 칠한다. 1초 값이 튀어도 평균이 낮으면 칠하지 않는다.
// 상세 화면은 지표마다 구간 추이와 평균, 최댓값을 그린다.
func TestTopGroupTrendInListAndDetail(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	model := newTopGroupModel("fleet", []string{"alpha"}, time.Second, true)
	start := time.Unix(1700000040, 0)
	model = topGroupTrendFeed(model, start, 20*time.Second, 10, 10, 10, 40, 40, 40, 95, 95, 95)
	model.now = start.Add(3 * time.Minute)
	model = topGroupSend(model, tea.WindowSizeMsg{Width: 200, Height: 40})
	model.cursor = 5
	red := strings.Split(richPaint("x", richRed, false), "x")[0]
	view := model.View().Content
	if !strings.Contains(view, T("topgroup.column.cpu_trend")) || !regexp.MustCompile(regexp.QuoteMeta(red)+` *▂▄█`).MatchString(view) {
		t.Fatalf("list: %q", view)
	}
	// 마지막 구간에 1초 동안만 99가 찍혀도 평균은 임계값 아래다.
	calm := topGroupTrendFeed(model, start.Add(3*time.Minute), 10*time.Second, 5, 5, 99, 5, 5, 5)
	calm.now = start.Add(4 * time.Minute)
	if regexp.MustCompile(regexp.QuoteMeta(red) + ` *▂▄█`).MatchString(calm.View().Content) {
		t.Fatalf("a short spike colored the trend: %q", calm.View().Content)
	}
	model.color = false
	model = topGroupSend(model, tea.KeyPressMsg{Code: tea.KeyEnter})
	model = topGroupSend(model, tea.WindowSizeMsg{Width: 70, Height: 40})
	detail := model.View().Content
	for _, want := range []string{T("topgroup.trend.title", 1, 3), T("topgroup.trend.since_open"), "▂▄█", T("topgroup.trend.disk"), T("topgroup.trend.summary", "48.3", "95.0")} {
		if !strings.Contains(detail, want) {
			t.Fatalf("detail has no %q:\n%s", want, detail)
		}
	}
	for _, line := range strings.Split(detail, "\n") {
		if ansi.StringWidth(line) > 70 || strings.Contains(line, "…") {
			t.Fatalf("cut line %q", line)
		}
	}
}

// 상세 화면은 요청한 수의 process만 보이고, 긴 명령은 명령 열에서 줄을 바꿔 전부 보인다.
func TestTopGroupDetailProcessListLimitAndWrap(t *testing.T) {
	model, start := topGroupTestModel()
	result := topGroupOKResult("alpha", 5, 5, start)
	processes := make([]topProcessSample, 15)
	for index := range processes {
		processes[index] = topProcessSample{PID: 100 + index, Command: fmt.Sprintf("worker-%02d", index), CPU: float64(15 - index)}
	}
	long := "/Applications/Very Long Application.app/Contents/MacOS/helper --flag=" + strings.Repeat("x", 60) + " END"
	processes[0].Command = long
	result.Sample.Processes = &processes
	model = topGroupSend(model, topGroupResultMsg{index: 0, result: result, at: start})
	model = topGroupSend(model, tea.KeyPressMsg{Code: tea.KeyEnter})
	// 명령 열이 16칸보다 좁으면 명령을 다음 줄부터 화면 너비로 쓴다.
	narrow := topGroupSend(model, tea.WindowSizeMsg{Width: 24, Height: 60}).View().Content
	if !strings.Contains(strings.Join(strings.Fields(narrow), ""), strings.ReplaceAll(long, " ", "")) {
		t.Fatalf("narrow: long command cut:\n%s", narrow)
	}
	inTable := false
	for _, line := range strings.Split(narrow, "\n") {
		inTable = inTable || strings.Contains(line, T("topgroup.column.pid"))
		if inTable && ansi.StringWidth(line) > 24 {
			t.Fatalf("narrow: line %q", line)
		}
	}
	model = topGroupSend(model, tea.WindowSizeMsg{Width: 60, Height: 60})
	view := model.View().Content
	if !strings.Contains(view, "worker-09") || strings.Contains(view, "worker-10") {
		t.Fatalf("not the top %d:\n%s", topGroupDetailTop, view)
	}
	joined := strings.Join(strings.Fields(view), "")
	if !strings.Contains(joined, strings.ReplaceAll(long, " ", "")) {
		t.Fatalf("long command cut:\n%s", view)
	}
	for _, line := range strings.Split(view, "\n") {
		if ansi.StringWidth(line) > 60 || strings.Contains(line, "…") {
			t.Fatalf("cut line %q", line)
		}
	}
}

// 늦게 도착한 옛 표본은 기준 시각을 되돌리지 않는다. 그 뒤에 최신 표본이 다시 와도 추이에 두 번 들어가지 않는다.
func TestTopGroupTrendIgnoresALateSample(t *testing.T) {
	model, _ := topGroupTestModel()
	start := time.Unix(1700000040, 0)
	model = topGroupTrendFeed(model, start, 10*time.Second, 10, 20)
	model = topGroupTrendFeed(model, start, time.Second, 90)
	model = topGroupTrendFeed(model, start.Add(10*time.Second), time.Second, 20)
	stat := model.hosts[0].trend[0].stats[topGroupTrendCPU]
	if stat.count != 2 || stat.sum != 30 || !model.hosts[0].sampleTime.Equal(start.Add(10*time.Second)) {
		t.Fatalf("stat %+v sampleTime %v", stat, model.hosts[0].sampleTime)
	}
}

// 기록에 빠진 분의 실시간 구간은 기록으로 채운 뒤에도 남고, 구간은 시각순이다.
func TestTopGroupTrendSeedKeepsLiveMinutesTheRecordLacks(t *testing.T) {
	model, _ := topGroupTestModel()
	start := time.Unix(1700000040, 0)
	model = topGroupTrendFeed(model, start.Add(time.Minute), time.Minute, 55)
	model = topGroupSend(model, topGroupTrendSeedMsg{index: 0, buckets: []topServeHistoryBucket{
		{Start: start, Count: 60, CPU: topServeHistoryRange{Avg: 10, Max: 10}},
		{Start: start.Add(2 * time.Minute), Count: 60, CPU: topServeHistoryRange{Avg: 30, Max: 30}},
	}})
	var averages []float64
	for _, bucket := range model.hosts[0].trend {
		stat := bucket.stats[topGroupTrendCPU]
		averages = append(averages, stat.sum/float64(stat.count))
	}
	if fmt.Sprint(averages) != "[10 55 30]" {
		t.Fatalf("merged %v", averages)
	}
}

// 상세 화면의 평균과 최댓값은 그래프에 그린 구간만 센다.
func TestTopGroupTrendSummaryCoversTheGraph(t *testing.T) {
	start := time.Unix(1700000040, 0)
	host := topGroupHostRow{cores: 4}
	for minute := range 30 {
		cpu := 10.0
		if minute == 0 {
			cpu = 99
		}
		bucket := topGroupTrendBucket{start: start.Add(time.Duration(minute) * time.Minute)}
		bucket.stats[topGroupTrendCPU] = topGroupHistoryStat{sum: cpu, max: cpu, count: 1}
		host.trend = append(host.trend, bucket)
	}
	lines := strings.Join(topGroupTrendLines(host, 50), "\n")
	if !strings.Contains(lines, T("topgroup.trend.summary", "10.0", "10.0")) {
		t.Fatalf("summary counts a minute outside the graph:\n%s", lines)
	}
}

// NET 추이는 받은 표본의 수신과 송신을 더한 값이고, 한쪽이 없으면 그 분은 빈칸이다.
func TestTopGroupTrendNetSumsInAndOut(t *testing.T) {
	model, _ := topGroupTestModel()
	start := time.Unix(1700000040, 0)
	for minute, pair := range [][2]*float64{{floatPointer(100), floatPointer(300)}, {floatPointer(100), nil}, {floatPointer(0), floatPointer(0)}} {
		at := start.Add(time.Duration(minute) * time.Minute)
		result := topGroupTrendResult("alpha", 10, at)
		result.metrics.NetIn, result.metrics.NetOut = pair[0], pair[1]
		model = topGroupSend(model, topGroupResultMsg{index: 0, result: result, at: at})
	}
	if got := model.hosts[0].sparkline(topGroupTrendNet, 10); got != "█ ▁" {
		t.Fatalf("net %q", got)
	}
	stat := model.hosts[0].trend[0].stats[topGroupTrendNet]
	if stat.sum != 400 || stat.count != 1 {
		t.Fatalf("net stat %+v", stat)
	}
}

// 기록으로 채운 호스트의 상세 화면은 출처를 serve 기록으로 보인다.
func TestTopGroupTrendDetailNamesTheRecordedSource(t *testing.T) {
	model, start := topGroupTestModel()
	model = topGroupSend(model, topGroupTrendSeedMsg{index: 0, buckets: []topServeHistoryBucket{{Start: start.Truncate(time.Minute), Count: 60, CPU: topServeHistoryRange{Avg: 20, Max: 30}}}})
	model = topGroupSend(model, tea.WindowSizeMsg{Width: 120, Height: 40})
	model = topGroupSend(model, tea.KeyPressMsg{Code: tea.KeyEnter})
	if view := model.View().Content; !strings.Contains(view, T("topgroup.trend.recorded")) || strings.Contains(view, T("topgroup.trend.since_open")) {
		t.Fatalf("detail:\n%s", view)
	}
}

// seedTrends는 기록하는 호스트에만, 그 호스트의 index로 구간을 보낸다.
func TestTopGroupSeedTrendsSendsEachHostItsIndex(t *testing.T) {
	now := time.Now().UTC()
	recorded, _ := topGroupHistoryHandler(t, "rec", now.Truncate(time.Minute).Add(-2*time.Minute), make([]float64, 90))
	var targets []topGroupTarget
	for _, handler := range []http.Handler{topGroupServe(http.StatusNotFound, []byte("404 page not found\n")), recorded} {
		server := httptest.NewServer(handler)
		t.Cleanup(server.Close)
		targets = append(targets, topGroupTarget{name: server.URL, endpoint: server.URL})
	}
	client, _ := newTopGroupClient("", topGroupTestToken)
	messages := make(chan tea.Msg, 4)
	client.seedTrends(context.Background(), targets, now, func(message tea.Msg) { messages <- message })
	select {
	case message := <-messages:
		seed, ok := message.(topGroupTrendSeedMsg)
		if !ok || seed.index != 1 || len(seed.buckets) == 0 {
			t.Fatalf("message %+v", message)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no seed")
	}
	select {
	case message := <-messages:
		t.Fatalf("a host without history sent %+v", message)
	case <-time.After(300 * time.Millisecond):
	}
}
