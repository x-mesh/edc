package edc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	toml "github.com/pelletier/go-toml/v2"
	"gopkg.in/yaml.v3"
)

// fileSyntaxLimit 넘는 파일은 문법을 검사하지 않는다. 전체를 메모리에 올려 parser에 넘기기 때문이다.
// fileTextLimit은 줄 수 같은 통계를 재는 상한이다. 둘 다 테스트가 낮춘다.
var (
	fileTextLimit   int64 = fileWholeLimit
	fileSyntaxLimit int64 = 8 << 20
)

const fileSyntaxMessageRunes = 200

var fileTextInspector = fileInspector{
	Name:  "text",
	Order: 200,
	Applies: func(f *fileFacts) bool {
		// UTF-16은 NUL이 있어 type이 data로 나오므로 BOM으로 따로 받는다.
		bom, _ := fileTextBOM(f.Head)
		return f.Type == "text" || f.Type == "script" || (f.Type == "data" && strings.HasPrefix(bom, "utf-16"))
	},
	Inspect: fileInspectText,
}

func init() { registerFileInspector(fileTextInspector) }

// fileTextStats는 한 번 읽으면서 쌓는 계수기다. 줄 내용은 들고 있지 않다.
type fileTextStats struct {
	nonASCII     bool
	invalid      bool
	carry        [utf8.UTFMax]byte
	carryLen     int
	work         []byte
	lf, crlf, cr int
	pendingCR    bool
	lines        int
	current      int
	longest      int
	longestLine  int
	lastByte     byte
	any          bool
}

func (s *fileTextStats) endLine() {
	s.lines++
	if s.current > s.longest {
		s.longest, s.longestLine = s.current, s.lines
	}
	s.current = 0
}

func (s *fileTextStats) addLines(chunk []byte) {
	for _, b := range chunk {
		switch b {
		case '\r':
			if s.pendingCR {
				s.cr++
			}
			s.endLine()
			s.pendingCR = true
		case '\n':
			if s.pendingCR {
				s.crlf++
				s.pendingCR = false
			} else {
				s.lf++
				s.endLine()
			}
		default:
			if s.pendingCR {
				s.cr++
				s.pendingCR = false
			}
			s.current++
		}
	}
	if len(chunk) > 0 {
		s.lastByte = chunk[len(chunk)-1]
		s.any = true
	}
}

// addUTF8는 chunk 끝에서 잘린 문자를 carry에 남겼다가 다음 조각 앞에 붙여 검사한다.
func (s *fileTextStats) addUTF8(chunk []byte) {
	if s.invalid && s.nonASCII {
		return
	}
	data := chunk
	if s.carryLen > 0 {
		s.work = append(append(s.work[:0], s.carry[:s.carryLen]...), chunk...)
		data = s.work
		s.carryLen = 0
	}
	tail := 0
	for back := 1; back <= utf8.UTFMax-1 && back <= len(data); back++ {
		b := data[len(data)-back]
		if b < utf8.RuneSelf {
			break
		}
		if utf8.RuneStart(b) {
			if !utf8.FullRune(data[len(data)-back:]) {
				tail = back
			}
			break
		}
	}
	body := data[:len(data)-tail]
	for _, b := range body {
		if b >= utf8.RuneSelf {
			s.nonASCII = true
			break
		}
	}
	if s.nonASCII && !s.invalid && !utf8.Valid(body) {
		s.invalid = true
	}
	s.carryLen = copy(s.carry[:], data[len(data)-tail:])
}

func fileTextBOM(head []byte) (name string, length int) {
	switch {
	case bytes.HasPrefix(head, []byte{0xef, 0xbb, 0xbf}):
		return "utf-8", 3
	case bytes.HasPrefix(head, []byte{0xff, 0xfe}):
		return "utf-16le", 2
	case bytes.HasPrefix(head, []byte{0xfe, 0xff}):
		return "utf-16be", 2
	}
	return "none", 0
}

func fileTextTimeoutOutput(f *fileFacts) fileOutput {
	return fileOutput{
		Metrics:  map[string]any{fileNotMeasuredKey: []string{"text: timeout"}},
		Sections: []fileSection{{Lines: []fileLine{{Label: T("file.label.not_measured"), Value: T("file.text.timeout")}}}},
		Next:     []string{"edc file --full " + cleanShellQuote(f.Path)},
	}
}

