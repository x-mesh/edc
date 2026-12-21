package edc

import (
	"context"
	"fmt"
	"image/color"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// duBrowser는 사람이 보는 터미널에서 부른 edc du다. 탐색이 도는 동안 읽은 디렉터리 수를 보이고, 끝나면 큰
// 항목부터 디렉터리를 내려가며 본다. 읽기만 한다. 파일을 지우거나 바꾸는 키는 두지 않는다.
type duBrowser struct {
	root         string
	started      time.Time
	now          func() time.Time
	progress     *atomic.Int64
	cancel       context.CancelFunc
	job          *duScanJob
	stopping     bool
	noBrowse     bool
	workers      int
	spinnerFrame int
	// quitAfterScan은 탐색 중에 Ctrl-C를 눌렀다는 뜻이다. 탐색이 멈추면 화면을 열지 않고 닫는다.
	quitAfterScan bool
	scanned       bool
	scan          duScan
	err           error
	current       *duNode
	cursor        int
	offset        int
	width         int
	height        int
	color         bool
	// refresh는 탐색이 끝난 뒤에 생긴다. refreshSetting과 refreshCtx는 그때 쓸 --refresh 값과 화면의 수명이다.
	refresh        *duRefresher
	refreshSetting duRefreshSetting
	refreshCtx     context.Context
	// shell은 c로 고른 줄의 셸이다. 화면을 닫은 뒤 edc를 이 셸로 바꾼다.
	shell *exec.Cmd
	// others는 나머지 파일 줄을 Enter로 펼친 목록이다. nil이 아니면 current의 항목 대신 이 파일을 나열한다.
	others []*duNode
	// othersErr는 그 목록을 읽지 못한 이유다. 다음 키를 누를 때까지 아래 줄에 보인다.
	othersErr string
	// othersRead는 마지막으로 보낸 나머지 파일 읽기의 번호다. 보던 목록을 바꾸는 키가 올려, 그 전에 보낸 읽기의 결과는 버린다.
	othersRead int
	// othersPending은 othersRead 번 읽기의 결과를 아직 받지 않았다는 뜻이다. 처음 읽는 동안 갱신이 그 디렉터리를 다시
	// 읽으면, 목록이 아직 없어도 다시 읽어야 이전 트리 기준의 결과를 버린다.
	othersPending bool
}

// duScanJob은 화면 밖에서 도는 탐색이다. finished를 닫아 끝을 알린다. 화면이 먼저 끝나도 결과를 다시 읽을 수
// 있게 channel로 값을 넘기지 않고 닫기만 한다.
type duScanJob struct {
	finished chan struct{}
	scan     duScan
	err      error
}

type duScanDoneMsg struct{}

type duTickMsg struct{}

// duOthersMsg는 dir에서 다시 읽은 나머지 파일이다. read는 readOthers가 보낸 번호다.
type duOthersMsg struct {
	read  int
	dir   *duNode
	files []*duNode
	err   error
}

// duBrowseRow는 화면의 한 줄이다. node가 없으면 큰 파일로 남기지 않은 파일을 합친 줄이거나 건너뛴 마운트다.
type duBrowseRow struct {
	node  *duNode
	mount *duMount
	bytes uint64
	files int64
}

const (
	duBrowseTick = 100 * time.Millisecond
	duBarWidth   = 10
)

// duBrowse는 화면을 닫을 때까지 센 결과를 돌려준다. shell이 nil이 아니면 c로 화면을 닫은 것이다.
func duBrowse(ctx context.Context, cancel context.CancelFunc, options duOptions, sources duSources, started time.Time, noBrowse bool, refresh duRefreshSetting) (scan duScan, shell *exec.Cmd, err error) {
	options.progress = new(atomic.Int64)
	job := &duScanJob{finished: make(chan struct{})}
	go func() {
		job.scan, job.err = duWalk(ctx, options, sources)
		close(job.finished)
	}()
	// 화면은 탐색의 --timeout보다 오래 열려 있을 수 있다. 다시 읽기는 화면이 닫힐 때 멈춘다.
	refreshCtx, stopRefresh := context.WithCancel(context.Background())
	defer stopRefresh()
	model := newDuBrowseModel(options, cancel, job, started, noBrowse)
	model.refreshSetting, model.refreshCtx = refresh, refreshCtx
	final, runErr := tea.NewProgram(model, tea.WithInput(os.Stdin), tea.WithOutput(os.Stdout)).Run()
	if runErr != nil {
		fmt.Fprintln(os.Stderr, runErr)
	}
	if browser, ok := final.(duBrowser); ok && browser.scanned {
		return browser.scan, browser.shell, browser.err
	}
	// 화면이 탐색보다 먼저 끝났다. 탐색을 멈추고 그때까지 센 값을 받는다.
	cancel()
	<-job.finished
	return job.scan, nil, job.err
}

// newDuBrowseModel은 화면 모델에 실제 탐색의 옵션을 옮긴다. 진행 줄의 worker 수는 여기서 정해진다.
func newDuBrowseModel(options duOptions, cancel context.CancelFunc, job *duScanJob, started time.Time, noBrowse bool) duBrowser {
	model := newDuBrowser(options.root, options.progress, cancel, job, started, time.Now, true)
	model.noBrowse = noBrowse
	model.workers = options.workers
	return model
}

func newDuBrowser(root string, progress *atomic.Int64, cancel context.CancelFunc, job *duScanJob, started time.Time, now func() time.Time, color bool) duBrowser {
	return duBrowser{root: root, started: started, now: now, progress: progress, cancel: cancel, job: job, color: color, width: 80, height: 24}
}

func (model duBrowser) Init() tea.Cmd { return tea.Batch(model.tick(), model.wait()) }

func (model duBrowser) tick() tea.Cmd {
	return tea.Tick(duBrowseTick, func(time.Time) tea.Msg { return duTickMsg{} })
}

func (model duBrowser) wait() tea.Cmd {
	job := model.job
	return func() tea.Msg {
		<-job.finished
		return duScanDoneMsg{}
	}
}

func (model duBrowser) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	switch value := message.(type) {
	case tea.WindowSizeMsg:
		model.width, model.height = value.Width, value.Height
		model.keepCursor()
	case duTickMsg:
		if !model.scanned {
			model.spinnerFrame = (model.spinnerFrame + 1) % len(liveSpinnerFrames)
			return model, model.tick()
		}
	case duScanDoneMsg:
		model.scanned, model.scan, model.err = true, model.job.scan, model.job.err
		if model.err != nil || model.quitAfterScan || model.noBrowse {
			return model, tea.Quit
		}
		model.current, model.cursor, model.offset = model.scan.root, 0, 0
		if model.refreshCtx != nil {
			model.refresh = newDuRefresher(model.refreshCtx, model.refreshSetting, model.scan, model.started)
		}
		if model.refresh != nil && model.refresh.on {
			return model, model.refresh.tick()
		}
	case duRefreshTickMsg:
		refresher := model.refresh
		if refresher == nil || !refresher.on || refresher.running || value.generation != refresher.generation {
			return model, nil
		}
		return model, refresher.poll(model.scan.root)
	case duRefreshDoneMsg:
		return model.refreshed(value.result)
	case duOthersMsg:
		return model.showOthers(value), nil
	case tea.KeyPressMsg:
		if model.noBrowse && value.String() != "ctrl+c" {
			return model, nil
		}
		if !model.scanned {
			return model.stopKey(value)
		}
		return model.browseKey(value)
	}
	return model, nil
}

