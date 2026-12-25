package edc

import (
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

var findTestNow = time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC)

func testFindModel(stdinMode bool) findModel {
	return newFindModel(findOptions{}, findPickerConfig{
		now: func() time.Time { return findTestNow }, self: "/usr/local/bin/edc", stdoutTerminal: true, editor: []string{"code", "-w"},
		stdinMode: stdinMode, stat: !stdinMode,
	})
}

func findTestEntry(path string, kind findKind, age time.Duration) findEntry {
	return findEntry{path: path, kind: kind, statted: true, size: 2048, mtime: findTestNow.Add(-age).UnixNano()}
}

func findUpdate(t *testing.T, model findModel, msg tea.Msg) (findModel, tea.Cmd) {
	t.Helper()
	next, cmd := model.Update(msg)
	return next.(findModel), cmd
}

// findType는 글자를 하나씩 치고, 계산 결과를 받는다.
func findType(t *testing.T, model findModel, text string) findModel {
	t.Helper()
	for _, r := range text {
		var cmd tea.Cmd
		model, cmd = findUpdate(t, model, tea.KeyPressMsg{Code: r, Text: string(r)})
		if cmd != nil {
			model, _ = findUpdate(t, model, cmd())
		}
	}
	return model
}

func findShown(model findModel) []string {
	var paths []string
	for _, hit := range model.top {
		paths = append(paths, model.paths[hit.index])
	}
	return paths
}

func TestFindModelShowsRecentFilesFirstForAnEmptyQuery(t *testing.T) {
	model := testFindModel(false)
	model, _ = findUpdate(t, model, findBatchMsg{entries: []findEntry{
		findTestEntry("old.log", findKindFile, 48*time.Hour), findTestEntry("new.log", findKindFile, time.Minute),
	}})
	model, _ = findUpdate(t, model, findBatchMsg{entries: []findEntry{findTestEntry("now.log", findKindFile, 0)}})
	if got := findShown(model); !reflect.DeepEqual(got, []string{"now.log", "new.log", "old.log"}) || model.total != 3 {
		t.Errorf("shown = %v, total %d", got, model.total)
	}
	// stdin의 줄은 stat하지 않으므로 들어온 순서다.
	stdin := testFindModel(true)
	stdin, _ = findUpdate(t, stdin, findBatchMsg{entries: []findEntry{{path: "b"}, {path: "a"}, {path: "c"}}})
	if got := findShown(stdin); !reflect.DeepEqual(got, []string{"b", "a", "c"}) {
		t.Errorf("stdin = %v", got)
	}
}

func TestFindModelRanksTypedQueriesAndMergesLateCandidates(t *testing.T) {
	model := testFindModel(false)
	model, _ = findUpdate(t, model, findBatchMsg{entries: []findEntry{
		findTestEntry("internal/edc/audit_journal.go", findKindFile, time.Hour), findTestEntry("android/jar/run.txt", findKindFile, time.Hour),
		findTestEntry("README.md", findKindFile, time.Hour),
	}})
	model = findType(t, model, "adjrn")
	if got := findShown(model); !reflect.DeepEqual(got, []string{"internal/edc/audit_journal.go", "android/jar/run.txt"}) || model.total != 2 {
		t.Fatalf("shown = %v", got)
	}
	// 계산이 끝난 뒤에 들어온 후보도 지금 질의로 계산해 합친다.
	model, _ = findUpdate(t, model, findBatchMsg{entries: []findEntry{findTestEntry("docs/adjrn.md", findKindFile, time.Hour)}})
	if got := findShown(model); got[0] != "docs/adjrn.md" || model.total != 3 {
		t.Errorf("late = %v, total %d", got, model.total)
	}
	// 지운 글자는 다시 넓힌다.
	for range 5 {
		var cmd tea.Cmd
		model, cmd = findUpdate(t, model, tea.KeyPressMsg{Code: tea.KeyBackspace})
		if cmd != nil {
			model, _ = findUpdate(t, model, cmd())
		}
	}
	if model.query != "" || model.total != 4 {
		t.Errorf("query %q, total %d", model.query, model.total)
	}
}

func TestFindModelDropsAnOldSearch(t *testing.T) {
	model := testFindModel(false)
	model, _ = findUpdate(t, model, findBatchMsg{entries: []findEntry{findTestEntry("alpha.go", findKindFile, 0), findTestEntry("beta.go", findKindFile, 0)}})
	model, first := findUpdate(t, model, tea.KeyPressMsg{Code: 'a', Text: "a"})
	model, second := findUpdate(t, model, tea.KeyPressMsg{Code: 'l', Text: "l"})
	stale := first()
	model, _ = findUpdate(t, model, second())
	model, _ = findUpdate(t, model, stale)
	if got := findShown(model); !reflect.DeepEqual(got, []string{"alpha.go"}) {
		t.Errorf("a late result for an old query must not replace the new one: %v", got)
	}
}

