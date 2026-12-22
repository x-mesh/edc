package edc

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
)

// searchTextWidth는 구역을 섞어 보일 때 글자 구역의 줄 하나에 쓰는 최대 글자 수다.
const searchTextWidth = 200

type searchNameMatch struct {
	Path string `json:"path"`
	Type string `json:"type"`
}

type searchTextMatch struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Text string `json:"text"`
}

// grepSemanticInstalled는 모델과 runtime이 설치돼 있는지 본다. 시험이 바꿔 끼운다.
var grepSemanticInstalled = func() bool {
	dir, err := grepModelDir()
	return err == nil && grepModelCheck(dir) == nil
}

// searchLineCap은 줄을 limit개까지만 두고 나머지는 센다. limit가 0이면 모두 둔다.
type searchLineCap struct {
	limit   int
	lines   []string
	total   int
	partial []byte
}

func (limiter *searchLineCap) Write(data []byte) (int, error) {
	written := len(data)
	for {
		index := bytes.IndexByte(data, '\n')
		if index < 0 {
			limiter.partial = append(limiter.partial, data...)
			return written, nil
		}
		limiter.total++
		if limiter.limit == 0 || len(limiter.lines) < limiter.limit {
			limiter.lines = append(limiter.lines, string(append(limiter.partial, data[:index]...)))
		}
		limiter.partial, data = limiter.partial[:0], data[index+1:]
	}
}

// matches는 NUL로 나눈 줄을 경로, 줄 번호, 내용으로 푼다.
func (limiter *searchLineCap) matches() []searchTextMatch {
	matches := make([]searchTextMatch, 0, len(limiter.lines))
	for _, line := range limiter.lines {
		fields := strings.SplitN(line, "\x00", 3)
		if len(fields) != 3 {
			continue
		}
		number, _ := strconv.Atoi(fields[1])
		matches = append(matches, searchTextMatch{Path: fields[0], Line: number, Text: fields[2]})
	}
	return matches
}

// searchTextOptions는 edc grep --code와 같은 해석으로 글자 구역의 옵션을 만든다. 두 명령의 결과가 어긋나지 않게 parser를 같이 쓴다.
func searchTextOptions(options searchOptions) (grepOptions, error) {
	args := []string{"--code"}
	for flag, on := range map[string]bool{"-E": options.regex, "-i": options.ignoreCase, "--hidden": options.hidden, "--no-ignore": options.noIgnore} {
		if on {
			args = append(args, flag)
		}
	}
	parsed, _, err := parseGrepOptionsForInput(append(args, "--", options.query), io.Discard, time.Now(), false)
	return parsed, err
}

// searchMeaningShown은 구역을 섞어 보이고 -m을 주지 않았을 때 뜻 구역에 보이는 결과 수다. 결과 하나가 여러 줄이라
// 다른 구역만큼 보이면 글자 구역의 정확한 일치가 화면 밖으로 밀린다.
const searchMeaningShown = 5