// stopKey는 탐색 중의 키다. q와 Esc는 탐색을 멈추고 그때까지 센 결과를 화면에 연다. 오래 기다린 탐색 결과를
// 바로 버리지 않으려는 것이다. Ctrl-C는 다른 화면처럼 빠져나가되, 멈춘 결과는 닫은 뒤에 출력한다.
func (model duBrowser) stopKey(key tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch key.String() {
	case "ctrl+c":
		model.quitAfterScan = true
		fallthrough
	case "q", "esc":
		if !model.stopping && model.cancel != nil {
			model.stopping = true
			model.cancel()
		}
	}
	return model, nil
}

func (model duBrowser) browseKey(key tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	rows := model.rows()
	page := max(1, model.listRows())
	var command tea.Cmd
	model.othersErr = ""
	switch key.String() {
	case "q", "ctrl+c":
		return model, tea.Quit
	case "c":
		model.shell = model.shellCommand(rows)
		return model, tea.Quit
	case "a":
		if refresher := model.refresh; refresher != nil {
			refresher.on, refresher.reason = !refresher.on, ""
			refresher.generation++
			if refresher.on && !refresher.running {
				command = refresher.tick()
			}
		}
	case "r":
		command = model.rescanCurrent()
	case "up", "k":
		model.cursor--
	case "down", "j":
		model.cursor++
	case "pgup":
		model.cursor -= page
	case "pgdown":
		model.cursor += page
	case "home", "g":
		model.cursor = 0
	case "end", "G":
		model.cursor = len(rows) - 1
	case "enter", "right", "l":
		if model.cursor >= 0 && model.cursor < len(rows) {
			switch row := rows[model.cursor]; {
			case row.node != nil && row.node.dir:
				model.current, model.cursor, model.offset = row.node, 0, 0
				model.othersRead, model.othersPending = model.othersRead+1, false
			case row.node == nil && row.mount == nil:
				model.othersRead, model.othersPending = model.othersRead+1, true
				command = model.readOthers(model.othersRead)
			}
		}
	case "left", "h", "backspace", "esc":
		// 위로 올라가면 방금 나온 디렉터리나 나머지 파일 줄에 커서를 둔다. 맨 위에서는 아무것도 하지 않는다.
		model.othersRead, model.othersPending = model.othersRead+1, false
		if model.others != nil {
			model.others, model.cursor, model.offset = nil, 0, 0
			for index, row := range model.rows() {
				if row.node == nil && row.mount == nil {
					model.cursor = index
				}
			}
		} else if parent := model.current.parent; parent != nil {
			from := model.current
			model.current, model.cursor, model.offset = parent, 0, 0
			for index, row := range model.rows() {
				if row.node == from {
					model.cursor = index
				}
			}
		}
	}
	model.keepCursor()
	return model, command
}

