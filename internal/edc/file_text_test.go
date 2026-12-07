package edc

import (
	"bytes"
	"context"
	"os"
	"runtime"
	"strings"
	"testing"
)

func fileTextRun(t *testing.T, name string, content []byte, args ...string) Result {
	t.Helper()
	fileTestInspectors(t, fileTextInspector)
	path := fileTestWrite(t, t.TempDir(), name, content)
	_, report := fileTestJSON(t, nil, append(args, path)...)
	return fileTestOne(t, report)
}

func fileTextNumber(t *testing.T, result Result, key string) int {
	t.Helper()
	value, ok := result.Metrics[key].(float64)
	if !ok {
		t.Fatalf("%s is missing or not a number: %+v", key, result.Metrics)
	}
	return int(value)
}

func TestFileTextEmptyFile(t *testing.T) {
	fileTestEnglish(t)
	path := fileTestWrite(t, t.TempDir(), "empty.txt", nil)
	output := fileTextInspector.Inspect(context.Background(), fileTestFacts(t, path))
	if output.Metrics["text_lines"] != 0 || output.Metrics["text_encoding"] != "ascii" || len(output.Warnings) != 0 {
		t.Fatalf("output: %+v", output)
	}
	if _, ok := output.Metrics["text_final_newline"]; ok {
		t.Fatalf("an empty file has no final newline fact: %+v", output.Metrics)
	}
}

func TestFileTextNoFinalNewline(t *testing.T) {
	result := fileTextRun(t, "a.txt", []byte("one\ntwo\nthree"))
	if fileTextNumber(t, result, "text_lines") != 3 || result.Metrics["text_final_newline"] != false || result.Metrics["text_line_endings"] != "lf" {
		t.Fatalf("metrics: %+v", result.Metrics)
	}
	longest, _ := result.Metrics["text_longest_line"].(map[string]interface{})
	if longest["bytes"] != float64(5) || longest["line"] != float64(3) {
		t.Fatalf("longest: %+v", longest)
	}
}

func TestFileTextLineEndings(t *testing.T) {
	cases := []struct {
		name, content, want string
		lf, crlf, cr, lines int
	}{
		{"lf", "a\nb\n", "lf", 2, 0, 0, 2},
		{"crlf", "a\r\nb\r\n", "crlf", 0, 2, 0, 2},
		{"cr", "a\rb\r", "cr", 0, 0, 2, 2},
		{"mixed", "a\r\nb\nc\rd", "mixed", 1, 1, 1, 4},
		{"none", "single", "none", 0, 0, 0, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := fileTextRun(t, "f.txt", []byte(tc.content))
			if result.Metrics["text_line_endings"] != tc.want || fileTextNumber(t, result, "text_lf") != tc.lf ||
				fileTextNumber(t, result, "text_crlf") != tc.crlf || fileTextNumber(t, result, "text_cr") != tc.cr ||
				fileTextNumber(t, result, "text_lines") != tc.lines {
				t.Fatalf("metrics: %+v", result.Metrics)
			}
		})
	}
}

func TestFileTextBOMAndEncoding(t *testing.T) {
	utf8 := fileTextRun(t, "a.txt", append([]byte("\xef\xbb\xbf"), "héllo\n"...))
	if utf8.Metrics["text_encoding"] != "utf-8" || utf8.Metrics["text_bom"] != "utf-8" || fileTextNumber(t, utf8, "text_lines") != 1 {
		t.Fatalf("utf-8 bom: %+v", utf8.Metrics)
	}
	longest, _ := utf8.Metrics["text_longest_line"].(map[string]interface{})
	if longest["bytes"] != float64(len("héllo")) {
		t.Fatalf("the BOM must not count in the line: %+v", longest)
	}
	le := fileTextRun(t, "a.txt", []byte("\xff\xfeh\x00i\x00"))
	if le.Metrics["text_encoding"] != "utf-16le" || le.Metrics["text_bom"] != "utf-16le" {
		t.Fatalf("utf-16le: %+v", le.Metrics)
	}
	be := fileTextRun(t, "a.txt", []byte("\xfe\xff\x00h\x00i"))
	if be.Metrics["text_encoding"] != "utf-16be" || be.Metrics["text_bom"] != "utf-16be" {
		t.Fatalf("utf-16be: %+v", be.Metrics)
	}
	if _, ok := le.Metrics["text_lines"]; ok {
		t.Fatalf("lines of UTF-16 are not counted by bytes: %+v", le.Metrics)
	}
}