// runSearchSections는 edc search의 본체다. 구역을 고르지 않으면 이름, 글자, 뜻을 모두 찾아 구역마다 limit개까지 보인다.
// 구역 하나만 고르면 그 구역의 형식 그대로 쓰고, -m을 줬을 때만 자른다. 종료 코드는 찾으면 0, 없으면 1, 오류면 2다.
// 직접 고른 뜻 구역이 한도에서 멈추면 2다. 고르지 않았을 때는 이름과 글자 결과가 온전하므로 알리기만 한다.
func runSearchSections(options searchOptions, input io.Reader, terminal bool, stdout, stderr io.Writer) int {
	all := !options.name && !options.text && !options.meaning
	wantName, wantText, wantMeaning := all || options.name, all || options.text, all || options.meaning
	sections := 0
	for _, on := range []bool{wantName, wantText, wantMeaning} {
		if on {
			sections++
		}
	}
	single := sections == 1
	outTerminal, color, errTerminal := false, false, false
	if file, ok := stdout.(*os.File); ok {
		outTerminal, color = isTerminal(file), richEnabled(file)
	}
	if file, ok := stderr.(*os.File); ok {
		errTerminal = isTerminal(file)
	}
	// 구역 하나만 고르고 -m을 주지 않았으면 자르지 않는다.
	limit := options.limit
	if single && !options.limitSet {
		limit = 0
	}
	failed, found, partial := false, false, false

	var names findCollected
	nameOptions := findOptions{
		common: configuredCommon(findDefaultTimeout), workers: findDefaultWorkers, pattern: options.query, paths: options.paths,
		explicit: true, noIgnore: options.noIgnore,
	}
	if wantName {
		var err error
		if names, err = findCollect(nameOptions, findEnv{stderr: stderr, sources: hostFindSources(), now: time.Now}); err != nil {
			fmt.Fprintln(stderr, T("find.error.regex", err.Error()))
			return 2
		}
		for _, problem := range names.report.Problems {
			fmt.Fprintln(stderr, T("grep.failed", problem))
		}
		failed = failed || len(names.report.Problems) > 0
		found = found || len(names.matches) > 0
		partial = partial || names.report.Partial || names.limited || names.report.UnreadableCount > 0
	}
	shownNames := names.matches
	if limit > 0 && len(shownNames) > limit {
		shownNames = shownNames[:limit]
	}

	var scan grepCodeScan
	text := &searchLineCap{limit: limit}
	if wantText {
		textOptions, err := searchTextOptions(options)
		if err != nil {
			fmt.Fprintln(stderr, T("grep.failed", err))
			return 2
		}
		var ok, textFailed bool
		if single && limit == 0 && !options.json {
			// 글자 구역만 자르지 않고 쓸 때는 edc grep --code처럼 찾는 대로 흘려 쓴다.
			ok, textFailed, scan = grepCodeSearch(textOptions, options.paths, stdout, color, false, stderr)
		} else {
			ok, textFailed, scan = grepCodeSearch(textOptions, options.paths, text, false, true, stderr)
		}
		failed, found = failed || textFailed, found || ok
	}

	writer := bufio.NewWriterSize(stdout, 64<<10)
	mixed := !single && !options.json
	if mixed {
		if len(shownNames) > 0 {
			fmt.Fprintln(writer, searchHeading(T("grep.search.names"), len(shownNames), len(names.matches), color))
			for _, match := range shownNames {
				if outTerminal {
					fmt.Fprintln(writer, "  "+findHighlight(match.entry.path, names.matcher, color))
				} else {
					fmt.Fprintln(writer, "  "+match.entry.path)
				}
			}
		}
		if matches := text.matches(); len(matches) > 0 {
			fmt.Fprintln(writer, searchHeading(T("grep.search.text"), len(matches), text.total, color))
			for _, match := range matches {
				line := strings.TrimSpace(viewSanitize(match.Text))
				if runes := []rune(line); len(runes) > searchTextWidth {
					line = string(runes[:searchTextWidth]) + "…"
				}
				fmt.Fprintf(writer, "  %s:%d: %s\n", viewSanitize(match.Path), match.Line, line)
			}
		}
		// 모델이 있으면 뜻 구역은 첫 검색에서 디렉터리를 임베딩한다. 이름과 글자 결과는 그 전에 보인다.
		if err := writer.Flush(); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
	}

	meaning := searchMeaningResult{complete: true, method: "none"}
	if wantMeaning {
		// --meaning과 --yes는 모델을 쓰겠다는 뜻이다. 그 밖에는 모델이 없으면 묻지 않고 키워드 순위로 찾는다.
		keyword := !options.meaning && !options.yes && !grepSemanticInstalled()
		meaningOptions := options
		if mixed && !options.limitSet {
			meaningOptions.limit = min(options.limit, searchMeaningShown)
		}
		meaning = searchMeaning(meaningOptions, keyword, input, terminal, stderr)
		if meaning.code != 0 {
			return meaning.code
		}
		found = found || len(meaning.results) > 0
		// 한도에서 멈춘 것은 직접 고른 뜻 구역에서만 실패다. 다른 오류는 언제나 실패다.
		failed = failed || meaning.failed || options.meaning && !meaning.complete
		partial = partial || !meaning.complete
	}

	switch {
	case options.json:
		output := grepSearchOutput{SchemaVersion: 1, Method: meaning.method, Query: options.query, Scopes: meaning.scopes, Complete: !failed && !partial, SkippedFiles: meaning.skipped, Results: meaning.results}
		if output.Scopes == nil {
			output.Scopes = append([]string(nil), options.paths...)
		}
		if output.Results == nil {
			output.Results = []grepAskResult{}
		}
		if wantMeaning {
			output.MeaningComplete = &meaning.complete
		}
		if wantName {
			total := len(names.matches)
			list := make([]searchNameMatch, 0, len(shownNames))
			for _, match := range shownNames {
				list = append(list, searchNameMatch{Path: sanitizeSearchText(match.entry.path), Type: findKindName(match.entry.kind)})
			}
			output.Names, output.NamesTotal = &list, &total
		}
		if wantText {
			total := text.total
			list := text.matches()
			for i := range list {
				list[i].Path, list[i].Text = sanitizeSearchText(list[i].Path), sanitizeSearchSnippet(list[i].Text)
			}
			output.Text, output.TextTotal = &list, &total
		}
		if err := json.NewEncoder(writer).Encode(output); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
	case single && wantName:
		for _, match := range shownNames {
			if outTerminal {
				writer.WriteString(findHighlight(match.entry.path, names.matcher, color))
			} else {
				writer.WriteString(match.entry.path)
			}
			writer.WriteByte('\n')
		}
		searchWriteCut(stderr, len(shownNames), len(names.matches))
	case single && wantText:
		for _, match := range text.matches() {
			if outTerminal {
				fmt.Fprintf(writer, "%s:%d:%s\n", viewSanitize(match.Path), match.Line, viewSanitize(match.Text))
			} else {
				fmt.Fprintf(writer, "%s:%d:%s\n", match.Path, match.Line, match.Text)
			}
		}
		if limit > 0 {
			searchWriteCut(stderr, len(text.lines), text.total)
		}
	case single:
		if err := searchWriteMeaning(writer, meaning.results, ""); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
	case len(meaning.results) > 0:
		title := T("grep.search.meaning")
		if meaning.method == "keyword" {
			title = T("grep.search.meaning_keyword")
		}
		fmt.Fprintln(writer, searchHeading(title, len(meaning.results), len(meaning.results), color))
		if err := searchWriteMeaning(writer, meaning.results, "  "); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
	}
	if err := writer.Flush(); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	// JSON은 method가 같은 사실을 전한다.
	if meaning.method == "keyword" && !options.json {
		fmt.Fprintln(stderr, T("grep.search.note.keyword"))
	}
	// 제외 규칙이 뺀 항목은 터미널에서 늘 알리고, 그 밖에서는 결과가 없을 때만 알린다.
	if show := errTerminal || !found; wantText {
		grepWriteScanNote(stderr, scan, show)
	} else if show && names.report.Ignored > 0 {
		fmt.Fprintln(stderr, T("find.note.ignored", names.report.Ignored))
	}
	// 이름 구역이 끝까지 읽지 못한 사실은 edc find와 같은 줄로 알린다. 제외 규칙은 위에서 알렸다.
	if wantName {
		report := names.report
		report.Ignored = 0
		findWriteNotes(stderr, nameOptions, report, findNoteCounts{matches: len(names.matches), seen: names.seen, limited: names.limited, truncated: names.truncated}, false)
	}
	switch {
	case failed:
		return 2
	case found:
		return 0
	}
	return 1
}

// searchHeading은 구역 제목이다. 자른 구역은 보인 수와 전체 수를 함께 적는다.
func searchHeading(title string, shown, total int, color bool) string {
	count := strconv.Itoa(total)
	if shown < total {
		count = T("grep.search.cut", shown, total)
	}
	heading := title + " · " + count
	if color {
		return richPaint(heading, richCyan, true)
	}
	return heading
}

// searchWriteCut은 구역 하나만 쓸 때 -m으로 자른 수를 stderr에 알린다.
func searchWriteCut(stderr io.Writer, shown, total int) {
	if shown < total {
		fmt.Fprintln(stderr, T("grep.search.note.cut", shown, total))
	}
}