// readOthers는 지금 디렉터리의 나머지 파일을 화면 밖에서 읽는다. 파일이 많은 디렉터리에서도 키 입력이 멈추지 않게 한다.
// 트리는 Update에서만 고치므로 이미 줄로 둔 이름은 여기서 모아 넘긴다.
func (model duBrowser) readOthers(read int) tea.Cmd {
	dir, walker := model.current, model.scan.walker
	kept := make(map[string]bool, len(dir.children))
	for _, child := range dir.children {
		kept[child.name] = true
	}
	path := duNodePath(dir)
	return func() tea.Msg {
		files, err := duReadOthers(walker, dir, path, kept)
		return duOthersMsg{read: read, dir: dir, files: files, err: err}
	}
}

// showOthers는 읽은 나머지 파일을 연다. 그사이 목록을 옮겼으면 버린다. ←로 닫은 목록이 늦게 온 결과로 다시 열리지 않게 한다.
// 이미 열려 있으면 고른 파일을 유지한다.
func (model duBrowser) showOthers(message duOthersMsg) duBrowser {
	if message.read != model.othersRead || message.dir != model.current {
		return model
	}
	model.othersPending = false
	if message.err != nil {
		model.othersErr = T("du.browse.other_failed", message.err.Error())
		return model
	}
	selected := ""
	if rows := model.rows(); model.others != nil && model.cursor >= 0 && model.cursor < len(rows) {
		selected = rows[model.cursor].name()
	}
	model.others, model.cursor = message.files, 0
	if selected == "" {
		model.offset = 0
	}
	for index, file := range model.others {
		if file.name == selected {
			model.cursor = index
		}
	}
	model.keepCursor()
	return model
}

// rescanCurrent는 보던 디렉터리를 다시 읽는다. 읽는 중이면 끝난 뒤에 읽는다.
func (model duBrowser) rescanCurrent() tea.Cmd {
	refresher := model.refresh
	if refresher == nil {
		return nil
	}
	if refresher.running {
		refresher.pending = model.current
		return nil
	}
	return refresher.rescan(model.current)
}

