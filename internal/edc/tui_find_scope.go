package edc

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// findScope는 선택 화면이 찾는 대상이다. 이름은 순회한 후보를 거르고, 내용과 뜻은 질의마다 새로 찾는다.
type findScope int

const (
	findScopeName findScope = iota
	findScopeText
	findScopeMeaning
	findScopeCount
)

const (
	// findScopeTop은 내용 범위가 화면에 들고 있는 결과 수다.
	findScopeTop = 500
	// findScopeMeaningTop은 뜻 범위의 결과 수다. edc search -m의 상한과 같다.
	findScopeMeaningTop = 100
	// findScopeMinQuery보다 짧은 질의는 찾지 않는다. 한 글자는 거의 모든 줄이 맞는다.
	findScopeMinQuery = 2
	// 글자를 칠 때마다 찾으면 큰 디렉터리에서 검색이 밀린다. 입력이 멈춘 뒤에 찾는다. 뜻 범위는 질의를 임베딩하므로 더 기다린다.
	findScopeTextDelay    = 150 * time.Millisecond
	findScopeMeaningDelay = 400 * time.Millisecond
	// findScopeTimeout은 내용 검색 한 번의 시간 한도다. 홈 디렉터리처럼 큰 곳에서 화면이 끝없이 기다리지 않게 한다.
	findScopeTimeout = 5 * time.Second
	// findScopePreviewLead는 미리보기에서 맞은 줄 위에 보이는 줄 수다.
	findScopePreviewLead = 3
	// findScopePreviewBytes는 맞은 줄을 찾느라 읽는 파일 앞부분의 상한이다. 그 뒤의 일치는 미리보기 대신 그 사실을 알린다.
	findScopePreviewBytes = 256 << 20
	// findScopePreviewLine은 미리보기 한 줄에서 드는 바이트 수다. 화면 너비보다 넉넉하다.
	findScopePreviewLine = 4 << 10
)

type findScopeHit struct {
	path      string
	line, end int
	text      string
}

type findScopeResult struct {
	hits  []findScopeHit
	total int
	note  string
	// partial은 시간이나 결과 수 한도에서 멈췄다는 뜻이다.
	partial bool
}

type findScopeMsg struct {
	generation int
	result     findScopeResult
}

type findScopeTickMsg struct{ generation int }

// findScopeRequest는 검색 한 번의 입력이다.
type findScopeRequest struct {
	scope    findScope
	query    string
	paths    []string
	noIgnore bool
	regex    bool
	// hidden과 ignoreCase는 edc search --hidden, -i로 연 화면이 켠다.
	hidden, ignoreCase bool
	// stop은 검색을 멈출 때 true다. 시간 한도가 지났거나 더 새 검색이 기다린다.
	stop func() bool
}

func (model findModel) scoped() bool { return model.scope != findScopeName }

// tabs는 범위 탭을 보이는지다. stdin 후보는 찾을 파일이 없으므로 이름 범위만 있다.
func (model findModel) tabs() bool { return model.config.scopes && !model.config.stdinMode }

// count는 지금 범위의 결과 줄 수다.
func (model findModel) count() int {
	if model.scoped() {
		return len(model.hits)
	}
	return len(model.top)
}

// selection은 고른 줄의 경로다. 내용과 뜻 범위에서는 줄 번호도 돌려준다.
func (model findModel) selection() (path string, kind findKind, line int, ok bool) {
	if model.scoped() {
		if model.cursor < 0 || model.cursor >= len(model.hits) {
			return "", 0, 0, false
		}
		hit := model.hits[model.cursor]
		return hit.path, findKindFile, hit.line, true
	}
	index, ok := model.selected()
	if !ok {
		return "", 0, 0, false
	}
	return model.paths[index], model.kinds[index], 0, true
}

// choice는 Enter로 고른 값이다. edc search의 화면만 내용과 뜻 범위에서 경로:줄을 쓴다. edc find는 어느 범위에서나 경로만 쓴다.
func (model findModel) choice() (string, bool) {
	path, _, line, ok := model.selection()
	if ok && line > 0 && model.config.lineChoice {
		return fmt.Sprintf("%s:%d", path, line), true
	}
	return path, ok
}

// switchScope는 범위를 옮긴다. 질의는 범위가 함께 쓴다.
func (model findModel) switchScope(delta int) (tea.Model, tea.Cmd) {
	if !model.tabs() {
		return model, nil
	}
	model.scope = findScope((int(model.scope) + delta + int(findScopeCount)) % int(findScopeCount))
	model.cursor, model.offset = 0, 0
	model.previewPath, model.preview = "", findPreview{}
	if !model.scoped() {
		if model.nameQuery != model.query {
			return model.setNameQuery(model.query)
		}
		model.clamp()
		return model, nil
	}
	return model.kickScope()
}