func fileInspectText(ctx context.Context, f *fileFacts) fileOutput {
	bom, bomLength := fileTextBOM(f.Head)
	wide := strings.HasPrefix(bom, "utf-16")
	format := fileTextSyntaxFormat(f)
	collect := format != "" && f.Info != nil && f.Info.Size() <= fileSyntaxLimit
	var body []byte
	stats := &fileTextStats{work: make([]byte, 0, fileChunkBytes+utf8.UTFMax)}
	skip := bomLength
	measured, err := fileReadWhole(ctx, f, fileTextLimit, func(chunk []byte) error {
		if collect {
			if int64(len(body)+len(chunk)) <= fileSyntaxLimit {
				body = append(body, chunk...)
			} else {
				collect, body = false, nil
			}
		}
		if skip > 0 {
			drop := skip
			if drop > len(chunk) {
				drop = len(chunk)
			}
			chunk, skip = chunk[drop:], skip-drop
		}
		if wide {
			return nil
		}
		stats.addUTF8(chunk)
		stats.addLines(chunk)
		return nil
	})
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return fileTextTimeoutOutput(f)
		}
		return fileOutput{Warnings: []string{T("file.text.unreadable", viewSanitize(err.Error()))}}
	}
	if !measured {
		return fileNotMeasured(f, "text: size_limit")
	}

	output := fileOutput{Metrics: map[string]any{"text_bom": bom}}
	lines := []fileLine{}
	add := func(label, value string) {
		lines = append(lines, fileLine{Label: T("file.text.label." + label), Value: value})
	}
	switch {
	case wide:
		output.Metrics["text_encoding"] = bom
	case stats.carryLen > 0 || stats.invalid:
		output.Metrics["text_encoding"] = "not utf-8"
	case stats.nonASCII || bom == "utf-8":
		output.Metrics["text_encoding"] = "utf-8"
	default:
		output.Metrics["text_encoding"] = "ascii"
	}
	add("encoding", output.Metrics["text_encoding"].(string))
	add("bom", T("file.text.bom."+bom))
	if !wide {
		if stats.pendingCR {
			stats.cr++
		}
		if stats.current > 0 {
			stats.endLine()
		}
		kinds := 0
		for _, n := range []int{stats.lf, stats.crlf, stats.cr} {
			if n > 0 {
				kinds++
			}
		}
		endings := "none"
		switch {
		case kinds > 1:
			endings = "mixed"
		case stats.lf > 0:
			endings = "lf"
		case stats.crlf > 0:
			endings = "crlf"
		case stats.cr > 0:
			endings = "cr"
		}
		output.Metrics["text_line_endings"] = endings
		output.Metrics["text_lf"], output.Metrics["text_crlf"], output.Metrics["text_cr"] = stats.lf, stats.crlf, stats.cr
		output.Metrics["text_lines"] = stats.lines
		output.Metrics["text_longest_line"] = map[string]any{"bytes": stats.longest, "line": stats.longestLine}
		add("line_endings", T("file.text.endings."+endings)+" ("+T("file.text.counts", stats.lf, stats.crlf, stats.cr)+")")
		add("lines", strconv.Itoa(stats.lines))
		if stats.any {
			final := stats.lastByte == '\n' || stats.lastByte == '\r'
			output.Metrics["text_final_newline"] = final
			add("final_newline", T("file.text.final_newline."+strconv.FormatBool(final)))
		}
		if stats.lines > 0 {
			add("longest_line", T("file.text.longest_line", stats.longest, stats.longestLine))
		}
	}
	if format != "" {
		fileTextSyntax(f, format, body, collect, &output, add)
	}
	output.Sections = []fileSection{{Title: T("file.text.title"), Lines: lines}}
	return output
}

// fileTextSyntaxFormat은 문법을 검사할 형식 이름이다. type이 text일 때 파일 이름으로만 정한다.
func fileTextSyntaxFormat(f *fileFacts) string {
	if f.Type != "text" {
		return ""
	}
	switch detectCatFormat(f.Path) {
	case catFormatJSON:
		if ext := strings.ToLower(filepath.Ext(f.Path)); ext == ".jsonl" || ext == ".ndjson" {
			return "jsonl"
		}
		return "json"
	case catFormatYAML:
		return "yaml"
	case catFormatTOML:
		return "toml"
	}
	return ""
}