// shellCommand는 고른 줄의 위치에서 열 셸이다. 디렉터리는 그 안, 파일은 파일이 든 디렉터리, 나머지 파일 줄은 보던
// 디렉터리에서 연다. edc는 부른 셸의 디렉터리를 바꿀 수 없어서 edc를 새 셸로 바꾼다.
func (model duBrowser) shellCommand(rows []duBrowseRow) *exec.Cmd {
	dir, path := duNodePath(model.current), duNodePath(model.current)
	if model.cursor >= 0 && model.cursor < len(rows) {
		switch row := rows[model.cursor]; {
		case row.mount != nil:
			dir, path = row.mount.Path, row.mount.Path
		case row.node != nil && row.node.dir:
			dir, path = duNodePath(row.node), duNodePath(row.node)
		case row.node != nil:
			path = duNodePath(row.node)
		}
	}
	return shellCommandAt(dir, path)
}

// shellCommandAt은 dir에서 여는 $SHELL이다. 없으면 로그인 셸이다. EDC_PATH는 화면에서 고른 항목의 절대 경로다.
func shellCommandAt(dir, path string) *exec.Cmd {
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = loginShell("/etc/passwd", os.Getuid())
	}
	if absolute, err := filepath.Abs(path); err == nil {
		path = absolute
	}
	command := exec.Command(shell)
	command.Dir = dir
	command.Env = append(os.Environ(), "EDC_PATH="+path)
	return command
}

// execShell은 edc 프로세스를 command의 셸로 바꾼다. 하위 프로세스로 열면 exit가 edc 화면으로 돌아가 한 번 더 닫아야
// 한다. 바꾸면 exit가 edc를 실행한 셸로 바로 돌아간다. 성공하면 돌아오지 않고, 실패하면 이유를 쓰고 1을 돌려준다.
func execShell(command *exec.Cmd) int {
	err := command.Err
	if err == nil {
		err = os.Chdir(command.Dir)
	}
	if err == nil {
		err = syscall.Exec(command.Path, command.Args, command.Env)
	}
	fmt.Fprintln(os.Stderr, T("du.browse.shell_failed", err.Error()))
	return 1
}

// loginShell은 passwd에 적힌 uid의 로그인 셸이다. 항목이 없거나 로그인할 수 없는 셸이면 /bin/sh다. SHELL을 넘기지 않는
// 터미널(term-meshd 등)에서 /bin/sh를 열면 bash 전용으로 export한 PS1이 깨진다. macOS는 /etc/passwd에 사용자 계정이 없어 /bin/sh가 된다.
func loginShell(passwd string, uid int) string {
	entries, _ := readAuditPasswd(passwd)
	for _, entry := range entries {
		if entry.UID != uid {
			continue
		}
		if base := filepath.Base(entry.Shell); entry.Shell != "" && base != "nologin" && base != "false" {
			return entry.Shell
		}
		break
	}
	return "/bin/sh"
}

// refreshed는 다시 읽은 결과를 옮긴다. 보던 디렉터리가 빠졌으면 남아 있는 가장 가까운 조상으로 올라가고, 고른 줄은
// 다시 정렬된 뒤에도 같은 항목에 둔다.
func (model duBrowser) refreshed(result duRefreshResult) (tea.Model, tea.Cmd) {
	refresher := model.refresh
	if refresher == nil {
		return model, nil
	}
	var selected *duNode
	if rows := model.rows(); model.cursor >= 0 && model.cursor < len(rows) {
		selected = rows[model.cursor].node
	}
	// 나머지 파일 목록은 트리 밖의 사본이다. 그 디렉터리를 다시 읽었으면 목록도 다시 읽어 새로 올린 큰 파일과 겹치지 않게 한다.
	reread := false
	for _, rescan := range result.dirs {
		reread = reread || ((model.others != nil || model.othersPending) && rescan.node == model.current)
	}
	refresher.apply(&model.scan, result)
	for model.current.parent != nil && !duAttached(model.current) {
		model.current, selected, model.others, reread = model.current.parent, nil, nil, false
		model.othersPending = false
	}
	for index, row := range model.rows() {
		if selected != nil && row.node == selected {
			model.cursor = index
		}
	}
	model.keepCursor()
	var others tea.Cmd
	if reread {
		model.othersRead, model.othersPending = model.othersRead+1, true
		others = model.readOthers(model.othersRead)
	}
	if pending := refresher.pending; pending != nil {
		refresher.pending = nil
		if duAttached(pending) {
			return model, tea.Batch(others, refresher.rescan(pending))
		}
	}
	// 하드링크를 세던 디렉터리가 빠졌으면 남은 링크가 있는 디렉터리를 바로 다시 읽는다. 자동 갱신이 꺼져 있어도 합계가
	// 틀린 채 남지 않게 한다.
	if len(refresher.forced) > 0 {
		return model, tea.Batch(others, refresher.poll(model.scan.root))
	}
	if refresher.on {
		return model, tea.Batch(others, refresher.tick())
	}
	return model, others
}

