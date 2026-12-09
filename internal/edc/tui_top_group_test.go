package edc

import (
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
	base := []string{"cpu", "mem", "load", "disk", "net"}
	previous := 0
	for width := 40; width <= 300; width++ {
		model = topGroupSend(model, tea.WindowSizeMsg{Width: width, Height: 40})
		keys := topGroupLayoutKeys(model)
		if len(keys) < previous {
			t.Fatalf("width %d: %d columns after %d", width, len(keys), previous)
		}
		previous = len(keys)
		// 기본 다섯 칸도 들어가지 않는 너비에서만 행이 잘릴 수 있다.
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
			for _, label := range topGroupHeader(columns.all()) {
				if !strings.Contains(flat, label) {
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
	iowait, await, errors, psi, psiFull := 12.0, 60.0, 0.5, 30.0, 11.0
	sample.CPUIOWait, sample.DiskAwait, sample.NetErrors, sample.PSIIO, sample.PSIIOFull = &iowait, &await, &errors, &psi, &psiFull
	swapUsed, swapTotal := uint64(85), uint64(100)
	sample.SwapUsed, sample.SwapTotal, sample.MemoryPressure = &swapUsed, &swapTotal, "warn"
	want := map[string]topLevel{
		"cpu": topLevelDanger, "cpu_user": topLevelNormal, "cpu_system": topLevelNormal, "iowait": topLevelWarn,
		"load": topLevelDanger, "mem": topLevelWarn, "swap": topLevelWarn, "pressure": topLevelWarn,
		"await": topLevelDanger, "errors": topLevelNormal, "psi_io": topLevelDanger, "psi_io_full": topLevelWarn,
		"iops": topLevelNormal, "busy": topLevelNormal, "swap_out": topLevelNormal, "disk": topLevelNormal,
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
	if detail := model.View().Content; !strings.Contains(detail, red) {
		t.Fatalf("detail not red: %q", detail)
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