func TestFileTextInvalidUTF8(t *testing.T) {
	result := fileTextRun(t, "a.txt", []byte("ok\nbad \xff byte\n"))
	if result.Metrics["text_encoding"] != "not utf-8" || result.Metrics["text_bom"] != "none" {
		t.Fatalf("metrics: %+v", result.Metrics)
	}
	if got := fileTextRun(t, "b.txt", []byte("tail \xe2\x82")); got.Metrics["text_encoding"] != "not utf-8" {
		t.Fatalf("a rune cut at the end of the file is invalid: %+v", got.Metrics)
	}
}

func TestFileTextRuneAndCRLFAcrossChunkBorder(t *testing.T) {
	// 64 KiB 경계에 3바이트 문자 한 개와 CRLF 한 쌍을 걸쳐 놓는다.
	rune3 := []byte("€")
	content := append(bytes.Repeat([]byte("a"), fileChunkBytes-1), rune3...)
	content = append(content, "\n"...)
	content = append(content, bytes.Repeat([]byte("b"), fileChunkBytes-len(content)%fileChunkBytes-1)...)
	content = append(content, "\r\nend\n"...)
	result := fileTextRun(t, "a.txt", content)
	if result.Metrics["text_encoding"] != "utf-8" {
		t.Fatalf("a rune split across chunks is valid: %+v", result.Metrics)
	}
	if fileTextNumber(t, result, "text_crlf") != 1 || fileTextNumber(t, result, "text_cr") != 0 || fileTextNumber(t, result, "text_lf") != 2 {
		t.Fatalf("a CRLF split across chunks counts once: %+v", result.Metrics)
	}
	if len(content)%fileChunkBytes == 0 {
		t.Fatal("the test content does not cross a chunk border")
	}
}

func TestFileTextCRLFCutExactlyAtChunkBorder(t *testing.T) {
	content := append(bytes.Repeat([]byte("a"), fileChunkBytes-1), "\r\nz\n"...)
	result := fileTextRun(t, "a.txt", content)
	if fileTextNumber(t, result, "text_crlf") != 1 || fileTextNumber(t, result, "text_cr") != 0 || fileTextNumber(t, result, "text_lf") != 1 {
		t.Fatalf("metrics: %+v", result.Metrics)
	}
}