// setScopeQuery는 내용과 뜻 범위의 질의를 바꾼다. 입력이 멈춘 뒤에 찾는다.
func (model findModel) setScopeQuery(query string) (tea.Model, tea.Cmd) {
	model.query, model.problem = query, ""
	model.cursor, model.offset = 0, 0
	model.scopeGeneration++
	model.cancelScope()
	if len([]rune(strings.TrimSpace(query))) < findScopeMinQuery {
		model.hits, model.hitsTotal, model.hitsPartial, model.scopeNote = nil, 0, false, ""
		model.hitsQuery, model.hitsScope = query, model.scope
		return model, nil
	}
	delay := findScopeTextDelay
	if model.scope == findScopeMeaning {
		delay = findScopeMeaningDelay
	}
	generation := model.scopeGeneration
	return model, tea.Tick(delay, func(time.Time) tea.Msg { return findScopeTickMsg{generation: generation} })
}

// kickScope는 기다리지 않고 지금 질의를 찾는다. 범위나 제외 규칙을 바꿨을 때 쓴다.
func (model findModel) kickScope() (tea.Model, tea.Cmd) {
	model.scopeGeneration++
	model.cancelScope()
	model.hits, model.hitsTotal, model.hitsPartial, model.scopeNote = nil, 0, false, ""
	if len([]rune(strings.TrimSpace(model.query))) < findScopeMinQuery {
		model.hitsQuery, model.hitsScope = model.query, model.scope
		return model, nil
	}
	return model.startScope()
}

// startScope는 검색을 시작한다. 한 번에 하나만 돌린다. 도는 중이면 끝난 뒤에 다시 찾는다.
func (model findModel) startScope() (tea.Model, tea.Cmd) {
	if model.config.scopeSearch == nil {
		return model, nil
	}
	if model.scopeRunning {
		model.scopeStale = true
		return model, nil
	}
	model.scopeRunning, model.scopeStale = true, false
	generation, search := model.scopeGeneration, model.config.scopeSearch
	cancel, deadline := new(atomic.Bool), model.config.now().Add(findScopeTimeout)
	model.scopeCancel = cancel
	now := model.config.now
	// 뜻 검색에는 시간 한도를 두지 않는다. 첫 검색은 디렉터리를 임베딩하느라 한도보다 오래 걸린다.
	timed := model.scope == findScopeText
	request := findScopeRequest{
		scope: model.scope, query: model.query, paths: model.options.paths, noIgnore: model.options.noIgnore, regex: model.options.regex,
		hidden: model.config.scopeHidden, ignoreCase: model.config.scopeIgnoreCase,
		stop: func() bool { return cancel.Load() || timed && now().After(deadline) },
	}
	return model, func() tea.Msg { return findScopeMsg{generation: generation, result: search(request)} }
}

// cancelScope는 도는 검색을 멈추게 한다. 그 결과는 세대가 달라 어차피 버린다.
func (model *findModel) cancelScope() {
	if model.scopeRunning && model.scopeCancel != nil {
		model.scopeCancel.Store(true)
	}
}

// scopeFresh는 지금 보이는 결과가 지금 질의와 범위의 것인지다.
func (model findModel) scopeFresh() bool {
	return !model.scopeRunning && model.hitsQuery == model.query && model.hitsScope == model.scope
}

// scopeWaiting은 내용이나 뜻 범위에서 보이는 줄이 앞 질의의 결과라는 뜻이다. 그 줄을 여는 키는 새 결과가 올 때까지 받지 않는다.
func (model findModel) scopeWaiting() bool { return model.scoped() && !model.scopeFresh() }

func (model findModel) scopeTick(value findScopeTickMsg) (tea.Model, tea.Cmd) {
	if value.generation != model.scopeGeneration || !model.scoped() {
		return model, nil
	}
	return model.startScope()
}