func TestFindModelNarrowsInsideThePreviousResult(t *testing.T) {
	model := testFindModel(false)
	model, _ = findUpdate(t, model, findBatchMsg{entries: []findEntry{findTestEntry("nginx.conf", findKindFile, 0), findTestEntry("nginx.log", findKindFile, 0)}})
	model = findType(t, model, "ng")
	// 앞 결과를 하나로 줄여 두면, 늘린 질의는 그 안에서만 찾는다.
	model.all = model.all[:1]
	model = findType(t, model, "x")
	if model.total != 1 {
		t.Errorf("total = %d, all = %v", model.total, model.all)
	}
	// 앞 질의를 늘린 것이 아니면 전부 다시 찾는다.
	model, cmd := findUpdate(t, model, tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
	model, _ = findUpdate(t, model, cmd())
	model = findType(t, model, "log")
	if got := findShown(model); !reflect.DeepEqual(got, []string{"nginx.log"}) {
		t.Errorf("shown = %v", got)
	}
}

// =단어를 늘리면 앞 결과에 없던 이름과 맞으므로 전부 다시 찾는다.
func TestFindModelSearchesAgainWhenANameGrows(t *testing.T) {
	model := testFindModel(false)
	model, _ = findUpdate(t, model, findBatchMsg{entries: []findEntry{findTestEntry("src/ng", findKindFile, 0), findTestEntry("src/ngx", findKindFile, 0)}})
	model = findType(t, model, "=ng")
	if got := findShown(model); !reflect.DeepEqual(got, []string{"src/ng"}) {
		t.Fatalf("=ng shown = %v", got)
	}
	model = findType(t, model, "x")
	if got := findShown(model); !reflect.DeepEqual(got, []string{"src/ngx"}) {
		t.Errorf("=ngx shown = %v", got)
	}
}

func TestFindModelKeys(t *testing.T) {
	model := testFindModel(false)
	model, _ = findUpdate(t, model, findBatchMsg{entries: []findEntry{findTestEntry("a.txt", findKindFile, 0), findTestEntry("src", findKindDir, time.Minute)}})
	model, _ = findUpdate(t, model, tea.KeyPressMsg{Code: tea.KeyDown})
	done, cmd := findUpdate(t, model, tea.KeyPressMsg{Code: tea.KeyEnter})
	if done.chosen != "src" || cmd == nil {
		t.Errorf("enter: chosen %q", done.chosen)
	}
	cancelled, cmd := findUpdate(t, model, tea.KeyPressMsg{Code: tea.KeyEscape})
	if !cancelled.cancelled || cmd == nil || cancelled.chosen != "" {
		t.Error("esc must cancel")
	}
	// 디렉터리는 edc view로 열지 않는다.
	viewed, cmd := findUpdate(t, model, tea.KeyPressMsg{Code: 'v', Mod: tea.ModCtrl})
	if cmd != nil || viewed.status != T("find.picker.view_dir") {
		t.Errorf("view dir: %q", viewed.status)
	}
	command, _ := model.editCommand("src", findKindDir)
	if !reflect.DeepEqual(command.Args, []string{"code", "-w", "src"}) {
		t.Errorf("editor = %v", command.Args)
	}
	if _, cmd := findUpdate(t, model, tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl}); cmd == nil {
		t.Error("ctrl+o must run the editor")
	}
	// ctrl+g는 터미널의 다른 단축키가 먼저 가져갈 수 있어 grep을 열지 않는다.
	// reflect.DeepEqual은 nil이 아닌 함수를 늘 다르다고 보므로 config.now를 비우고 비교한다.
	notGrep, cmd := findUpdate(t, model, tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	before := model
	before.config.now, notGrep.config.now = nil, nil
	if cmd != nil || !reflect.DeepEqual(notGrep, before) {
		t.Error("ctrl+g must leave the picker as it was")
	}
	grep, _ := findUpdate(t, model, tea.KeyPressMsg{Code: 'f', Mod: tea.ModCtrl})
	grep = findType(t, grep, "time out")
	if !grep.grepMode || grep.grepPattern != "time out" || grep.query != "" {
		t.Fatalf("grep mode: %+v", grep.grepPattern)
	}
	command, _ = grep.grepCommand("src", findKindDir)
	if command.Args[0] != "/bin/sh" || !reflect.DeepEqual(command.Args[3:], []string{"/usr/local/bin/edc", "time out", "src"}) {
		t.Errorf("grep = %q", command.Args)
	}
	if _, cmd := findUpdate(t, grep, tea.KeyPressMsg{Code: tea.KeyEnter}); cmd == nil {
		t.Error("enter in grep mode must run grep")
	}
	back, _ := findUpdate(t, grep, tea.KeyPressMsg{Code: tea.KeyEscape})
	if back.grepMode || back.cancelled {
		t.Error("esc in grep mode goes back to the list")
	}
}

func TestFindModelDoesNotOpenInsideACommandSubstitution(t *testing.T) {
	model := testFindModel(false)
	model.config.stdoutTerminal = false
	model, _ = findUpdate(t, model, findBatchMsg{entries: []findEntry{findTestEntry("a.txt", findKindFile, 0)}})
	for _, code := range []rune{'o', 'v', 'f'} {
		next, cmd := findUpdate(t, model, tea.KeyPressMsg{Code: code, Mod: tea.ModCtrl})
		if cmd != nil || next.grepMode || next.status != T("find.picker.open_pipe") {
			t.Errorf("ctrl+%c: status %q", code, next.status)
		}
	}
	if !strings.Contains(model.hintLine(), "enter") || strings.Contains(model.hintLine(), "ctrl+o") {
		t.Errorf("hint = %q", model.hintLine())
	}
}

func TestFindModelKeepsResultsOnABrokenRegex(t *testing.T) {
	model := testFindModel(false)
	model.options.regex = true
	model, _ = findUpdate(t, model, findBatchMsg{entries: []findEntry{findTestEntry("a.go", findKindFile, 0), findTestEntry("b.md", findKindFile, 0)}})
	model = findType(t, model, `\.go`)
	model, cmd := findUpdate(t, model, tea.KeyPressMsg{Code: '(', Text: "("})
	if cmd != nil || model.problem == "" || !reflect.DeepEqual(findShown(model), []string{"a.go"}) {
		t.Errorf("problem %q, shown %v", model.problem, findShown(model))
	}
}

func TestFindModelStopsAtTheLimit(t *testing.T) {
	model := testFindModel(false)
	model.limit = 2
	model, _ = findUpdate(t, model, findBatchMsg{entries: []findEntry{findTestEntry("a", findKindFile, 0), findTestEntry("b", findKindFile, 0), findTestEntry("c", findKindFile, 0)}})
	if len(model.paths) != 2 || !model.limited || !strings.Contains(model.statusLine(), "2") {
		t.Errorf("paths %v, limited %v, status %q", model.paths, model.limited, model.statusLine())
	}
}

func TestFindModelLinesFitTheWidth(t *testing.T) {
	model := testFindModel(false)
	model.config.color = true
	model, _ = findUpdate(t, model, tea.WindowSizeMsg{Width: 40, Height: 8})
	model, _ = findUpdate(t, model, findBatchMsg{entries: []findEntry{
		findTestEntry("very/long/directory/name/that/does/not/fit/into/forty/columns/audit_journal.go", findKindFile, 3*time.Hour),
		findTestEntry("한글/디렉터리/이름이/길어서/잘리는/경우의/파일.txt", findKindFile, 0),
		findTestEntry("a\x1bb", findKindLink, 0),
	}})
	model = findType(t, model, "jrn")
	model, cmd := findUpdate(t, model, tea.KeyPressMsg{Code: tea.KeyBackspace})
	model, _ = findUpdate(t, model, cmd())
	model.report = findWalkReport{Skipped: []findSkip{{Path: "/proc", Reason: findSkipPseudo}}, Stalled: []string{"/mnt/nfs"}, Partial: true}
	view := model.View()
	lines := strings.Split(view.Content, "\n")
	if len(lines) != 8 || !view.AltScreen {
		t.Fatalf("lines = %d", len(lines))
	}
	for _, line := range lines {
		if width := ansi.StringWidth(line); width > 40 {
			t.Errorf("width %d: %q", width, line)
		}
		if strings.Contains(ansi.Strip(line), "\x1b") {
			t.Errorf("control byte: %q", line)
		}
	}
	plain := ansi.Strip(view.Content)
	if !strings.Contains(plain, "…") || !strings.Contains(plain, "audit_journ") || !strings.Contains(plain, "3h") || !strings.Contains(plain, "/mnt/nfs") {
		t.Errorf("view = %s", plain)
	}
}

func TestFindTopHitsMatchesAFullSort(t *testing.T) {
	random := rand.New(rand.NewSource(1))
	paths := make([]string, 5000)
	hits := make([]findHit, len(paths))
	for index := range paths {
		paths[index] = strings.Repeat("x", random.Intn(30))
		hits[index] = findHit{index: int32(index), score: int32(random.Intn(50))}
	}
	less := findHitLess(true, paths)
	full := slices.Clone(hits)
	slices.SortStableFunc(full, func(a, b findHit) int { return findCompare(less, a, b) })
	top := findTopHits(hits, 100, less)
	for position := range top {
		if findCompare(less, top[position], full[position]) != 0 {
			t.Fatalf("position %d: %+v vs %+v", position, top[position], full[position])
		}
	}
}

func TestFindAge(t *testing.T) {
	for elapsed, want := range map[time.Duration]string{
		10 * time.Second: "<1m", 5 * time.Minute: "5m", 3 * time.Hour: "3h", 47 * time.Hour: "47h", 3 * 24 * time.Hour: "3d",
		90 * 24 * time.Hour: "3mo", 800 * 24 * time.Hour: "2y",
	} {
		if got := findAge(elapsed); got != want {
			t.Errorf("%v: %q", elapsed, got)
		}
	}
}

// 글자를 치고 바로 Enter를 누르면, 그 글자로 계산한 결과의 맨 위를 골라야 한다.
func TestFindModelEnterWaitsForThePendingSearch(t *testing.T) {
	model := testFindModel(false)
	model, _ = findUpdate(t, model, findBatchMsg{entries: []findEntry{findTestEntry("internal/edc", findKindDir, 0), findTestEntry("internal/edc/locale", findKindDir, time.Hour)}})
	model, search := findUpdate(t, model, tea.KeyPressMsg{Code: 'l', Text: "l"})
	model, quit := findUpdate(t, model, tea.KeyPressMsg{Code: tea.KeyEnter})
	if quit != nil || model.chosen != "" || !model.accept {
		t.Fatalf("enter must wait: chosen %q", model.chosen)
	}
	model, quit = findUpdate(t, model, search())
	if model.chosen != "internal/edc/locale" || quit == nil {
		t.Errorf("chosen %q", model.chosen)
	}
}

// ctrl+f를 누른 뒤 계산이 끝나 선택이 바뀌어도 grep 대상은 누를 때 고른 경로다.
func TestFindModelKeepsTheGrepTarget(t *testing.T) {
	model := testFindModel(false)
	model, _ = findUpdate(t, model, findBatchMsg{entries: []findEntry{findTestEntry("old.log", findKindFile, 0), findTestEntry("app.log", findKindFile, time.Hour)}})
	model, search := findUpdate(t, model, tea.KeyPressMsg{Code: 'a', Text: "a"})
	model, _ = findUpdate(t, model, tea.KeyPressMsg{Code: 'f', Mod: tea.ModCtrl})
	model, _ = findUpdate(t, model, search())
	if model.grepPath != "old.log" || !strings.Contains(ansi.Strip(model.promptLine()), "old.log") {
		t.Errorf("grep path %q, prompt %q", model.grepPath, model.promptLine())
	}
}

// 선택기는 후보가 상한을 넘으면 순회를 멈춘다. 넘은 묶음까지는 화면으로 보내서 화면이 상한에 닿았다고 알린다.
func TestFindPickerSenderStopsTheWalkAtTheLimit(t *testing.T) {
	feed := make(chan []findEntry, 8)
	quit := make(chan struct{})
	send := findPickerSender(findFilter{}, feed, quit, 3)
	batch := []findEntry{{path: "a"}, {path: "b"}}
	if !send(batch) {
		t.Fatal("2 of 3: the walk must go on")
	}
	if send(batch) {
		t.Fatal("4 of 3: the walk must stop")
	}
	if len(feed) != 2 {
		t.Fatalf("%d batches reached the screen", len(feed))
	}
	close(quit)
	if send := findPickerSender(findFilter{}, make(chan []findEntry), quit, 3); send(batch) {
		t.Fatal("a closed screen stops the walk")
	}
}

func TestFindModelPaintsTheAgeApartFromTheSize(t *testing.T) {
	model := testFindModel(false)
	model.config.color = true
	model, _ = findUpdate(t, model, tea.WindowSizeMsg{Width: 60, Height: 8})
	model, _ = findUpdate(t, model, findBatchMsg{entries: []findEntry{findTestEntry("a.go", findKindFile, 3*time.Hour)}})
	view := model.View().Content
	if !strings.Contains(view, richPaint("  3h", richCyan, false)) {
		t.Fatalf("the age is not cyan: %q", view)
	}
}

func TestFindModelOpensAShellWhereTheSelectionIs(t *testing.T) {
	t.Setenv("SHELL", "/bin/test-shell")
	model := testFindModel(false)
	dir, _ := model.shellCommand("src/edc", findKindDir)
	file, _ := model.shellCommand("src/edc/main.go", findKindFile)
	absolute, _ := filepath.Abs("src/edc/main.go")
	absoluteDir, _ := filepath.Abs("src/edc")
	if dir.Path != "/bin/test-shell" || dir.Dir != "src/edc" || dir.Env[len(dir.Env)-1] != "EDC_PATH="+absoluteDir || file.Dir != "src/edc" || file.Env[len(file.Env)-1] != "EDC_PATH="+absolute {
		t.Fatalf("dir %s in %s with %s, file in %s with %s", dir.Path, dir.Dir, dir.Env[len(dir.Env)-1], file.Dir, file.Env[len(file.Env)-1])
	}
	model, _ = findUpdate(t, model, findBatchMsg{entries: []findEntry{findTestEntry("src/edc/main.go", findKindFile, 0)}})
	next, command := findUpdate(t, model, tea.KeyPressMsg{Code: 't', Mod: tea.ModCtrl})
	if command == nil {
		t.Fatal("ctrl+t did not close the picker")
	}
	if _, quit := command().(tea.QuitMsg); !quit || next.shell == nil || next.shell.Dir != "src/edc" || next.chosen != "" {
		t.Fatal("ctrl+t did not close the picker with the shell of the selection")
	}
	// $(edc find) 안에서는 셸을 열지 않는다.
	model.config.stdoutTerminal = false
	if model, command := findUpdate(t, model, tea.KeyPressMsg{Code: 't', Mod: tea.ModCtrl}); command != nil || model.status != T("find.picker.open_pipe") {
		t.Fatalf("pipe: command %v, status %q", command != nil, model.status)
	}
}

func TestFindPickerToggleIgnoreKeepsQueryAndDropsCancelledBatches(t *testing.T) {
	model := testFindModel(false)
	var walks []bool
	model.config.restart = func(_ int, noIgnore bool) { walks = append(walks, noIgnore) }
	normal := findTestEntry("logs/normal.log", findKindFile, 0)
	ignored := findTestEntry("a.log", findKindFile, 0)
	toggle := tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl}

	model, _ = findUpdate(t, model, findBatchMsg{entries: []findEntry{normal}})
	model = findType(t, model, "log")
	model, _ = findUpdate(t, model, toggle)
	model, _ = findUpdate(t, model, findBatchMsg{entries: []findEntry{normal, ignored}, walk: 1})
	model, _ = findUpdate(t, model, findWalkDoneMsg{})
	selected, ok := model.selected()
	if !ok || model.paths[selected] != normal.path || model.query != "log" ||
		!model.walking || !slices.Equal(findShown(model), []string{ignored.path, normal.path}) {
		t.Fatalf("expanded results = %v, query = %q, walking = %v", findShown(model), model.query, model.walking)
	}

	model, cmd := findUpdate(t, model, toggle)
	model, _ = findUpdate(t, model, findBatchMsg{entries: []findEntry{ignored}, walk: 1})
	for _, effect := range cmd().(tea.BatchMsg) {
		model, _ = findUpdate(t, model, effect())
	}
	if !slices.Equal(walks, []bool{true, false}) || !slices.Equal(findShown(model), []string{normal.path}) {
		t.Fatalf("walk modes = %v, restored results = %v", walks, findShown(model))
	}
}