// rows는 지금 디렉터리의 항목을 크기순으로 둔다. 큰 파일로 남기지 않은 파일은 한 줄로 합치고, 건너뛴 마운트는
// 크기를 모르므로 맨 뒤에 둔다.
func (model duBrowser) rows() []duBrowseRow {
	current := model.current
	if current == nil {
		return nil
	}
	if model.others != nil {
		rows := make([]duBrowseRow, 0, len(model.others))
		for _, file := range model.others {
			rows = append(rows, duBrowseRow{node: file, bytes: file.total})
		}
		return rows
	}
	rows := make([]duBrowseRow, 0, len(current.children)+1)
	for _, child := range current.children {
		rows = append(rows, duBrowseRow{node: child, bytes: child.total})
	}
	if files := current.entries - 1; files > 0 {
		rows = append(rows, duBrowseRow{bytes: current.bytes - current.own, files: files})
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].bytes != rows[j].bytes {
			return rows[i].bytes > rows[j].bytes
		}
		return rows[i].name() < rows[j].name()
	})
	path := duNodePath(current)
	for index := range model.scan.mounts {
		if filepath.Dir(model.scan.mounts[index].Path) == path {
			rows = append(rows, duBrowseRow{mount: &model.scan.mounts[index]})
		}
	}
	return rows
}

func (row duBrowseRow) name() string {
	switch {
	case row.node != nil:
		return row.node.name
	case row.mount != nil:
		return filepath.Base(row.mount.Path)
	}
	return ""
}

func duNodePath(node *duNode) string {
	if node.parent == nil {
		return node.name
	}
	return filepath.Join(duNodePath(node.parent), node.name)
}

// duBrowseCells는 한 줄의 칸이다. 평문과 색 화면이 같은 칸을 같은 폭으로 쓴다. notes는 이름 뒤에 두 칸씩 띄워 붙인다.
type duBrowseCells struct {
	size, share, name string
	notes             []duBrowseNote
	// secondary는 나머지 파일 줄과 마운트 줄이다. 색 화면에서 크기와 이름을 회색으로 둔다.
	secondary bool
}

type duBrowseNote struct{ text, color string }

func (model duBrowser) cells(row duBrowseRow) duBrowseCells {
	if row.mount != nil {
		cells := duBrowseCells{size: "-", name: row.name() + "/", secondary: true,
			notes: []duBrowseNote{{T("du.browse.mount", row.mount.FSType), richGray}}}
		if label := model.scan.labels[row.mount.Path]; label != "" {
			cells.notes = append(cells.notes, duBrowseNote{label, richGray})
		}
		return cells
	}
	share := 0
	if total := model.current.total; total > 0 {
		share = int(row.bytes * 100 / total)
	}
	cells := duBrowseCells{size: formatSizeShort(row.bytes), share: fmt.Sprintf("%d%%", share)}
	switch {
	case row.node == nil:
		cells.name, cells.secondary = T("du.browse.other", row.files), true
	case row.node.dir:
		cells.name = row.node.name + "/"
	default:
		cells.name = row.node.name
	}
	if row.node != nil && row.node.unreadable {
		cells.notes = append(cells.notes, duBrowseNote{T("du.browse.unreadable"), richYellow})
	}
	if row.node != nil && model.refresh != nil && model.refresh.count > 0 {
		node := row.node
		switch {
		case node.known && node.total > node.base:
			cells.notes = append(cells.notes, duBrowseNote{"+" + formatSizeShort(node.total-node.base), richYellow})
		case node.known && node.total < node.base:
			cells.notes = append(cells.notes, duBrowseNote{"-" + formatSizeShort(node.base-node.total), richGray})
		case !node.known && node.dir:
			cells.notes = append(cells.notes, duBrowseNote{T("du.browse.refresh_new"), richYellow})
		}
	}
	if row.node != nil {
		if label := model.scan.labels[duNodePath(row.node)]; label != "" {
			cells.notes = append(cells.notes, duBrowseNote{label, richGray})
		}
	}
	return cells
}