func fileTextSyntax(f *fileFacts, format string, body []byte, collected bool, output *fileOutput, add func(label, value string)) {
	name := format
	if format == "jsonl" {
		name = "json"
	}
	if !collected {
		// 문법 검사는 --full로 넘지 않는 별도 상한이라 --full 명령을 권하지 않는다.
		output.Metrics[fileNotMeasuredKey] = []string{"syntax: size_limit"}
		add("syntax", T("file.text.syntax_too_large"))
		return
	}
	output.Metrics["text_syntax"] = name
	line, message, panicked := fileTextParse(format, body)
	if panicked {
		delete(output.Metrics, "text_syntax")
		add("syntax", T("file.text.syntax_skipped"))
		return
	}
	if message == "" {
		output.Metrics["text_syntax_ok"] = true
		add("syntax", T("file.text.syntax_ok", name))
		return
	}
	message = viewSanitize(message)
	if runes := []rune(message); len(runes) > fileSyntaxMessageRunes {
		message = string(runes[:fileSyntaxMessageRunes]) + "…"
	}
	output.Metrics["text_syntax_ok"] = false
	if line > 0 {
		output.Metrics["text_syntax_line"] = line
		output.Warnings = append(output.Warnings, T("file.text.syntax_error_line", name, line, message))
		add("syntax", T("file.text.syntax_error_line", name, line, message))
		return
	}
	output.Warnings = append(output.Warnings, T("file.text.syntax_error", name, message))
	add("syntax", T("file.text.syntax_error", name, message))
}

var fileYAMLLinePattern = regexp.MustCompile(`^line (\d+)`)

func fileTextOffsetLine(data []byte, offset int64) int {
	if offset < 0 {
		offset = 0
	}
	if offset > int64(len(data)) {
		offset = int64(len(data))
	}
	return bytes.Count(data[:offset], []byte{'\n'}) + 1
}

// fileTextParse는 parser 오류의 줄 번호와 메시지만 돌려준다. 파일 내용은 돌려주지 않는다. parser가 panic하면 panicked다.
func fileTextParse(format string, data []byte) (line int, message string, panicked bool) {
	defer func() {
		if recover() != nil {
			line, message, panicked = 0, "", true
		}
	}()
	switch format {
	case "json", "jsonl":
		decoder := json.NewDecoder(bytes.NewReader(data))
		values := 0
		for {
			var value json.RawMessage
			err := decoder.Decode(&value)
			if errors.Is(err, io.EOF) {
				if values == 0 && format == "json" {
					return 0, "empty", false
				}
				return 0, "", false
			}
			if err != nil {
				offset := decoder.InputOffset()
				var syntax *json.SyntaxError
				if errors.As(err, &syntax) {
					offset = syntax.Offset
				}
				return fileTextOffsetLine(data, offset), strings.TrimPrefix(err.Error(), "json: "), false
			}
			values++
			// jsonl은 값 하나가 한 줄을 차지한다. 같은 줄에 값이 더 있으면 decoder는 받아들이므로 따로 막는다.
			if format == "jsonl" {
				end := int(decoder.InputOffset())
				for end < len(data) && (data[end] == ' ' || data[end] == '\t' || data[end] == '\r') {
					end++
				}
				if end < len(data) && data[end] != '\n' {
					return fileTextOffsetLine(data, int64(end)), "unexpected data after a value on the same line", false
				}
			}
			if format == "json" && decoder.More() {
				return fileTextOffsetLine(data, decoder.InputOffset()), "unexpected data after the top-level value", false
			}
		}
	case "yaml":
		decoder := yaml.NewDecoder(bytes.NewReader(data))
		for {
			var node yaml.Node
			err := decoder.Decode(&node)
			if errors.Is(err, io.EOF) {
				return 0, "", false
			}
			if err != nil {
				text := strings.TrimPrefix(err.Error(), "yaml: ")
				if match := fileYAMLLinePattern.FindStringSubmatch(text); match != nil {
					line, _ = strconv.Atoi(match[1])
					text = strings.TrimPrefix(text, match[0]+": ")
				}
				return line, text, false
			}
		}
	case "toml":
		var value map[string]any
		err := toml.Unmarshal(data, &value)
		if err == nil {
			return 0, "", false
		}
		var decodeErr *toml.DecodeError
		if errors.As(err, &decodeErr) {
			row, _ := decodeErr.Position()
			return row, decodeErr.Error(), false
		}
		return 0, err.Error(), false
	}
	return 0, fmt.Sprintf("unknown format %s", format), false
}
