package edc

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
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
			if cells, header := columns.cells(result), columns.header(); len(cells) != len(header) {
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