func (model findModel) scopeDone(value findScopeMsg) (tea.Model, tea.Cmd) {
	model.scopeRunning = false
	if value.generation == model.scopeGeneration && model.scoped() {
		model.hits, model.hitsTotal, model.hitsPartial, model.scopeNote = value.result.hits, value.result.total, value.result.partial, value.result.note
		model.hitsQuery, model.hitsScope = model.query, model.scope
		model.clamp()
		if model.accept {
			model.accept = false
			if chosen, ok := model.choice(); ok {
				model.chosen = chosen
				return model, tea.Quit
			}
		}
		return model, nil
	}
	// 도는 동안 질의나 범위가 바뀌었다. 기다리던 검색이 있으면 지금 질의로 다시 찾는다.
	if model.scopeStale && model.scoped() && len([]rune(strings.TrimSpace(model.query))) >= findScopeMinQuery {
		return model.startScope()
	}
	model.scopeStale = false
	return model, nil
}

// scopeLine은 범위 탭 줄이다. 지금 범위는 선택 행과 같은 바탕으로 칠하고, 색이 없으면 대괄호로 구분한다.
func (model findModel) scopeLine() string {
	var builder strings.Builder
	for scope, key := range []string{"find.picker.scope_name", "find.picker.scope_text", "find.picker.scope_meaning"} {
		name := T(key)
		switch {
		case findScope(scope) != model.scope:
			builder.WriteString(model.paint(" "+name+" ", richGray, false))
		case model.config.color:
			builder.WriteString(topBannerStyle() + " " + name + " \033[0m")
		default:
			builder.WriteString("[" + name + "]")
		}
		builder.WriteByte(' ')
	}
	return ansi.Truncate(builder.String(), model.width, "…")
}

// scopeRow는 내용과 뜻 범위의 결과 한 줄이다. 위치가 길면 앞을 줄여 파일 이름과 줄 번호를 남긴다.
func (model findModel) scopeRow(hit findScopeHit, selected bool, width int) string {
	marker := "  "
	if selected {
		marker = model.paint(liveSelectedBar, richCyan, true) + " "
	}
	location := fmt.Sprintf("%s:%d", viewSanitize(hit.path), hit.line)
	if hit.end > hit.line {
		location += fmt.Sprintf("-%d", hit.end)
	}
	room := max(1, width-2)
	if limit := max(12, room/2); ansi.StringWidth(location) > limit {
		runes := []rune(location)
		for len(runes) > 1 && ansi.StringWidth(string(runes))+1 > limit {
			runes = runes[1:]
		}
		location = "…" + string(runes)
	}
	text := strings.TrimSpace(viewSanitize(hit.text))
	rest := room - ansi.StringWidth(location) - 2
	if rest <= 0 {
		return marker + model.paint(ansi.Truncate(location, room, "…"), richCyan, false)
	}
	return marker + model.paint(location, richCyan, false) + "  " + ansi.Truncate(text, rest, "…")
}

// loadFindPreviewAt은 맞은 줄 둘레를 줄 번호와 함께 읽는다. 파일 앞부분만 읽는 미리보기로는 뒤쪽의 일치를 볼 수 없다.
func loadFindPreviewAt(path string, line, end int, now time.Time) findPreview {
	preview := findPreview{path: path}
	info, err := os.Lstat(path)
	if err != nil {
		preview.note = T("find.preview.error", findPreviewError(err))
		return preview
	}
	preview.header = fmt.Sprintf("%s  %s  %s", info.Mode().String(), findPreviewSize(info), findAge(now.Sub(info.ModTime())))
	if !info.Mode().IsRegular() {
		preview.note = T("find.preview.special", findPreviewKind(info.Mode()))
		return preview
	}
	file, err := findPreviewOpen(path, false)
	if err != nil {
		preview.note = T("find.preview.error", findPreviewError(err))
		return preview
	}
	defer file.Close()
	first := max(1, line-findScopePreviewLead)
	last := max(end, line) + findPreviewEntries
	limited := &io.LimitedReader{R: file, N: findScopePreviewBytes}
	reader := bufio.NewReaderSize(limited, 64<<10)
	for number := 1; number <= last; number++ {
		// 앞 줄은 읽어서 버린다. 보일 줄도 findScopePreviewLine바이트까지만 든다. 줄바꿈 없는 큰 파일을 통째로 메모리에 올리지 않는다.
		keep := 0
		if number >= first {
			keep = findScopePreviewLine
		}
		text, ok := findReadLine(reader, keep)
		if !ok {
			break
		}
		if number < first {
			continue
		}
		if strings.IndexByte(text, 0) >= 0 {
			preview.lines, preview.note = nil, T("find.preview.binary", formatSizeShort(uint64(max(0, int(info.Size())))))
			return preview
		}
		if number == line {
			preview.hitFrom = len(preview.lines)
		}
		if number <= max(end, line) {
			preview.hitTo = len(preview.lines) + 1
		}
		preview.lines = append(preview.lines, fmt.Sprintf("%5d  %s", number, viewSanitize(strings.TrimRight(text, "\r\n"))))
	}
	if len(preview.lines) == 0 && limited.N <= 0 {
		// 맞은 줄이 읽기 한도 뒤에 있다. 빈 파일로 보이면 안 된다.
		preview.note = T("find.preview.past", formatSizeShort(findScopePreviewBytes))
		return preview
	}
	if len(preview.lines) == 0 {
		preview.note = T("find.preview.empty")
	}
	return preview
}