func TestFindPickerIgnoreModeStartsFromCLIAndSkipsStdin(t *testing.T) {
	for _, stdinMode := range []bool{false, true} {
		model := testFindModel(stdinMode)
		model.options.noIgnore = true
		var walks []bool
		model.config.restart = func(_ int, noIgnore bool) { walks = append(walks, noIgnore) }
		model, _ = findUpdate(t, model, model.Init()())
		model, _ = findUpdate(t, model, tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
		want := []bool{true, false}
		if stdinMode {
			want = []bool{true}
		}
		if !slices.Equal(walks, want) {
			t.Errorf("stdin = %v, walk modes = %v, want %v", stdinMode, walks, want)
		}
	}
}

func TestFindPickerShowsIgnoreModeBesideTheResultCount(t *testing.T) {
	model := testFindModel(false)
	model.walking = false
	switchMode := []struct {
		noIgnore bool
		label    string
	}{
		{false, "find.picker.ignore_on"},
		{true, "find.picker.ignore_off"},
	}
	for _, mode := range switchMode {
		model.options.noIgnore = mode.noIgnore
		model.width = ansi.StringWidth(T(mode.label)) + 16
		model.query = strings.Repeat("검색어", 20)
		line := model.promptLine()
		if !strings.HasSuffix(line, T(mode.label)+" · 0/0") || !strings.Contains(line, "█") || ansi.StringWidth(line) > model.width {
			t.Errorf("mode %v at width %d: %q", mode.noIgnore, model.width, line)
		}
	}
	model.config.stdinMode = true
	if line := model.promptLine(); strings.Contains(line, T("find.picker.ignore_off")) {
		t.Errorf("stdin prompt = %q", line)
	}
}

func TestFindPickerIgnoreSpinnerStopsWithItsWalk(t *testing.T) {
	model := testFindModel(false)
	model.config.restart = func(int, bool) {}
	model, cmd := findUpdate(t, model, tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	if cmd == nil || !strings.Contains(model.promptLine(), "⣾ "+T("find.picker.reading")) {
		t.Fatalf("spinner did not start: %q", model.promptLine())
	}
	model, cmd = findUpdate(t, model, findIgnoreTickMsg{walk: model.walk})
	if cmd == nil || !strings.Contains(model.promptLine(), "⣽ "+T("find.picker.reading")) {
		t.Fatalf("spinner did not advance: %q", model.promptLine())
	}
	model, _ = findUpdate(t, model, findWalkDoneMsg{walk: model.walk})
	model, cmd = findUpdate(t, model, findIgnoreTickMsg{walk: model.walk})
	if cmd != nil || strings.Contains(model.promptLine(), T("find.picker.reading")) {
		t.Fatalf("spinner survived walk completion: %q", model.promptLine())
	}
}

// findScopeStub은 내용과 뜻 범위의 검색을 바꿔 끼운다. 받은 요청을 적어 둔다.
func findScopeStub(model findModel, requests *[]findScopeRequest) findModel {
	model.config.scopes = true
	model.config.scopeSearch = func(request findScopeRequest) findScopeResult {
		*requests = append(*requests, request)
		return findScopeResult{total: 2, hits: []findScopeHit{
			{path: "src/a.go", line: 7, end: 7, text: "func " + request.query + "() {}"},
			{path: "src/b.go", line: 12, end: 20, text: request.query},
		}}
	}
	return model
}

func findKey(t *testing.T, model findModel, code rune) (findModel, tea.Cmd) {
	t.Helper()
	return findUpdate(t, model, tea.KeyPressMsg{Code: code})
}

// 범위를 옮기면 같은 질의로 새 범위를 찾는다. 이름 범위의 후보와 결과는 그대로다.
func TestFindModelSwitchesScopeAndKeepsTheQuery(t *testing.T) {
	var requests []findScopeRequest
	model := findScopeStub(testFindModel(false), &requests)
	model, _ = findUpdate(t, model, findBatchMsg{entries: []findEntry{findTestEntry("src/token.go", findKindFile, time.Hour), findTestEntry("docs/a.md", findKindFile, time.Hour)}})
	model = findType(t, model, "token")
	if got := findShown(model); !reflect.DeepEqual(got, []string{"src/token.go"}) {
		t.Fatalf("name scope: %v", got)
	}
	model, cmd := findKey(t, model, tea.KeyRight)
	if model.scope != findScopeText || cmd == nil || !model.scopeRunning {
		t.Fatalf("scope %d cmd %v running %t", model.scope, cmd != nil, model.scopeRunning)
	}
	model, _ = findUpdate(t, model, cmd())
	if len(requests) != 1 || requests[0].scope != findScopeText || requests[0].query != "token" || model.count() != 2 || model.scopeRunning {
		t.Fatalf("requests %+v count %d", requests, model.count())
	}
	if view := model.View().Content; !strings.Contains(view, "src/a.go:7") || !strings.Contains(view, "src/b.go:12-20") || !strings.Contains(view, "["+T("find.picker.scope_text")+"]") {
		t.Fatalf("view:\n%s", view)
	}
	model, cmd = findKey(t, model, tea.KeyRight)
	model, _ = findUpdate(t, model, cmd())
	if model.scope != findScopeMeaning || requests[1].scope != findScopeMeaning {
		t.Fatalf("scope %d requests %+v", model.scope, requests)
	}
	// 한 바퀴 돌아 이름 범위로 오면 앞 결과가 그대로 있다.
	model, cmd = findKey(t, model, tea.KeyRight)
	if model.scope != findScopeName || cmd != nil || !reflect.DeepEqual(findShown(model), []string{"src/token.go"}) {
		t.Fatalf("back to name: scope %d cmd %v shown %v", model.scope, cmd != nil, findShown(model))
	}
	// 다른 범위에서 질의를 바꾸고 돌아오면 이름 범위도 다시 계산한다.
	model, _ = findKey(t, model, tea.KeyLeft)
	model, _ = findUpdate(t, model, tea.KeyPressMsg{Code: tea.KeyBackspace})
	model, _ = findKey(t, model, tea.KeyLeft)
	model, cmd = findKey(t, model, tea.KeyLeft)
	if model.scope != findScopeName || cmd == nil {
		t.Fatalf("scope %d cmd %v", model.scope, cmd != nil)
	}
	model, _ = findUpdate(t, model, cmd())
	if model.nameQuery != "toke" || !reflect.DeepEqual(findShown(model), []string{"src/token.go"}) {
		t.Fatalf("name query %q shown %v", model.nameQuery, findShown(model))
	}
}

// 글자를 칠 때마다 찾지 않는다. 입력이 멈춘 뒤 한 번 찾고, 도는 동안 바뀐 질의는 끝난 뒤에 다시 찾는다. 늦게 온 결과는 버린다.
func TestFindModelScopeSearchWaitsAndDropsStaleResults(t *testing.T) {
	var requests []findScopeRequest
	model := findScopeStub(testFindModel(false), &requests)
	model, _ = findKey(t, model, tea.KeyRight)
	model, _ = findUpdate(t, model, tea.KeyPressMsg{Code: 'a', Text: "a"})
	if model.scopeRunning || len(requests) != 0 {
		t.Fatal("a one-letter query started a search")
	}
	model, first := findUpdate(t, model, tea.KeyPressMsg{Code: 'b', Text: "b"})
	model, second := findUpdate(t, model, tea.KeyPressMsg{Code: 'c', Text: "c"})
	if first == nil || second == nil || model.scopeRunning {
		t.Fatalf("typing must only schedule a search: %v %v %t", first != nil, second != nil, model.scopeRunning)
	}
	// 앞 글자의 대기는 지나간 세대라 아무것도 하지 않는다.
	model, cmd := findUpdate(t, model, findScopeTickMsg{generation: model.scopeGeneration - 1})
	if cmd != nil || model.scopeRunning {
		t.Fatal("a stale tick started a search")
	}
	model, search := findUpdate(t, model, findScopeTickMsg{generation: model.scopeGeneration})
	if search == nil || !model.scopeRunning {
		t.Fatal("the current tick did not start a search")
	}
	// 도는 동안 질의가 바뀌고 그 대기도 끝났다. 검색은 하나만 돈다.
	model, _ = findUpdate(t, model, tea.KeyPressMsg{Code: 'd', Text: "d"})
	model, cmd = findUpdate(t, model, findScopeTickMsg{generation: model.scopeGeneration})
	if cmd != nil || !model.scopeStale {
		t.Fatalf("a second search started while one runs: cmd %v stale %t", cmd != nil, model.scopeStale)
	}
	model, again := findUpdate(t, model, search())
	if again == nil || model.count() != 0 || !model.scopeRunning {
		t.Fatalf("the stale result must be dropped and the search repeated: cmd %v count %d", again != nil, model.count())
	}
	model, _ = findUpdate(t, model, again())
	if len(requests) != 2 || requests[1].query != "abcd" || model.count() != 2 || model.scopeRunning {
		t.Fatalf("requests %+v count %d", requests, model.count())
	}
}

// edc find는 어느 범위에서나 경로만 쓴다. edc search의 화면만 내용과 뜻 범위에서 경로:줄을 쓴다.
func TestFindModelChoiceIsAPathForFindAndALineForSearch(t *testing.T) {
	for _, lineChoice := range []bool{false, true} {
		var requests []findScopeRequest
		model := findScopeStub(testFindModel(false), &requests)
		model.config.lineChoice = lineChoice
		model, _ = findUpdate(t, model, findBatchMsg{entries: []findEntry{findTestEntry("src/token.go", findKindFile, time.Hour)}})
		named, _ := findUpdate(t, model, tea.KeyPressMsg{Code: tea.KeyEnter})
		if named.chosen != "src/token.go" {
			t.Fatalf("lineChoice %t name scope: %q", lineChoice, named.chosen)
		}
		model = findType(t, model, "token")
		model, cmd := findKey(t, model, tea.KeyRight)
		model, _ = findUpdate(t, model, cmd())
		model, _ = findKey(t, model, tea.KeyDown)
		model, _ = findUpdate(t, model, tea.KeyPressMsg{Code: tea.KeyEnter})
		want := "src/b.go"
		if lineChoice {
			want = "src/b.go:12"
		}
		if model.chosen != want {
			t.Fatalf("lineChoice %t text scope: %q, want %q", lineChoice, model.chosen, want)
		}
	}
}

// stdin 후보는 찾을 파일이 없으므로 범위 탭이 없다. 탭이 있으면 목록이 한 줄 줄어든다. 제외 규칙을 바꾸면 내용 범위도 다시 찾는다.
func TestFindModelScopeTabsLayoutAndIgnoreToggle(t *testing.T) {
	var requests []findScopeRequest
	piped := findScopeStub(testFindModel(true), &requests)
	if moved, cmd := findKey(t, piped, tea.KeyRight); moved.scope != findScopeName || cmd != nil || moved.tabs() || moved.rows() != piped.height-3 {
		t.Fatalf("stdin mode: scope %d tabs %t rows %d", moved.scope, moved.tabs(), moved.rows())
	}
	plain := testFindModel(false)
	if moved, _ := findKey(t, plain, tea.KeyRight); moved.scope != findScopeName || plain.rows() != plain.height-3 {
		t.Fatal("a model without scopes moved or lost a row")
	}
	model := findScopeStub(testFindModel(false), &requests)
	model.config.restart = func(int, bool) {}
	if model.rows() != model.height-4 || !strings.Contains(model.View().Content, T("find.picker.scope_hint")) {
		t.Fatalf("rows %d", model.rows())
	}
	model = findType(t, model, "token")
	model, cmd := findKey(t, model, tea.KeyRight)
	model, _ = findUpdate(t, model, cmd())
	model, cmd = findUpdate(t, model, tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	if !model.options.noIgnore || !model.scopeRunning || cmd == nil || model.count() != 0 {
		t.Fatalf("noIgnore %t running %t count %d", model.options.noIgnore, model.scopeRunning, model.count())
	}
}

// 맞은 줄 둘레를 줄 번호와 함께 읽는다. 파일 앞부분에 없는 줄도 보인다.
func TestLoadFindPreviewAtShowsTheHitLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "big.txt")
	var content strings.Builder
	for line := 1; line <= 5000; line++ {
		content.WriteString("line " + strings.Repeat("x", 40) + "\n")
	}
	if err := os.WriteFile(path, []byte(content.String()), 0600); err != nil {
		t.Fatal(err)
	}
	preview := loadFindPreviewAt(path, 4000, 4002, findTestNow)
	if len(preview.lines) == 0 || !strings.HasPrefix(preview.lines[0], " 3997  line") || preview.hitFrom != 3 || preview.hitTo != 6 || preview.note != "" {
		t.Fatalf("first %q hit %d-%d note %q", findFirst(preview.lines, 1), preview.hitFrom, preview.hitTo, preview.note)
	}
	if missing := loadFindPreviewAt(filepath.Join(t.TempDir(), "none"), 3, 3, findTestNow); missing.note == "" || len(missing.lines) != 0 {
		t.Fatalf("missing file: %+v", missing)
	}
}

// 질의 없는 edc search는 터미널에서만 선택 화면을 연다. --text와 --meaning은 여는 범위를 고르고, 고른 것은 경로:줄로 쓴다.
func TestSearchWithoutAQueryOpensThePickerOnATerminal(t *testing.T) {
	old := findPicker
	t.Cleanup(func() { findPicker = old })
	var seen []findEnv
	findPicker = func(_ findOptions, env findEnv) (int, bool) {
		seen = append(seen, env)
		return 0, true
	}
	var out, errout strings.Builder
	if code := runSearchWithInput(nil, strings.NewReader(""), false, &out, &errout); code != 2 || len(seen) != 0 || !strings.Contains(errout.String(), "edc search") {
		t.Fatalf("no terminal: code %d picker calls %d stderr %q", code, len(seen), errout.String())
	}
	for _, test := range []struct {
		args  []string
		scope findScope
	}{
		{nil, findScopeName},
		{[]string{"--text"}, findScopeText},
		{[]string{"--meaning"}, findScopeMeaning},
		// -E, -i, --hidden은 내용 범위의 옵션이므로 내용 범위로 연다. 직접 고른 범위가 앞선다.
		{[]string{"-E"}, findScopeText},
		{[]string{"-i"}, findScopeText},
		{[]string{"--hidden"}, findScopeText},
		{[]string{"--no-ignore"}, findScopeName},
		{[]string{"--name", "-E"}, findScopeName},
		{[]string{"--meaning", "--hidden"}, findScopeMeaning},
	} {
		seen = nil
		if code := runSearchWithInput(test.args, strings.NewReader(""), true, &out, &errout); code != 0 || len(seen) != 1 || seen[0].scope != test.scope || !seen[0].lineChoice {
			t.Fatalf("%v: code %d env %+v", test.args, code, seen)
		}
	}
	// --hidden, -i, -E, --no-ignore는 화면의 내용 범위로 넘어간다.
	var picked []findOptions
	findPicker = func(options findOptions, env findEnv) (int, bool) {
		seen, picked = append(seen, env), append(picked, options)
		return 0, true
	}
	seen = nil
	if code := runSearchWithInput([]string{"--text", "--hidden", "-i", "-E", "--no-ignore"}, strings.NewReader(""), true, &out, &errout); code != 0 || len(seen) != 1 ||
		!seen[0].scopeHidden || !seen[0].scopeIgnoreCase || !picked[0].regex || !picked[0].noIgnore {
		t.Fatalf("options: code %d env %+v options %+v", code, seen, picked)
	}
	seen = nil
	for _, args := range [][]string{{"--json"}, {"index"}, {"-m", "0"}} {
		if code := runSearchWithInput(args, strings.NewReader(""), true, &out, &errout); code != 2 || len(seen) != 0 {
			t.Fatalf("%v: code %d picker calls %d", args, code, len(seen))
		}
	}
}

// 내용 범위에서 ctrl+o와 ctrl+v는 그 범위에서 고른 파일을 연다. 이름 후보가 늘어도 고른 줄은 그대로다.
func TestFindModelScopeOpensTheSelectedHitAndKeepsTheCursor(t *testing.T) {
	var requests []findScopeRequest
	model := findScopeStub(testFindModel(false), &requests)
	model, _ = findUpdate(t, model, findBatchMsg{entries: []findEntry{findTestEntry("zz/first.go", findKindFile, time.Minute), findTestEntry("zz/second.go", findKindFile, time.Hour)}})
	model = findType(t, model, "token")
	model, cmd := findKey(t, model, tea.KeyRight)
	model, _ = findUpdate(t, model, cmd())
	model, _ = findKey(t, model, tea.KeyDown)
	var opened string
	model.open(func(path string, _ findKind) (*exec.Cmd, string) {
		opened = path
		return nil, "stop"
	}, "editor")
	if opened != "src/b.go" {
		t.Fatalf("opened %q, want the selected hit", opened)
	}
	model, _ = findUpdate(t, model, findBatchMsg{entries: []findEntry{findTestEntry("zz/third.go", findKindFile, time.Second)}})
	if path, _, line, ok := model.selection(); !ok || path != "src/b.go" || line != 12 || model.cursor != 1 {
		t.Fatalf("after a walk batch: %q:%d cursor %d", path, line, model.cursor)
	}
}

// 질의를 치고 바로 Enter를 누르면 앞 질의의 줄을 고르지 않는다. 새 결과가 오면 맨 위를 고른다.
func TestFindModelScopeEnterWaitsForTheCurrentQuery(t *testing.T) {
	var requests []findScopeRequest
	model := findScopeStub(testFindModel(false), &requests)
	model.config.lineChoice = true
	model = findType(t, model, "old")
	model, cmd := findKey(t, model, tea.KeyRight)
	model, _ = findUpdate(t, model, cmd())
	model, _ = findUpdate(t, model, tea.KeyPressMsg{Code: 'x', Text: "x"})
	model, cmd = findUpdate(t, model, tea.KeyPressMsg{Code: tea.KeyEnter})
	if model.chosen != "" || !model.accept || cmd != nil {
		t.Fatalf("enter chose %q before the search", model.chosen)
	}
	model, search := findUpdate(t, model, findScopeTickMsg{generation: model.scopeGeneration})
	model, _ = findUpdate(t, model, search())
	if model.chosen != "src/a.go:7" || requests[len(requests)-1].query != "oldx" {
		t.Fatalf("chosen %q requests %+v", model.chosen, requests)
	}
}

// stop이 켜지면 코드 검색은 남은 디렉터리와 파일을 건너뛴다. 새 검색이 필요해지면 도는 검색의 stop이 켜진다.
func TestFindScopeSearchStopsWhenAsked(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 40; i++ {
		path := filepath.Join(root, fmt.Sprintf("d%02d", i), "a.txt")
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(strings.Repeat("needle here\n", 30)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	whole := findScopeSearchHost(findScopeRequest{scope: findScopeText, query: "needle", paths: []string{root}})
	if len(whole.hits) != findScopeTop || !whole.partial || whole.note != "" {
		t.Fatalf("cap: %d hits partial %t note %q", len(whole.hits), whole.partial, whole.note)
	}
	stopped := findScopeSearchHost(findScopeRequest{scope: findScopeText, query: "needle", paths: []string{root}, stop: func() bool { return true }})
	if len(stopped.hits) != 0 || !stopped.partial || stopped.note != T("find.picker.scope_partial") {
		t.Fatalf("stop: %d hits partial %t note %q", len(stopped.hits), stopped.partial, stopped.note)
	}
	// 소문자 질의는 대소문자를 가리지 않는다.
	if err := os.WriteFile(filepath.Join(root, "case.txt"), []byte("UniqueWord\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if lower := findScopeSearchHost(findScopeRequest{scope: findScopeText, query: "uniqueword", paths: []string{root}}); len(lower.hits) != 1 || lower.hits[0].line != 1 || lower.partial {
		t.Fatalf("lower case: %+v", lower)
	}
	if upper := findScopeSearchHost(findScopeRequest{scope: findScopeText, query: "UNIQUEWORD", paths: []string{root}}); len(upper.hits) != 0 {
		t.Fatalf("upper case: %+v", upper)
	}

	var requests []findScopeRequest
	model := findScopeStub(testFindModel(false), &requests)
	model = findType(t, model, "ab")
	model, _ = findKey(t, model, tea.KeyRight)
	running := model.scopeCancel
	if running == nil || running.Load() {
		t.Fatal("a running search must have a live stop flag")
	}
	model, _ = findUpdate(t, model, tea.KeyPressMsg{Code: 'c', Text: "c"})
	if !running.Load() {
		t.Fatal("a new query did not stop the running search")
	}
}

// 내용 범위는 정규식, 제외 규칙, 숨김 파일, 대소문자 옵션을 실제 검색에 넘긴다.
func TestFindScopeTextSearchPassesItsOptions(t *testing.T) {
	root := t.TempDir()
	for name, content := range map[string]string{
		".git/HEAD": "ref: refs/heads/main\n", ".gitignore": "build/\n",
		"src/a.go": "func ValidateToken() {}\n", "build/b.go": "func ValidateToken() {}\n", ".hid/c.go": "func ValidateToken() {}\n",
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(root)
	for _, test := range []struct {
		name    string
		request findScopeRequest
		want    []string
	}{
		{"default", findScopeRequest{query: "ValidateToken"}, []string{"src/a.go"}},
		{"hidden", findScopeRequest{query: "ValidateToken", hidden: true}, []string{".hid/c.go", "src/a.go"}},
		{"no ignore adds hidden", findScopeRequest{query: "ValidateToken", noIgnore: true}, []string{".hid/c.go", "build/b.go", "src/a.go"}},
		{"regex", findScopeRequest{query: "Validate[A-Z]oken\\(", regex: true}, []string{"src/a.go"}},
		{"literal brackets", findScopeRequest{query: "Validate[A-Z]oken"}, nil},
		{"upper case is exact", findScopeRequest{query: "VALIDATETOKEN"}, nil},
		{"ignore case", findScopeRequest{query: "VALIDATETOKEN", ignoreCase: true}, []string{"src/a.go"}},
	} {
		test.request.scope, test.request.paths = findScopeText, []string{"."}
		var got []string
		for _, hit := range findScopeSearchHost(test.request).hits {
			got = append(got, hit.path)
		}
		slices.Sort(got)
		if !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: %v, want %v", test.name, got, test.want)
		}
	}
}

// 뜻 범위는 키워드 순위로 내려간 것, 너무 긴 질의, 검색 실패를 상태 줄에 알린다. 모델을 확인하거나 내려받지 않는다.
func TestFindScopeMeaningSearchReportsItsState(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package a\n\n// ValidateToken checks the token.\nfunc ValidateToken() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	oldInstalled, oldEnsure := grepSemanticInstalled, grepSemanticEnsure
	t.Cleanup(func() { grepSemanticInstalled, grepSemanticEnsure = oldInstalled, oldEnsure })
	grepSemanticInstalled = func() bool { return false }
	grepSemanticEnsure = func(io.Reader, bool, bool, io.Writer) error {
		t.Error("the picker asked for the model")
		return errors.New("stop")
	}
	found := findScopeSearchHost(findScopeRequest{scope: findScopeMeaning, query: "ValidateToken", paths: []string{"."}})
	if len(found.hits) != 1 || found.hits[0].path != "a.go" || found.hits[0].line == 0 || found.note != T("find.picker.scope_keyword") {
		t.Fatalf("keyword: %+v", found)
	}
	if err := os.Mkdir("big", 0700); err != nil {
		t.Fatal(err)
	}
	half := strings.Repeat("x\n", grepAskMaxChunks/2*grepAskChunkLines)
	for _, name := range []string{"1.txt", "2.txt", "3.txt"} {
		if err := os.WriteFile(filepath.Join("big", name), []byte(half), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if big := findScopeSearchHost(findScopeRequest{scope: findScopeMeaning, query: "missing", paths: []string{"big"}}); big.note != T("find.picker.scope_keyword")+" · "+T("grep.ask.budget") {
		t.Fatalf("budget note: %q", big.note)
	}
	if long := findScopeSearchHost(findScopeRequest{scope: findScopeMeaning, query: strings.Repeat("term ", 33), paths: []string{"."}}); len(long.hits) != 0 || long.note != T("grep.ask.query_limit") {
		t.Fatalf("long query: %+v", long)
	}
	if failed := findScopeSearchHost(findScopeRequest{scope: findScopeMeaning, query: "ValidateToken", paths: []string{"no-such-dir"}}); len(failed.hits) != 0 || !strings.Contains(failed.note, T("find.picker.scope_failed")) {
		t.Fatalf("missing path: %+v", failed)
	}
}

// 질의를 고친 직후에는 보이는 줄이 앞 질의의 결과다. 그 줄을 여는 키는 새 결과가 올 때까지 받지 않는다.
func TestFindModelScopeDoesNotOpenAStaleHit(t *testing.T) {
	var requests []findScopeRequest
	model := findScopeStub(testFindModel(false), &requests)
	model = findType(t, model, "old")
	model, cmd := findKey(t, model, tea.KeyRight)
	model, _ = findUpdate(t, model, cmd())
	opened := 0
	build := func(string, findKind) (*exec.Cmd, string) {
		opened++
		return nil, "stop"
	}
	model.open(build, "editor")
	if opened != 1 {
		t.Fatalf("a fresh hit did not open: %d", opened)
	}
	model, _ = findUpdate(t, model, tea.KeyPressMsg{Code: 'x', Text: "x"})
	model.open(build, "editor")
	if next, _ := findUpdate(t, model, tea.KeyPressMsg{Code: 'f', Mod: tea.ModCtrl}); opened != 1 || next.grepMode {
		t.Fatalf("a stale hit was used: opened %d grep %t", opened, next.grepMode)
	}
	if next, _ := findUpdate(t, model, tea.KeyPressMsg{Code: 't', Mod: tea.ModCtrl}); next.shell != nil {
		t.Fatal("ctrl+t used a stale hit")
	}
}

// 맞은 줄이 읽기 한도 뒤에 있으면 빈 파일로 보이지 않고 그 사실을 알린다. 줄바꿈 없는 큰 파일도 메모리에 올리지 않는다.
func TestLoadFindPreviewAtReportsAMatchPastTheReadLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sparse.txt")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(findScopePreviewBytes + 1<<20); err != nil {
		t.Fatal(err)
	}
	file.Close()
	preview := loadFindPreviewAt(path, 9, 9, findTestNow)
	if len(preview.lines) != 0 || preview.note != T("find.preview.past", formatSizeShort(findScopePreviewBytes)) {
		t.Fatalf("lines %d note %q", len(preview.lines), preview.note)
	}
	long := filepath.Join(t.TempDir(), "long.txt")
	if err := os.WriteFile(long, []byte("first\n"+strings.Repeat("x", 1<<20)+"\nthird\n"), 0600); err != nil {
		t.Fatal(err)
	}
	preview = loadFindPreviewAt(long, 3, 3, findTestNow)
	if len(preview.lines) != 3 || len(preview.lines[1]) > findScopePreviewLine+16 || !strings.HasSuffix(preview.lines[2], "third") || preview.hitFrom != 2 {
		t.Fatalf("lines %d second %d bytes hit %d", len(preview.lines), len(preview.lines[1]), preview.hitFrom)
	}
}

// 시간 한도는 내용 범위에만 있다. 뜻 범위의 첫 검색은 색인을 만드느라 한도보다 오래 걸리므로, 새 질의가 올 때만 멈춘다.
func TestFindScopeTimeLimitAppliesToTextOnly(t *testing.T) {
	for _, test := range []struct {
		keys  int
		scope findScope
		timed bool
	}{{1, findScopeText, true}, {2, findScopeMeaning, false}} {
		var requests []findScopeRequest
		now := findTestNow
		model := testFindModel(false)
		model.config.now = func() time.Time { return now }
		model = findScopeStub(model, &requests)
		model = findType(t, model, "ab")
		var cmd tea.Cmd
		for range test.keys {
			model, cmd = findKey(t, model, tea.KeyRight)
			if model.scope != test.scope {
				model, _ = findUpdate(t, model, cmd())
			}
		}
		cmd()
		request := requests[len(requests)-1]
		if request.scope != test.scope || request.stop() {
			t.Fatalf("scope %d stopped at the start: %+v", test.scope, request)
		}
		now = now.Add(findScopeTimeout + time.Second)
		if request.stop() != test.timed {
			t.Fatalf("scope %d past the limit: stop %t", test.scope, request.stop())
		}
		findUpdate(t, model, tea.KeyPressMsg{Code: 'c', Text: "c"})
		if !request.stop() {
			t.Fatalf("scope %d: a new query did not stop the search", test.scope)
		}
	}
}

// 화면의 stop은 파일 읽기와 임베딩까지 닿는다. 닿지 않으면 새 질의가 앞 검색이 끝날 때까지 기다린다.
func TestFindScopeMeaningSearchStopsWhenAsked(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package a\n\n// ValidateToken checks the token.\nfunc ValidateToken() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	oldInstalled, oldEnsure, oldEncode, oldCache := grepSemanticInstalled, grepSemanticEnsure, grepSemanticEncode, grepSemanticCacheRoot
	t.Cleanup(func() {
		grepSemanticInstalled, grepSemanticEnsure, grepSemanticEncode, grepSemanticCacheRoot = oldInstalled, oldEnsure, oldEncode, oldCache
	})
	grepSemanticEnsure = func(io.Reader, bool, bool, io.Writer) error { return nil }
	grepSemanticCacheRoot = t.TempDir()
	halted, encoding := false, false
	grepSemanticEncode = func(texts []string, _ io.Writer, stop func() bool) (grepSemanticEncoded, error) {
		encoding = true
		// 임베딩하는 사이에 새 질의가 온 상황이다.
		halted = true
		if stop == nil || !stop() {
			t.Error("the encoder did not see the stop of the picker")
		}
		return grepSemanticEncoded{Revision: "stop", Vectors: make([][]float32, len(texts))}, errGrepSearchStopped
	}
	search := func() findScopeResult {
		return findScopeSearchHost(findScopeRequest{scope: findScopeMeaning, query: "ValidateToken", paths: []string{root}, stop: func() bool { return halted }})
	}
	for _, installed := range []bool{false, true} {
		grepSemanticInstalled = func() bool { return installed }
		halted, encoding = true, false
		if stopped := search(); len(stopped.hits) != 0 || encoding {
			t.Fatalf("installed %t: a stopped search returned %+v, encoded %t", installed, stopped, encoding)
		}
	}
	halted, encoding = false, false
	if stopped := search(); len(stopped.hits) != 0 || !encoding {
		t.Fatalf("stopped while embedding: %+v, encoded %t", stopped, encoding)
	}
	grepSemanticInstalled = func() bool { return false }
	halted = false
	if whole := search(); len(whole.hits) != 1 {
		t.Fatalf("a live stop changed the result: %+v", whole)
	}
}