func (model duBrowser) rowText(row duBrowseRow) string {
	cells := model.cells(row)
	bar := strings.Repeat(" ", duBarWidth)
	if row.mount == nil {
		bar = duBar(row.bytes, model.current.total)
	}
	text := fmt.Sprintf("%9s  %s %4s  %s", cells.size, bar, cells.share, cells.name)
	for _, note := range cells.notes {
		text += "  " + note.text
	}
	return text
}

// richRowText는 색 화면의 한 줄이다. 막대는 이 디렉터리에서 가장 큰 항목에 맞춘 차분한 색이다. bars가 false면
// 막대 자리를 비운다. 항목이 하나뿐이면 막대가 늘 가득 차서 아무것도 알려 주지 않는다. 고른 줄은 selectedCell이
// 한 번에 칠하도록 글자만 돌려준다.
func (model duBrowser) richRowText(row duBrowseRow, largest uint64, bars, selected bool) string {
	paint, fill := model.paint, model.fill
	if selected {
		paint = func(text, _ string, _ bool) string { return text }
		fill = func(text, _ string) string { return text }
	}
	cells := model.cells(row)
	color := richSizeColor(int64(row.bytes))
	if cells.secondary {
		color = richGray
	}
	bar := strings.Repeat(" ", duBarWidth)
	if bars && row.mount == nil {
		bar = fill(richBar(float64(row.bytes), float64(largest), duBarWidth), color)
	}
	name := cells.name
	if cells.secondary {
		name = paint(name, richGray, false)
	}
	text := paint(fmt.Sprintf("%9s", cells.size), color, false) + "  " + bar + " " +
		paint(fmt.Sprintf("%4s", cells.share), richGray, false) + "  " + name
	for _, note := range cells.notes {
		text += "  " + paint(note.text, note.color, false)
	}
	return text
}

// paint는 lipgloss로 rich.go의 고정 색을 칠한다. 색 수는 Bubble Tea가 터미널에 맞춰 줄인다. color는 richRed 같은
// ANSI 번호이고, 빈 문자열이면 기본 색이다.
func (model duBrowser) paint(text, color string, bold bool) string {
	if !model.color || text == "" {
		return text
	}
	style := lipgloss.NewStyle().Bold(bold)
	if hex := richHex(color); hex != "" {
		style = style.Foreground(duScreenColor(hex))
	}
	return style.Render(text)
}

func (model duBrowser) fill(text, color string) string {
	if !model.color {
		return text
	}
	return lipgloss.NewStyle().Foreground(duScreenColor(richFillHex(color))).Render(text)
}

// duScreenColor는 truecolor가 아닌 터미널에서 rich256이 고른 256색 번호를 직접 넘긴다. Bubble Tea가 줄이게 두면
// chip 바탕 #262b33이 회색(236)이 아니라 남색(17)이 되어, 고른 줄이 파랗게 칠해졌다.
func duScreenColor(hex string) color.Color {
	var rgb richRGB
	if _, err := fmt.Sscanf(hex, "#%02x%02x%02x", &rgb.r, &rgb.g, &rgb.b); err != nil || richTruecolor() {
		return lipgloss.Color(hex)
	}
	return lipgloss.Color(strconv.Itoa(rich256(rgb)))
}

// selectedCell은 고른 줄을 chip 바탕과 굵은 글씨로 width칸까지 칠한다. 칸마다 칠한 글자를 다시 감싸면 안쪽 reset이
// 바탕을 지우므로 평문을 칠한다.
func (model duBrowser) selectedCell(text string, width int) string {
	if !model.color {
		return liveCell(text, width)
	}
	return lipgloss.NewStyle().Width(width).Bold(true).Background(duScreenColor(richChipHex())).
		Foreground(duScreenColor(richHex("97"))).Render(text)
}

