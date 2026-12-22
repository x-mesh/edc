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

// searchNames는 이름 구역이다. 후보와 규칙은 edc find와 같다.
func searchNames(options searchOptions, stderr io.Writer) (findCollected, error) {
	find := findOptions{
		common: configuredCommon(findDefaultTimeout), workers: findDefaultWorkers, pattern: options.query, paths: options.paths,
		explicit: true, noIgnore: options.noIgnore,
	}
	return findCollect(find, findEnv{stderr: stderr, sources: hostFindSources(), now: time.Now})
}

// runSearchSections는 edc search의 본체다. 구역을 고르지 않으면 이름, 글자, 뜻을 모두 찾아 구역마다 limit개까지 보인다.
// 구역 하나만 고르면 그 구역의 형식 그대로 쓰고, -m을 줬을 때만 자른다. 종료 코드는 찾으면 0, 없으면 1, 오류나 불완전하면 2다.
func runSearchSections(options searchOptions, input io.Reader, terminal bool, stdout, stderr io.Writer) int {
	all := !options.name && !options.text && !options.meaning
	wantName, wantText := all || options.name, all || options.text
	wantMeaning := all || options.meaning
	sections := 0
	for _, on := range []bool{wantName, wantText, wantMeaning} {
		if on {
			sections++
		}
	}
	single := sections == 1 && !all
	outTerminal, color, errTerminal := false, false, false
	if file, ok := stdout.(*os.File); ok {
		outTerminal, color = isTerminal(file), richEnabled(file)
	}
	if file, ok := stderr.(*os.File); ok {
		errTerminal = isTerminal(file)
	}
	// 구역 하나만 고르고 -m을 주지 않았으면 자르지 않는다.
	limit := options.limit
	if single && !options.limitSet && !options.json {
		limit = 0
	}
	failed, found := false, false

	var names findCollected
	if wantName {
		var err error
		if names, err = searchNames(options, stderr); err != nil {
			fmt.Fprintln(stderr, T("find.error.regex", err.Error()))
			return 2
		}
		for _, problem := range names.report.Problems {
			fmt.Fprintln(stderr, T("grep.failed", problem))
		}
		failed = failed || len(names.report.Problems) > 0
		found = found || len(names.matches) > 0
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
		if single && limit == 0 {
			// 글자 구역만 자르지 않고 쓸 때는 edc grep --code처럼 찾는 대로 흘려 쓴다.
			ok, textFailed, scan = grepCodeSearch(textOptions, options.paths, stdout, color, false, stderr)
		} else {
			ok, textFailed, scan = grepCodeSearch(textOptions, options.paths, text, false, true, stderr)
		}
		failed, found = failed || textFailed, found || ok
	}

	meaning := searchMeaningResult{complete: true, method: "none"}
	if wantMeaning {
		keyword := !options.meaning && !grepSemanticInstalled()
		meaning = searchMeaning(options, keyword, input, terminal, stderr)
		if meaning.code != 0 {
			return meaning.code
		}
		failed, found = failed || !meaning.complete, found || len(meaning.results) > 0
	}

	shownNames := names.matches
	if limit > 0 && len(shownNames) > limit {
		shownNames = shownNames[:limit]
	}
	writer := bufio.NewWriterSize(stdout, 64<<10)
	switch {
	case options.json:
		output := grepSearchOutput{SchemaVersion: 1, Method: meaning.method, Query: options.query, Scopes: meaning.scopes, Complete: !failed, SkippedFiles: meaning.skipped, Results: meaning.results}
		if output.Scopes == nil {
			output.Scopes = append([]string(nil), options.paths...)
		}
		if output.Results == nil {
			output.Results = []grepAskResult{}
		}
		if wantName {
			total := len(names.matches)
			output.NamesTotal = &total
			for _, match := range shownNames {
				output.Names = append(output.Names, searchNameMatch{Path: sanitizeSearchText(match.entry.path), Type: findKindName(match.entry.kind)})
			}
		}
		if wantText {
			total := text.total
			output.TextTotal = &total
			output.Text = text.matches()
			for i := range output.Text {
				output.Text[i].Path, output.Text[i].Text = sanitizeSearchText(output.Text[i].Path), sanitizeSearchSnippet(output.Text[i].Text)
			}
		}
		if err := json.NewEncoder(writer).Encode(output); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
	case single:
		switch {
		case wantName:
			for _, match := range shownNames {
				if outTerminal {
					writer.WriteString(findHighlight(match.entry.path, names.matcher, color))
				} else {
					writer.WriteString(match.entry.path)
				}
				writer.WriteByte('\n')
			}
			searchWriteCut(stderr, len(shownNames), len(names.matches))
		case wantText:
			for _, match := range text.matches() {
				fmt.Fprintf(writer, "%s:%d:%s\n", match.Path, match.Line, match.Text)
			}
			if limit > 0 {
				searchWriteCut(stderr, len(text.lines), text.total)
			}
		default:
			if err := searchWriteMeaning(writer, meaning.results, ""); err != nil {
				fmt.Fprintln(stderr, err)
				return 2
			}
		}
	default:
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
		if len(meaning.results) > 0 {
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