func TestFileTextMegabyteSingleLineAllocatesNoLineBuffer(t *testing.T) {
	content := bytes.Repeat([]byte("x"), 1<<20)
	fileTestInspectors(t, fileTextInspector)
	path := fileTestWrite(t, t.TempDir(), "long.txt", content)
	facts := fileTestFacts(t, path)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	output := fileTextInspector.Inspect(context.Background(), facts)
	runtime.ReadMemStats(&after)
	longest, _ := output.Metrics["text_longest_line"].(map[string]any)
	if longest["bytes"] != 1<<20 || output.Metrics["text_lines"] != 1 {
		t.Fatalf("metrics: %+v", output.Metrics)
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 512<<10 {
		t.Fatalf("the pass allocated %d bytes for a 1 MiB line", allocated)
	}
}

func TestFileTextSyntaxJSON(t *testing.T) {
	ok := fileTextRun(t, "a.json", []byte("{\"a\": [1, 2]}\n"))
	if ok.Status != StatusPass || ok.Metrics["text_syntax"] != "json" || ok.Metrics["text_syntax_ok"] != true {
		t.Fatalf("valid json: %+v", ok)
	}
	bad := fileTextRun(t, "a.json", []byte("{\n  \"a\": 1,\n  \"b\": ,\n}\n"))
	if bad.Status != StatusWarn || fileTextNumber(t, bad, "text_syntax_line") != 3 || bad.Metrics["text_syntax_ok"] != false {
		t.Fatalf("broken json: %+v", bad)
	}
	extra := fileTextRun(t, "b.json", []byte("{}\n{}\n"))
	if extra.Status != StatusWarn {
		t.Fatalf("two top-level values in a .json file: %+v", extra)
	}
	for _, content := range []string{"{} {}", "1 2", "[] []\n", "{}\n[]\n"} {
		if got := fileTextRun(t, "d.json", []byte(content)); got.Status != StatusWarn || got.Metrics["text_syntax_ok"] != false {
			t.Fatalf("%q: more than one top-level value in a .json file: %+v", content, got)
		}
	}
	for _, content := range []string{"{\"a\":1} {\"a\":2}\n", "1 2\n", "{\"a\":1}\n{\"a\":2} x\n"} {
		got := fileTextRun(t, "e.jsonl", []byte(content))
		if got.Status != StatusWarn || fileTextNumber(t, got, "text_syntax_line") != map[bool]int{true: 2, false: 1}[strings.Contains(content, "} x")] {
			t.Fatalf("%q: two values on one line of a .jsonl file: %+v", content, got)
		}
	}
	lines := fileTextRun(t, "c.jsonl", []byte("{\"a\":1}\n{\"a\":2}\n"))
	if lines.Status != StatusPass {
		t.Fatalf("json lines: %+v", lines)
	}
}

func TestFileTextSyntaxYAML(t *testing.T) {
	ok := fileTextRun(t, "a.yaml", []byte("a: 1\n---\nb: 2\n"))
	if ok.Status != StatusPass || ok.Metrics["text_syntax"] != "yaml" {
		t.Fatalf("valid yaml: %+v", ok)
	}
	bad := fileTextRun(t, "a.yml", []byte("a: 1\nb: [1, 2\nc: 3\n"))
	if bad.Status != StatusWarn || fileTextNumber(t, bad, "text_syntax_line") < 1 || strings.Contains(strings.Join(bad.Warnings, ""), "line 1: line") {
		t.Fatalf("broken yaml: %+v", bad)
	}
	second := fileTextRun(t, "b.yaml", []byte("a: 1\n---\nb: [\n"))
	if second.Status != StatusWarn {
		t.Fatalf("a broken second document must warn: %+v", second)
	}
}

func TestFileTextSyntaxYAMLAliasesDoNotExpand(t *testing.T) {
	var content strings.Builder
	content.WriteString("a: &a [x, x, x, x, x, x, x, x, x]\n")
	prev := "a"
	for i := 0; i < 12; i++ {
		name := string(rune('b' + i))
		content.WriteString(name + ": &" + name + " [*" + prev + ", *" + prev + ", *" + prev + ", *" + prev + ", *" + prev + ", *" + prev + ", *" + prev + ", *" + prev + ", *" + prev + "]\n")
		prev = name
	}
	result := fileTextRun(t, "bomb.yaml", []byte(content.String()))
	if result.Metrics["text_syntax_ok"] != true {
		t.Fatalf("aliases: %+v", result)
	}
}

func TestFileTextSyntaxTOML(t *testing.T) {
	ok := fileTextRun(t, "a.toml", []byte("a = 1\n[t]\nb = \"x\"\n"))
	if ok.Status != StatusPass || ok.Metrics["text_syntax"] != "toml" {
		t.Fatalf("valid toml: %+v", ok)
	}
	bad := fileTextRun(t, "a.toml", []byte("a = 1\nb = \n"))
	if bad.Status != StatusWarn || fileTextNumber(t, bad, "text_syntax_line") != 2 {
		t.Fatalf("broken toml: %+v", bad)
	}
}

func TestFileTextSyntaxErrorShowsNoFileLine(t *testing.T) {
	result := fileTextRun(t, "a.toml", []byte("secret_token = \"hunter2\"\nbroken = \n"))
	for _, warning := range result.Warnings {
		if strings.Contains(warning, "hunter2") || strings.Contains(warning, "secret_token") {
			t.Fatalf("a line of the file leaked: %q", warning)
		}
	}
	if len(result.Warnings) == 0 {
		t.Fatalf("no warning: %+v", result)
	}
}

func TestFileTextSyntaxSkippedForOtherNamesAndTypes(t *testing.T) {
	result := fileTextRun(t, "a.txt", []byte("{ not json"))
	if _, ok := result.Metrics["text_syntax"]; ok || result.Status != StatusPass {
		t.Fatalf("a .txt file is not parsed: %+v", result)
	}
	binary := fileTextRun(t, "a.json", []byte("\x00\x01\x02 binary"))
	if _, ok := binary.Metrics["text_lines"]; ok {
		t.Fatalf("a non-text type is not inspected: %+v", binary.Metrics)
	}
}

func TestFileTextOverLimitIsNotMeasured(t *testing.T) {
	saved, savedSyntax := fileTextLimit, fileSyntaxLimit
	fileTextLimit, fileSyntaxLimit = 100, 100
	t.Cleanup(func() { fileTextLimit, fileSyntaxLimit = saved, savedSyntax })
	content := []byte("{\"k\": \"" + strings.Repeat("v", 300) + "\"}\n")
	result := fileTextRun(t, "big.json", content)
	if _, ok := result.Metrics["text_lines"]; ok {
		t.Fatalf("lines must be absent: %+v", result.Metrics)
	}
	if _, ok := result.Metrics["text_syntax_ok"]; ok {
		t.Fatalf("syntax must be absent: %+v", result.Metrics)
	}
	list, _ := result.Metrics["not_measured"].([]interface{})
	if len(list) != 1 || list[0] != "text: size_limit" || result.Status != StatusPass {
		t.Fatalf("not_measured: %+v status %s", result.Metrics, result.Status)
	}
	if !strings.HasPrefix(result.Next, "edc file --full ") {
		t.Fatalf("next: %q", result.Next)
	}

	// 문법 상한은 --full로 넘지 않는다.
	fileTestInspectors(t, fileTextInspector)
	path := fileTestWrite(t, t.TempDir(), "big.json", content)
	_, report := fileTestJSON(t, nil, "--full", path)
	full := fileTestOne(t, report)
	if full.Metrics["text_lines"] != float64(1) || full.Metrics["text_syntax_ok"] != nil || full.Metrics["not_measured"] == nil {
		t.Fatalf("--full: %+v", full.Metrics)
	}
}

func TestFileTextOverLimitTerminalNamesTheValueOnce(t *testing.T) {
	saved := fileTextLimit
	fileTextLimit = 10
	t.Cleanup(func() { fileTextLimit = saved })
	fileTestInspectors(t, fileTextInspector)
	path := fileTestWrite(t, t.TempDir(), "big.txt", []byte(strings.Repeat("line\n", 20)))
	_, output := fileTestTerminal(t, nil, path)
	if !strings.Contains(output, "text: the file is larger than the read limit") || strings.Contains(output, "size_limit") {
		t.Fatalf("terminal output:\n%s", output)
	}
}

func TestFileTextSyntaxOverItsOwnLimitOnly(t *testing.T) {
	saved := fileSyntaxLimit
	fileSyntaxLimit = 50
	t.Cleanup(func() { fileSyntaxLimit = saved })
	result := fileTextRun(t, "mid.yaml", []byte("k: "+strings.Repeat("v", 200)+"\n"))
	if result.Metrics["text_lines"] != float64(1) {
		t.Fatalf("lines are still measured: %+v", result.Metrics)
	}
	if _, ok := result.Metrics["text_syntax_ok"]; ok || result.Metrics["not_measured"] == nil {
		t.Fatalf("syntax: %+v", result.Metrics)
	}
}

func TestFileTextCancelledContextIsNotMeasured(t *testing.T) {
	path := fileTestWrite(t, t.TempDir(), "a.txt", bytes.Repeat([]byte("line\n"), 100))
	facts := fileTestFacts(t, path)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	output := fileTextInspector.Inspect(ctx, facts)
	if _, ok := output.Metrics["text_lines"]; ok {
		t.Fatalf("metrics: %+v", output.Metrics)
	}
	list, _ := output.Metrics["not_measured"].([]string)
	if len(list) != 1 || list[0] != "text: timeout" || len(output.Next) != 1 || len(output.Warnings) != 0 {
		t.Fatalf("output: %+v", output)
	}
}

func TestFileTextAppliesToTextAndScriptOnly(t *testing.T) {
	if !fileTextInspector.Applies(&fileFacts{Type: "text"}) || !fileTextInspector.Applies(&fileFacts{Type: "script"}) ||
		fileTextInspector.Applies(&fileFacts{Type: "gzip"}) || fileTextInspector.Applies(&fileFacts{}) {
		t.Fatal("Applies")
	}
}

func TestFileTextUnreadableFileKeepsOtherFacts(t *testing.T) {
	path := fileTestWrite(t, t.TempDir(), "a.txt", []byte("x\n"))
	facts := fileTestFacts(t, path)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	output := fileTextInspector.Inspect(context.Background(), facts)
	if len(output.Warnings) == 0 {
		t.Fatalf("a read error must warn: %+v", output)
	}
}