// duBar는 지금 디렉터리의 합 가운데 이 항목의 몫이다. 색 없이도 길이로 읽힌다.
func duBar(bytes, total uint64) string {
	filled := 0
	if total > 0 {
		filled = int((bytes*duBarWidth + total/2) / total)
	}
	filled = min(filled, duBarWidth)
	return strings.Repeat("█", filled) + strings.Repeat("░", duBarWidth-filled)
}

// listRows는 항목 줄 수다. 제목, 키 안내, 고른 경로, 파일 시스템 줄이 네 줄이다.
func (model duBrowser) listRows() int { return model.height - 4 }

func (model *duBrowser) keepCursor() {
	count := len(model.rows())
	model.cursor = max(0, min(model.cursor, count-1))
	rows := max(1, model.listRows())
	if model.cursor < model.offset {
		model.offset = model.cursor
	}
	if model.cursor >= model.offset+rows {
		model.offset = model.cursor - rows + 1
	}
	model.offset = max(0, min(model.offset, max(0, count-rows)))
}

func (model duBrowser) View() tea.View {
	// --no-browse는 alt screen 없이 그리므로 종료할 때의 마지막 화면이 결과 위에 남는다. 스캔이 끝나면 비운다.
	if model.noBrowse && model.scanned {
		return tea.NewView("")
	}
	var lines []string
	if model.scanned && model.current != nil {
		lines = model.browseLines()
	} else {
		lines = model.progressLines()
	}
	for index, line := range lines {
		lines[index] = model.fit(line)
	}
	view := tea.NewView(strings.Join(lines, "\n"))
	view.AltScreen = !model.noBrowse
	return view
}

func (model duBrowser) fit(line string) string {
	if model.width <= 0 {
		return line
	}
	return ansi.Truncate(line, model.width, "…")
}

func (model duBrowser) progressLines() []string {
	elapsed := model.now().Sub(model.started).Round(liveElapsedPrecision)
	help := T("du.browse.stop_help")
	if model.stopping {
		help = T("du.browse.stopping")
	}
	reading := T("du.browse.reading", model.root, model.progress.Load(), elapsed, model.workers)
	if model.noBrowse {
		reading = liveSpinnerFrames[model.spinnerFrame] + " " + reading
		if !model.stopping {
			help = T("du.browse.cancel_help")
		}
	}
	return []string{reading, liveKeyHints(help, model.color)}
}

func (model duBrowser) browseLines() []string {
	help, on := T("du.browse.help"), false
	if model.refresh != nil {
		help, on = T("du.browse.help_refresh"), model.refresh.on
	}
	lines := []string{model.title(), liveKeyHints(help, model.color, liveHintItem{key: "a", on: on})}
	rows := model.rows()
	texts := make([]string, len(rows))
	width := 0
	var largest uint64
	sized := 0
	for index, row := range rows {
		texts[index] = model.rowText(row)
		width = max(width, liveWidth(texts[index]))
		if row.mount == nil {
			if row.bytes > largest {
				largest = row.bytes
			}
			sized++
		}
	}
	if model.width > 0 {
		width = min(width, model.width-2)
	}
	if len(rows) == 0 {
		lines = append(lines, liveIdleBar+" "+model.paint(T("du.browse.empty"), richGray, false))
	}
	end := min(len(rows), model.offset+max(1, model.listRows()))
	for index := model.offset; index < end; index++ {
		text := texts[index]
		selected := index == model.cursor
		if model.color {
			text = model.richRowText(rows[index], largest, sized > 1, selected)
		}
		if model.width > 0 {
			text = ansi.Truncate(text, model.width-2, "…")
		}
		if selected {
			lines = append(lines, liveSelectedBar+" "+model.selectedCell(text, width))
			continue
		}
		lines = append(lines, liveIdleBar+" "+text)
	}
	// 아래 두 줄은 항목 수와 상관없이 화면 맨 아래에 둔다.
	for len(lines) < 2+model.listRows() {
		lines = append(lines, "")
	}
	return append(lines, model.paint(model.selectedPath(rows), richGray, false), model.richFooter())
}