// findReadLine은 한 줄을 읽고 앞 keep바이트만 돌려준다. 나머지는 버린다. 더 읽을 것이 없으면 ok가 false다.
func findReadLine(reader *bufio.Reader, keep int) (string, bool) {
	var line []byte
	read := false
	for {
		part, err := reader.ReadSlice('\n')
		read = read || len(part) > 0
		if room := keep - len(line); room > 0 {
			line = append(line, part[:min(room, len(part))]...)
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		return string(line), read
	}
}

// findScopeLines는 내용 검색의 출력을 받는다. 화면에 들 만큼 차면 full을 켜서 검색을 멈추게 한다.
type findScopeLines struct {
	cap  searchLineCap
	full atomic.Bool
}

func (lines *findScopeLines) Write(data []byte) (int, error) {
	written, err := lines.cap.Write(data)
	if lines.cap.total >= lines.cap.limit {
		lines.full.Store(true)
	}
	return written, err
}

// findScopeSearchHost는 실제 파일에서 찾는다. 내용은 edc grep --code, 뜻은 edc search --meaning과 같은 엔진이다.
func findScopeSearchHost(request findScopeRequest) findScopeResult {
	paths := request.paths
	if len(paths) == 0 {
		paths = []string{"."}
	}
	if request.scope == findScopeText {
		// 소문자만 친 질의는 대소문자를 가리지 않는다. 화면에서 글자를 치며 찾을 때 대문자를 맞춰 치게 하지 않으려는 것이다.
		// 제외 규칙을 끄면 숨김 파일도 찾는다. 이름 범위가 보이는 파일을 내용 범위가 찾지 못하면 안 된다.
		options, err := searchTextOptions(searchOptions{
			query: request.query, regex: request.regex, ignoreCase: request.ignoreCase || request.query == strings.ToLower(request.query),
			noIgnore: request.noIgnore, hidden: request.hidden || request.noIgnore,
		})
		if err != nil {
			return findScopeResult{note: err.Error()}
		}
		// 화면에 들 만큼 찾았거나 시간 한도가 지나면 남은 파일을 건너뛴다.
		lines := &findScopeLines{cap: searchLineCap{limit: findScopeTop}}
		options.stop = func() bool { return lines.full.Load() || request.stop != nil && request.stop() }
		grepCodeSearch(options, paths, lines, false, true, io.Discard)
		result := findScopeResult{total: lines.cap.total, partial: options.stop()}
		if result.partial && !lines.full.Load() {
			result.note = T("find.picker.scope_partial")
		}
		for _, match := range lines.cap.matches() {
			result.hits = append(result.hits, findScopeHit{path: match.Path, line: match.Line, end: match.Line, text: match.Text})
		}
		return result
	}
	if len(grepAskTokens(request.query)) > 32 {
		return findScopeResult{note: T("grep.ask.query_limit")}
	}
	// 화면은 모델을 내려받지 않는다. 설치되어 있을 때만 모델을 쓰고, 없으면 키워드 순위로 찾는다.
	keyword := !grepSemanticInstalled()
	outcome := searchMeaning(searchOptions{query: request.query, paths: paths, limit: findScopeMeaningTop, stop: request.stop}, keyword, nil, false, io.Discard)
	result := findScopeResult{total: len(outcome.results)}
	var notes []string
	if keyword {
		notes = append(notes, T("find.picker.scope_keyword"))
	}
	if outcome.code != 0 || outcome.failed {
		notes = append(notes, T("find.picker.scope_failed"))
	} else if !outcome.complete {
		notes = append(notes, T("grep.ask.budget"))
	}
	result.note = strings.Join(notes, " · ")
	for _, found := range outcome.results {
		text := ""
		for _, candidate := range strings.Split(found.Snippet, "\n") {
			if strings.TrimSpace(candidate) != "" {
				text = candidate
				break
			}
		}
		result.hits = append(result.hits, findScopeHit{path: found.Path, line: found.Start, end: found.End, text: text})
	}
	return result
}