// title은 "edc du · 경로 · 크기 · 항목 수"다. 색 화면에서는 edc du를 굵은 자주, 경로를 굵게, 크기를 크기 색으로 칠한다.
// 나머지 파일을 열었으면 크기와 수는 그 파일들의 합이다.
func (model duBrowser) title() string {
	current := model.current
	key, total, count := "du.browse.title", current.total, current.count
	if model.others != nil {
		key, total, count = "du.browse.title_other", 0, int64(len(model.others))
		for _, file := range model.others {
			total += file.total
		}
	}
	if !model.color {
		return T(key, duNodePath(current), formatSizeShort(total), count, model.workers)
	}
	text := strings.Replace(T(key, "\x00", "\x01", count, model.workers), "edc du", "\x02", 1)
	gray := func(text string) string { return model.paint(text, richGray, false) }
	return duPhrase(text, gray, model.paint(duNodePath(current), "", true),
		model.paint(formatSizeShort(total), richSizeColor(int64(total)), true), model.paint("edc du", richMagenta, true))
}

func (model duBrowser) selectedPath(rows []duBrowseRow) string {
	if model.cursor < 0 || model.cursor >= len(rows) {
		return duNodePath(model.current)
	}
	switch row := rows[model.cursor]; {
	case row.node != nil:
		return duNodePath(row.node)
	case row.mount != nil:
		return row.mount.Path
	}
	return duNodePath(model.current)
}

// footer는 2단계의 파일 시스템 줄을 한 줄로 줄인 것이다. 일부만 셌으면 함께 알린다.
func (model duBrowser) footer() string {
	var texts []string
	for _, part := range model.footerParts() {
		texts = append(texts, part.text)
	}
	return strings.Join(texts, " · ")
}

// footerParts의 색은 색 화면에서만 쓴다. 다시 확인해야 하는 상태(일부만 셈, 읽지 못함)는 노랑, 나머지는 회색이다.
func (model duBrowser) footerParts() []duBrowseNote {
	var parts []duBrowseNote
	if filesystem := model.scan.filesystem; filesystem.Mount != "" {
		parts = append(parts, duBrowseNote{T("du.browse.fs", duMountLabel(filesystem), filesystem.FSType, formatSizeShort(filesystem.UsedBytes), formatSizeShort(filesystem.SizeBytes)), richGray})
	}
	if deleted := model.scan.deleted; deleted.Files > 0 {
		size := formatSizeShort(deleted.Bytes)
		if deleted.Partial {
			size = "≥" + size
		}
		parts = append(parts, duBrowseNote{T("du.browse.deleted", size), richGray})
	}
	if model.othersErr != "" {
		parts = append(parts, duBrowseNote{model.othersErr, richYellow})
	}
	if model.scan.partial {
		parts = append(parts, duBrowseNote{T("du.browse.partial"), richYellow})
	}
	if model.scan.unreadableCount > 0 {
		parts = append(parts, duBrowseNote{T("du.browse.unreadable_count", model.scan.unreadableCount), richYellow})
	}
	if refresher := model.refresh; refresher != nil {
		parts = append(parts, model.refreshNote(refresher))
		if root := model.scan.root; root.total != root.base {
			change := "+" + formatSizeShort(root.total-root.base)
			if root.total < root.base {
				change = "-" + formatSizeShort(root.base-root.total)
			}
			parts = append(parts, duBrowseNote{T("du.browse.refresh_delta", change, refresher.started.Format("15:04")), richYellow})
		}
	}
	return parts
}

func (model duBrowser) refreshNote(refresher *duRefresher) duBrowseNote {
	switch {
	case refresher.running:
		return duBrowseNote{T("du.browse.refreshing"), richGray}
	case refresher.on:
		return duBrowseNote{T("du.browse.refresh_on", refresher.interval.Round(time.Second)), richGray}
	case refresher.reason != "":
		return duBrowseNote{T("du.browse.refresh_off_reason", refresher.reason), richGray}
	}
	return duBrowseNote{T("du.browse.refresh_off"), richGray}
}

func (model duBrowser) richFooter() string {
	if !model.color {
		return model.footer()
	}
	var texts []string
	for _, part := range model.footerParts() {
		texts = append(texts, model.paint(part.text, part.color, false))
	}
	return strings.Join(texts, model.paint(" · ", richGray, false))
}
