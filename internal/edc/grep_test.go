package edc

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/x-mesh/fastcompress/zstd"
)

// grepCommand는 grepRun을 파일로 된 stdin, stdout, stderr로 실행한다. 터미널이 아니므로 색과 hint는 나오지 않는다.
func grepCommand(t *testing.T, stdin string, args ...string) (int, string, string) {
	t.Helper()
	dir := t.TempDir()
	open := func(name, content string) *os.File {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		file, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		return file
	}
	in, out, errOut := open("stdin", stdin), open("stdout", ""), open("stderr", "")
	defer in.Close()
	defer out.Close()
	defer errOut.Close()
	code := grepRun(args, in, out, errOut)
	stdout, _ := os.ReadFile(out.Name())
	stderr, _ := os.ReadFile(errOut.Name())
	return code, string(stdout), string(stderr)
}

func searchCommand(t *testing.T, stdin string, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := runSearchWithInput(args, strings.NewReader(stdin), false, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func grepSemanticTestSetup(t *testing.T) {
	t.Helper()
	oldEnsure, oldEncode, oldCache, oldInstalled := grepSemanticEnsure, grepSemanticEncode, grepSemanticCacheRoot, grepSemanticInstalled
	t.Cleanup(func() {
		grepSemanticEnsure, grepSemanticEncode, grepSemanticCacheRoot, grepSemanticInstalled = oldEnsure, oldEncode, oldCache, oldInstalled
	})
	grepSemanticInstalled = func() bool { return true }
	grepSemanticEnsure = func(io.Reader, bool, bool, io.Writer) error { return nil }
	grepSemanticCacheRoot = t.TempDir()
	grepSemanticEncode = func(texts []string, _ io.Writer, _ func() bool) (grepSemanticEncoded, error) {
		vectors := make([][]float32, len(texts))
		for i := range vectors {
			vectors[i] = make([]float32, grepSemanticDimensions)
			vectors[i][0] = 1
		}
		return grepSemanticEncoded{Revision: "test-search", Vectors: vectors}, nil
	}
}

// grepFixtureDir은 view의 fixture를 복사한 디렉터리다.
func grepFixtureDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"access.log", "app.jsonl", "app.log"} {
		data, err := os.ReadFile(filepath.Join("testdata", "view", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestGrepCommandPrintsLikeGrep(t *testing.T) {
	dir := grepFixtureDir(t)
	code, stdout, stderr := grepCommand(t, "", "-n", "users", filepath.Join(dir, "access.log"), filepath.Join(dir, "app.log"))
	if code != 0 || stderr != "" {
		t.Fatalf("code %d stderr %q", code, stderr)
	}
	access := filepath.Join(dir, "access.log")
	want := access + ":1:203.0.113.9 - - [26/Oct/2026:10:00:00 +0900] \"GET /api/users HTTP/1.1\" 200 512 \"-\" \"curl/8.4.0\"\n" +
		access + ":4:198.51.100.4 - - [26/Oct/2026:10:00:03 +0900] \"GET /api/users HTTP/1.1\" 404 37 \"-\" \"curl/8.4.0\"\n" +
		access + ":6:192.0.2.77 - - [26/Oct/2026:10:00:05 +0900] \"GET /api/users HTTP/1.1\" 200 498\n"
	if stdout != want {
		t.Fatalf("stdout:\n%s\nwant:\n%s", stdout, want)
	}
	// 파일 하나면 경로를 붙이지 않는다. 디렉터리를 주면 안의 파일을 모두 찾고 경로를 붙인다.
	code, stdout, _ = grepCommand(t, "", "502", access)
	if code != 0 || strings.Contains(stdout, access) || strings.Count(stdout, "\n") != 1 {
		t.Fatalf("single file: code %d stdout %q", code, stdout)
	}
	code, stdout, _ = grepCommand(t, "", "-l", "upstream", dir)
	if code != 0 || stdout != filepath.Join(dir, "app.jsonl")+"\n" {
		t.Fatalf("-l: code %d stdout %q", code, stdout)
	}
	if code, stdout, _ = grepCommand(t, "", "nothing-here", dir); code != 1 || stdout != "" {
		t.Fatalf("no match: code %d stdout %q", code, stdout)
	}
	code, _, stderr = grepCommand(t, "", "x", filepath.Join(dir, "missing.log"))
	if code != 2 || !strings.Contains(stderr, "missing.log") {
		t.Fatalf("missing file: code %d stderr %q", code, stderr)
	}
	if code, _, stderr = grepCommand(t, "", "--level", "loud", "x", access); code != 2 || !strings.Contains(stderr, "loud") {
		t.Fatalf("bad level: code %d stderr %q", code, stderr)
	}
}

func TestGrepCommandContextAndFilters(t *testing.T) {
	dir := grepFixtureDir(t)
	app := filepath.Join(dir, "app.log")
	code, stdout, _ := grepCommand(t, "", "-n", "-C", "1", "Caused", app)
	want := "6-\tat com.example.Api.handle(Api.java:41)\n7:Caused by: java.io.IOException: broken pipe\n8-\t... 12 more\n"
	if code != 0 || stdout != want {
		t.Fatalf("-C 1:\n%s\nwant:\n%s", stdout, want)
	}
	// 두 묶음이 떨어져 있으면 "--"로 가른다.
	code, stdout, _ = grepCommand(t, "", "-C", "0", "-E", "started|reported", app)
	if code != 0 || strings.Contains(stdout, "--") || strings.Count(stdout, "\n") != 2 {
		t.Fatalf("-C 0:\n%s", stdout)
	}
	code, stdout, _ = grepCommand(t, "", "-n", "-C", "1", "-E", "started|reported", app)
	if code != 0 || !strings.Contains(stdout, "\n--\n") || !strings.HasPrefix(stdout, "1:") {
		t.Fatalf("-C 1 groups:\n%s", stdout)
	}
	// --level error는 stack trace까지 낸다.
	code, stdout, _ = grepCommand(t, "", "--level", "error", "", app)
	if code != 0 || strings.Count(stdout, "\n") != 6 || strings.Contains(stdout, "INFO") {
		t.Fatalf("--level error:\n%s", stdout)
	}
	code, stdout, _ = grepCommand(t, "", "--status", "5xx", "", dir)
	if code != 0 || strings.Count(stdout, "\n") != 2 || !strings.Contains(stdout, "access.log:") || !strings.Contains(stdout, "app.jsonl:") {
		t.Fatalf("--status 5xx:\n%s", stdout)
	}
	code, stdout, _ = grepCommand(t, "", "--since", "2026-10-26 10:00:03", "--until", "2026-10-26 10:00:04", "", app)
	if code != 0 || strings.Count(stdout, "\n") != 1 || !strings.Contains(stdout, "user reported") {
		t.Fatalf("--since/--until:\n%s", stdout)
	}
	code, stdout, _ = grepCommand(t, "", "--last", "2", "users", filepath.Join(dir, "access.log"))
	if code != 0 || strings.Count(stdout, "\n") != 2 || !strings.HasPrefix(stdout, "198.51.100.4") {
		t.Fatalf("--last 2:\n%s", stdout)
	}
	code, stdout, _ = grepCommand(t, "", "-i", "-n", "WARN", app)
	if code != 0 || stdout != "2:2026-10-26 10:00:01,004 WARN  [pool-1] c.e.Db - pool 80% used\n" {
		t.Fatalf("-i:\n%s", stdout)
	}
}

// stdin과 .gz는 차례로 읽는다. 결과는 파일을 직접 읽은 것과 같다.
func TestGrepCommandReadsStdinAndGzip(t *testing.T) {
	dir := grepFixtureDir(t)
	app, _ := os.ReadFile(filepath.Join(dir, "app.log"))
	code, stdout, _ := grepCommand(t, string(app), "-n", "-C", "1", "Caused")
	if code != 0 || stdout != "6-\tat com.example.Api.handle(Api.java:41)\n7:Caused by: java.io.IOException: broken pipe\n8-\t... 12 more\n" {
		t.Fatalf("stdin:\n%s", stdout)
	}
	code, stdout, _ = grepCommand(t, string(app), "--level", "error", "--last", "2", "")
	if code != 0 || stdout != "Caused by: java.io.IOException: broken pipe\n\t... 12 more\n" {
		t.Fatalf("stdin --last:\n%s", stdout)
	}
	var zipped bytes.Buffer
	writer := gzip.NewWriter(&zipped)
	writer.Write(app)
	writer.Close()
	path := filepath.Join(dir, "app.log.gz")
	if err := os.WriteFile(path, zipped.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, _ = grepCommand(t, "", "-n", "--level", "warn", "pool", path)
	if code != 0 || stdout != "2:2026-10-26 10:00:01,004 WARN  [pool-1] c.e.Db - pool 80% used\n" {
		t.Fatalf("gz:\n%s", stdout)
	}
}

// hint는 무엇을 건너뛰었는지 말한다. 건너뛴 범위, 끝에서 읽은 양, -n을 위해 센 줄 수, 열지 않은 파일, binary 파일이다.
func TestGrepHintsExplainSkips(t *testing.T) {
	hints := &grepHints{skippedOld: []string{"a.log", "b.log"}, binary: []string{"core"}, reports: []grepFileReport{
		{path: "x.log", skipped: 3 << 30, bytesRead: 2 << 20, counted: 32000},
		{path: "y.log", lastRead: 46 << 20},
		{path: "z.log", seekFailed: true},
		{path: "p.log", noTime: true},
	}}
	var out bytes.Buffer
	hints.render(&out, false)
	text := out.String()
	for _, want := range []string{"hint: ", "a.log, b.log", "core", "x.log: --since", "-n", "y.log: --last", "46.0 MB", "z.log: lines are not in time order", "p.log: no timestamps"} {
		if !strings.Contains(text, want) {
			t.Errorf("hints miss %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "%!") {
		t.Fatalf("format error:\n%s", text)
	}
}

// --since는 파일 안의 마지막 시각으로 건너뛴다. 수정 시각이 오래됐어도 내용이 범위 안이면 읽는다.
func TestGrepCommandSkipsFilesByTheirLastTimestamp(t *testing.T) {
	dir := grepFixtureDir(t)
	access := filepath.Join(dir, "access.log")
	when := time.Date(2020, 1, 1, 0, 0, 0, 0, time.Local)
	if err := os.Chtimes(access, when, when); err != nil {
		t.Fatal(err)
	}
	code, stdout, _ := grepCommand(t, "", "--since", "2026-10-26", "users", access)
	if code != 0 || strings.Count(stdout, "\n") != 3 {
		t.Fatalf("old mtime but recent lines: code %d stdout %q", code, stdout)
	}
	for _, args := range [][]string{{"--since", "2027-01-01", "users", access}, {"--since", "2027-01-01", "--ordered", "users", access}} {
		if code, stdout, _ = grepCommand(t, "", args...); code != 1 || stdout != "" {
			t.Fatalf("%v: code %d stdout %q", args, code, stdout)
		}
	}
}

// 조건만 주고 경로를 주지 않으면 stdin을 읽는다.
func TestGrepCommandFiltersStdinWithoutAPattern(t *testing.T) {
	access, _ := os.ReadFile(filepath.Join("testdata", "view", "access.log"))
	code, stdout, _ := grepCommand(t, string(access), "--status", "5xx")
	if code != 0 || strings.Count(stdout, "\n") != 1 || !strings.Contains(stdout, " 502 ") {
		t.Fatalf("stdin with --status: code %d stdout %q", code, stdout)
	}
}

// --ordered가 없으면 --since는 파일 전체를 읽고 거른다. 두 로그를 이어 붙인 파일에서도 뒤쪽 범위 안 줄을 모두 낸다.
// --ordered를 주면 순서 확인이 실패해 역시 전체를 읽고, 순서인 파일에서는 이진 탐색해도 같은 결과다.
func TestGrepCommandSinceReadsUnorderedFilesWhole(t *testing.T) {
	start := time.Date(2026, 10, 26, 0, 0, 0, 0, time.Local)
	first := grepTimedAccessLog(6000, start)
	joined := append(bytes.Clone(first), grepTimedAccessLog(6000, start.Add(30*time.Minute))...)
	dir := t.TempDir()
	joinedPath, sortedPath := filepath.Join(dir, "joined.log"), filepath.Join(dir, "sorted.log")
	for path, data := range map[string][]byte{joinedPath: joined, sortedPath: first} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	since := start.Add(45 * time.Minute)
	count := func(data []byte) int {
		filter := newGrepFilter(viewFormatAccess, nil, time.Now())
		total := 0
		for _, line := range bytes.Split(bytes.TrimSuffix(data, []byte{'\n'}), []byte{'\n'}) {
			if at, ok := filter.timeOf(filter.track(line)); ok && !at.Before(since) {
				total++
			}
		}
		return total
	}
	when := since.Format("2006-01-02 15:04:05")
	for _, scenario := range []struct {
		path string
		data []byte
		args []string
	}{
		{joinedPath, joined, []string{"--since", when, joinedPath}},
		{joinedPath, joined, []string{"--since", when, "--ordered", joinedPath}},
		{sortedPath, first, []string{"--since", when, sortedPath}},
		{sortedPath, first, []string{"--since", when, "--ordered", sortedPath}},
	} {
		code, stdout, _ := grepCommand(t, "", scenario.args...)
		if want := count(scenario.data); code != 0 || strings.Count(stdout, "\n") != want {
			t.Fatalf("%v: code %d, %d lines, want %d", scenario.args, code, strings.Count(stdout, "\n"), want)
		}
	}
}

// 조건이 있으면 첫 인자가 실제 파일일 때 패턴을 생략할 수 있다. 도움말과 문서의 예제가 그대로 동작한다.
func TestGrepCommandPatternIsOptionalWithFilters(t *testing.T) {
	dir := grepFixtureDir(t)
	code, stdout, _ := grepCommand(t, "", "--status", "5xx", dir)
	if code != 0 || strings.Count(stdout, "\n") != 2 {
		t.Fatalf("--status without pattern:\n%s", stdout)
	}
	code, stdout, _ = grepCommand(t, "", "--level", "error", "--last", "2", filepath.Join(dir, "app.log"))
	if code != 0 || stdout != "Caused by: java.io.IOException: broken pipe\n\t... 12 more\n" {
		t.Fatalf("--level --last without pattern:\n%s", stdout)
	}
	// 첫 인자가 파일이 아니면 패턴이다.
	code, stdout, _ = grepCommand(t, "", "--status", "5xx", "orders", dir)
	if code != 0 || strings.Count(stdout, "\n") != 1 || !strings.Contains(stdout, "access.log:") {
		t.Fatalf("--status with pattern:\n%s", stdout)
	}
}

// pipe 출력은 원문 바이트를 지킨다. CRLF의 CR도 그대로 낸다.
func TestGrepCommandKeepsCarriageReturns(t *testing.T) {
	code, stdout, _ := grepCommand(t, "alpha\r\nbeta\r\n", "alpha")
	if code != 0 || stdout != "alpha\r\n" {
		t.Fatalf("stdin: %q", stdout)
	}
	path := filepath.Join(t.TempDir(), "crlf.log")
	if err := os.WriteFile(path, []byte("alpha\r\nbeta\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, stdout, _ = grepCommand(t, "", "alpha", path); code != 0 || stdout != "alpha\r\n" {
		t.Fatalf("file: %q", stdout)
	}
}

func TestGrepCommandSearchesSubdirectories(t *testing.T) {
	dir := grepFixtureDir(t)
	nested := filepath.Join(dir, "nested", "deeper")
	if err := os.MkdirAll(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "more.log"), []byte("one more upstream line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, _ := grepCommand(t, "", "upstream", dir)
	if code != 0 || strings.Count(stdout, "\n") != 2 || !strings.Contains(stdout, filepath.Join(nested, "more.log")+":") {
		t.Fatalf("recursive:\n%s", stdout)
	}
}

// .zst도 .gz처럼 풀면서 차례로 읽는다. 손상된 .zst는 오류를 알리고 2로 끝난다.
func TestGrepCommandReadsZstd(t *testing.T) {
	dir := grepFixtureDir(t)
	app, _ := os.ReadFile(filepath.Join(dir, "app.log"))
	path := filepath.Join(dir, "app.log.1.zst")
	if err := os.WriteFile(path, zstd.Encode(nil, app, 3), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, _ := grepCommand(t, "", "-n", "--level", "warn", "pool", path)
	if code != 0 || stdout != "2:2026-10-26 10:00:01,004 WARN  [pool-1] c.e.Db - pool 80% used\n" {
		t.Fatalf("zst:\n%s", stdout)
	}
	broken := filepath.Join(dir, "broken.log.zst")
	if err := os.WriteFile(broken, []byte("not zstd at all"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := grepCommand(t, "", "pool", broken)
	if code != 2 || !strings.Contains(stderr, "broken.log.zst") {
		t.Fatalf("code %d stderr %q", code, stderr)
	}
}

// 손상된 .gz는 오류를 알리고 2로 끝난다. 다른 파일의 결과는 그대로 낸다.
func TestGrepCommandReportsACorruptGzip(t *testing.T) {
	dir := grepFixtureDir(t)
	broken := filepath.Join(dir, "broken.log.gz")
	if err := os.WriteFile(broken, []byte("not gzip at all"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := grepCommand(t, "", "upstream", broken, filepath.Join(dir, "app.jsonl"))
	if code != 2 || !strings.Contains(stderr, "broken.log.gz") || strings.Count(stdout, "\n") != 1 {
		t.Fatalf("code %d stdout %q stderr %q", code, stdout, stderr)
	}
}

// 시계가 틀린 줄 하나가 미래 시각을 달고 있어도 --until은 그 뒤의 범위 안 줄을 모두 낸다.
func TestGrepCommandUntilReadsPastAnOutlier(t *testing.T) {
	start := time.Date(2026, 10, 26, 0, 0, 0, 0, time.Local)
	data := grepTimedAccessLog(3000, start)
	lines := bytes.SplitAfter(data, []byte{'\n'})
	outlier := []byte("10.0.0.1 - - [" + start.Add(72*time.Hour).Format("02/Jan/2006:15:04:05 -0700") + "] \"GET /clock-skew HTTP/1.1\" 200 1 \"-\" \"curl\"\n")
	lines = append(lines[:1000], append([][]byte{outlier}, lines[1000:]...)...)
	path := filepath.Join(t.TempDir(), "access.log")
	if err := os.WriteFile(path, bytes.Join(lines, nil), 0o600); err != nil {
		t.Fatal(err)
	}
	until := start.Add(40 * time.Minute)
	code, stdout, _ := grepCommand(t, "", "--until", until.Format("2006-01-02 15:04:05"), "GET", path)
	want := 0
	filter := newGrepFilter(viewFormatAccess, nil, time.Now())
	for _, line := range lines {
		fields := filter.track(bytes.TrimSuffix(line, []byte{'\n'}))
		if at, ok := filter.timeOf(fields); ok && !at.After(until) {
			want++
		}
	}
	if code != 0 || strings.Count(stdout, "\n") != want || want < 2300 {
		t.Fatalf("until past an outlier: code %d got %d lines, want %d", code, strings.Count(stdout, "\n"), want)
	}
}

// --index는 작은 파일에도 index를 만들고, 다음 검색은 그 index를 써서 같은 결과를 낸다. --verify-index는 둘을 비교한다.
func TestGrepCommandBuildsAndUsesAnIndex(t *testing.T) {
	grepIndexRoot = t.TempDir()
	defer func() { grepIndexRoot = "" }()
	start := time.Date(2026, 10, 26, 0, 0, 0, 0, time.Local)
	data := grepLevelLog(30000, start, 17)
	path := filepath.Join(t.TempDir(), "app.log")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	code, plain, _ := grepCommand(t, "", "-n", "refunded", path)
	if code != 0 || plain == "" {
		t.Fatalf("plain: code %d", code)
	}
	code, built, _ := grepCommand(t, "", "-n", "--index", "refunded", path)
	if code != 0 || built != plain {
		t.Fatalf("--index: code %d, output differs", code)
	}
	dir, _ := grepIndexDir()
	entries, _ := os.ReadDir(dir)
	indexes := 0
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".idx") {
			indexes++
		}
	}
	if indexes != 1 {
		t.Fatalf("%d index files in %s", indexes, dir)
	}
	code, indexed, _ := grepCommand(t, "", "-n", "--verify-index", "refunded", path)
	if code != 0 || indexed != plain {
		t.Fatalf("indexed: code %d, output differs", code)
	}
	// -l은 첫 일치에서 멈추므로 전체 읽기와 건수가 다르다. 그래도 올바른 index를 지우면 안 된다.
	if code, listed, _ := grepCommand(t, "", "-l", "--verify-index", "refunded", path); code != 0 || listed != path+"\n" {
		t.Fatalf("-l with --verify-index: code %d output %q", code, listed)
	}
	if entries, _ := os.ReadDir(dir); len(entries) == 0 {
		t.Fatal("-l with --verify-index removed the index")
	}
	code, errors, _ := grepCommand(t, "", "-n", "--verify-index", "--level", "error", "Db.java:3", path)
	code2, errorsPlain, _ := grepCommand(t, "", "-n", "--no-index", "--level", "error", "Db.java:3", path)
	if code != 0 || code2 != 0 || errors != errorsPlain || errors == "" {
		t.Fatalf("level with index: %d %d, same %v", code, code2, errors == errorsPlain)
	}
	// 파일이 늘어나면 index 밖도 읽고 index를 늘린다.
	grown := append(bytes.Clone(data), grepLevelLog(5000, start.Add(20*time.Hour), 18)...)
	if err := os.WriteFile(path, grown, 0o600); err != nil {
		t.Fatal(err)
	}
	code, after, _ := grepCommand(t, "", "-n", "--verify-index", "refunded", path)
	code2, afterPlain, _ := grepCommand(t, "", "-n", "--no-index", "refunded", path)
	if code != 0 || code2 != 0 || after != afterPlain || after == plain {
		t.Fatalf("grown: %d %d same %v", code, code2, after == afterPlain)
	}
}

// 모든 결과에는 index를 썼는지 말하는 hint가 있어야 한다. index 없이 나온 결과를 index를 거친 것으로 오해하지 않게 한다.
func TestGrepHintsAlwaysStateTheIndex(t *testing.T) {
	for outcome := grepIndexOutcomeNone; outcome <= grepIndexOutcomeNotBuilt; outcome++ {
		hints := &grepHints{reports: []grepFileReport{{path: "app.log", size: 1 << 30, index: outcome, blocks: 3815, blocksRead: 26, bytesRead: 29 << 20, indexBytes: 30 << 20, built: 3 * time.Second, reason: "first block changed", lastRead: 46 << 20}}}
		var out bytes.Buffer
		hints.render(&out, false)
		text := out.String()
		if !strings.HasPrefix(text, "hint: ") || !strings.Contains(strings.ToLower(text), "index") {
			t.Errorf("outcome %d: %q", outcome, text)
		}
		if strings.Contains(text, "%!") {
			t.Errorf("outcome %d has a format error: %q", outcome, text)
		}
	}
	hints := &grepHints{skippedOld: []string{"a.log", "b.log"}, binary: []string{"core"}, reports: []grepFileReport{{path: "x.log", index: grepIndexOutcomeSmall, skipped: 3 << 30, bytesRead: 2 << 20, counted: 32000}}}
	var out bytes.Buffer
	hints.render(&out, false)
	for _, want := range []string{"a.log, b.log", "core", "--since", "-n", "64.0 MB"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("hints miss %q:\n%s", want, out.String())
		}
	}
}

func TestGrepJobsAreCapped(t *testing.T) {
	options, _, err := parseGrepOptions([]string{"--jobs", "100000", "x", "/dev/null"}, io.Discard, time.Now())
	if err != nil || options.jobs != grepMaxJobs {
		t.Fatalf("jobs %d err %v", options.jobs, err)
	}
	if _, _, err := parseGrepOptions([]string{"--jobs", "-1", "x", "/dev/null"}, io.Discard, time.Now()); err == nil {
		t.Fatal("a negative --jobs must be a usage error")
	}
}

// --last는 끝에서 읽지만 -n이 있으면 줄 번호도 낸다. 그 번호는 처음부터 줄바꿈을 세어 얻는다.
func TestGrepCommandLastPrintsLineNumbers(t *testing.T) {
	dir := grepFixtureDir(t)
	code, stdout, _ := grepCommand(t, "", "-n", "--last", "2", "users", filepath.Join(dir, "access.log"))
	if code != 0 || !strings.HasPrefix(stdout, "4:198.51.100.4") || !strings.Contains(stdout, "\n6:192.0.2.77") {
		t.Fatalf("-n --last 2:\n%s", stdout)
	}
}

// gzip 꼬리가 잘린 파일은 마지막 줄을 낸 뒤라도 오류로 끝나야 한다. 성공으로 끝나면 잘린 입력을 완전한 결과로 믿게 된다.
func TestGrepCommandReportsATruncatedGzip(t *testing.T) {
	var zipped bytes.Buffer
	writer := gzip.NewWriter(&zipped)
	writer.Write([]byte("alpha\nbeta"))
	writer.Close()
	path := filepath.Join(t.TempDir(), "cut.log.gz")
	if err := os.WriteFile(path, zipped.Bytes()[:zipped.Len()-8], 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := grepCommand(t, "", "beta", path)
	if code != 2 || !strings.Contains(stderr, "cut.log.gz") || stdout != "beta\n" {
		t.Fatalf("truncated gzip: code %d stdout %q stderr %q", code, stdout, stderr)
	}
}

func TestGrepLargeFileParallelOutputEqualsSequential(t *testing.T) {
	path := filepath.Join(t.TempDir(), "access.log")
	var buffer bytes.Buffer
	for index := 0; buffer.Len() < grepParallelMinSize+grepParallelSpan*3; index++ {
		fmt.Fprintf(&buffer, "10.0.0.%d - - [27/Oct/2026:10:%02d:%02d +0900] \"GET /api/orders/%d HTTP/1.1\" %d 512\n", index%256, index/60%60, index%60, index, []int{200, 200, 404, 503}[index%4])
		if index%100000 == 7 {
			buffer.WriteString("Cancel order=41 timeout\n")
		}
	}
	if err := os.WriteFile(path, buffer.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"order=41"},
		{"-n", "order=41"},
		{"-C", "2", "-n", "order=41"},
		{"-l", "order=41"},
		{"-i", "cancel ORDER"},
		{"-E", `orders/[0-9]+99 HTTP`},
		{"--status", "5xx", "/api/orders/12345"},
	} {
		args = append(append([]string{"--no-index"}, args...), path)
		// CPU가 하나인 환경에서도 두 번째 검색이 병렬 경로를 지나도록 worker를 여럿 둔다.
		previous := runtime.GOMAXPROCS(1)
		wantCode, want, wantErr := grepCommand(t, "", args...)
		runtime.GOMAXPROCS(max(previous, 4))
		code, got, stderr := grepCommand(t, "", args...)
		runtime.GOMAXPROCS(previous)
		if code != wantCode || got != want || stderr != wantErr || want == "" {
			t.Fatalf("%v: code %d/%d, %d/%d bytes, stderr %q/%q", args, code, wantCode, len(got), len(want), stderr, wantErr)
		}
	}
}

func TestGrepContextPrintsEveryLineBefore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	content := "l1\nl2\nl3\nl4 hit\nl5\nl6\nl7\nl8 hit\nl9\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		context string
		want    string
	}{
		{"2", "2-l2\n3-l3\n4:l4 hit\n5-l5\n6-l6\n7-l7\n8:l8 hit\n9-l9\n"},
		{"3", "1-l1\n2-l2\n3-l3\n4:l4 hit\n5-l5\n6-l6\n7-l7\n8:l8 hit\n9-l9\n"},
		{"1", "3-l3\n4:l4 hit\n5-l5\n--\n7-l7\n8:l8 hit\n9-l9\n"},
	} {
		if code, got, _ := grepCommand(t, "", "-n", "-C", tc.context, "hit", path); code != 0 || got != tc.want {
			t.Fatalf("file -C %s: code %d\n%s", tc.context, code, got)
		}
		if code, got, _ := grepCommand(t, content, "-n", "-C", tc.context, "hit"); code != 0 || got != tc.want {
			t.Fatalf("stdin -C %s: code %d\n%s", tc.context, code, got)
		}
	}
}

func TestGrepLogFilesParallelKeepsSequentialOutputAndHints(t *testing.T) {
	dir := t.TempDir()
	for index := range 40 {
		var content strings.Builder
		for line := range 50 + index {
			if (line+index)%9 == 0 {
				fmt.Fprintf(&content, "2026-10-27T10:%02d:00Z ERROR order=%d failed\n", line%60, index)
			} else {
				fmt.Fprintf(&content, "2026-10-27T10:%02d:00Z INFO ok %d\n", line%60, line)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("app-%02d.log", index)), []byte(content.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "app-20.bin"), []byte("order=1\x00binary"), 0o600); err != nil {
		t.Fatal(err)
	}
	// grepIndexMinSize 이상인 파일은 worker가 맡지 않고 순서가 되면 직접 찾는다.
	var large bytes.Buffer
	for index := 0; large.Len() < grepIndexMinSize; index++ {
		fmt.Fprintf(&large, "2026-10-27T11:%02d:00Z INFO large line %d\n", index%60, index)
		if index%200000 == 3 {
			fmt.Fprintf(&large, "2026-10-27T11:%02d:00Z ERROR order=%d failed in large\n", index%60, index)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "app-25.log"), large.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	writer.Write([]byte("2026-10-27T10:00:00Z ERROR order=7 in gz\n"))
	writer.Close()
	if err := os.WriteFile(filepath.Join(dir, "app-30.log.gz"), compressed.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"order="}, {"-n", "-C", "1", "failed"}, {"-l", "ERROR"}, {"--level", "error", "-i", "ORDER"}, {"--last", "2", "order="}} {
		options, paths, err := parseGrepOptions(append(append([]string{"--no-index"}, args...), dir), io.Discard, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		targets, directories, _ := grepTargets(paths)
		matcher, err := newGrepMatcher(options.pattern, options.regex, options.ignoreCase, nil)
		if err != nil {
			t.Fatal(err)
		}
		newPrinter := func(out *bytes.Buffer) *grepPrinter {
			return &grepPrinter{out: bufio.NewWriter(out), showPath: len(targets) > 1 || directories > 0, numbers: options.numbers, context: options.context}
		}
		var want bytes.Buffer
		printer, wantHints := newPrinter(&want), &grepHints{options: options}
		for _, path := range targets {
			if _, err := grepSearchFile(path, options, matcher, &grepBuffers{}, printer, wantHints); err != nil {
				t.Fatal(err)
			}
		}
		printer.out.Flush()
		var got bytes.Buffer
		printer, gotHints := newPrinter(&got), &grepHints{options: options}
		// CPU가 하나인 환경에서도 worker를 여럿 둔다.
		previous := runtime.GOMAXPROCS(max(runtime.GOMAXPROCS(0), 4))
		_, failed := grepSearchFiles(targets, options, matcher, printer, &grepBuffers{}, gotHints, io.Discard)
		runtime.GOMAXPROCS(previous)
		printer.out.Flush()
		if failed || got.String() != want.String() || want.Len() == 0 {
			t.Fatalf("%v: failed %v\ngot:\n%s\nwant:\n%s", args, failed, got.String(), want.String())
		}
		if fmt.Sprint(gotHints.binary, gotHints.skippedOld) != fmt.Sprint(wantHints.binary, wantHints.skippedOld) || len(gotHints.reports) != len(wantHints.reports) {
			t.Fatalf("%v: hints %v %v %d, want %v %v %d", args, gotHints.binary, gotHints.skippedOld, len(gotHints.reports), wantHints.binary, wantHints.skippedOld, len(wantHints.reports))
		}
		for index := range wantHints.reports {
			if gotHints.reports[index].path != wantHints.reports[index].path {
				t.Fatalf("%v: report %d is %s, want %s", args, index, gotHints.reports[index].path, wantHints.reports[index].path)
			}
		}
	}
}

func TestGrepStdinMatchesFileSearch(t *testing.T) {
	var content strings.Builder
	for index := range 3000 {
		level := []string{"INFO", "WARN", "ERROR"}[index%3]
		fmt.Fprintf(&content, "2026-10-27T10:%02d:%02d Z %s request %d status=%d\n", index/60%60, index%60, level, index, []int{200, 404, 503}[index%3])
		if index%250 == 0 {
			content.WriteString("\tat stack line Cancel\r\n")
		}
	}
	content.WriteString("last line without newline cancel")
	path := filepath.Join(t.TempDir(), "app.log")
	if err := os.WriteFile(path, []byte(content.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"cancel"}, {"-n", "request 1"}, {"-l", "status=503"}, {"-i", "CANCEL"}, {"-E", "request [0-9]+7 status"}, {"-n", "--level", "error", "request"}, {"--level", "warn", "-E", "status=(404|503)"}} {
		fileCode, fromFile, _ := grepCommand(t, "", append(append([]string{"--no-index"}, args...), path)...)
		stdinCode, fromStdin, _ := grepCommand(t, content.String(), args...)
		// -l은 파일 경로와 stdin 이름을 내므로 무엇이 나왔는지만 비교한다.
		if args[0] == "-l" {
			fromFile, fromStdin = fmt.Sprint(fromFile != ""), fmt.Sprint(fromStdin != "")
		}
		if fileCode != stdinCode || fromFile != fromStdin || fromFile == "" || fromFile == "false" {
			t.Fatalf("%v: file %d %q, stdin %d %q", args, fileCode, fromFile, stdinCode, fromStdin)
		}
	}
}

type grepErrorAfter struct {
	data []byte
	err  error
}

func (reader *grepErrorAfter) Read(buffer []byte) (int, error) {
	if len(reader.data) == 0 {
		return 0, reader.err
	}
	count := copy(buffer, reader.data[:min(len(reader.data), 1000)])
	reader.data = reader.data[count:]
	return count, nil
}

type grepEndless struct{}

func (grepEndless) Read(buffer []byte) (int, error) {
	for index := range buffer {
		buffer[index] = 'x'
	}
	return len(buffer), nil
}

func TestGrepReadAheadKeepsBytesErrorsAndStops(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789abcdef\n"), grepReadAheadChunk/8)
	ahead := newGrepReadAhead(bytes.NewReader(data))
	got, err := io.ReadAll(ahead)
	ahead.Close()
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("read %d of %d bytes, err %v", len(got), len(data), err)
	}
	broken := errors.New("broken gzip")
	ahead = newGrepReadAhead(&grepErrorAfter{data: data, err: broken})
	got, err = io.ReadAll(ahead)
	ahead.Close()
	if !errors.Is(err, broken) || !bytes.Equal(got, data) {
		t.Fatalf("read %d of %d bytes, err %v, want %v", len(got), len(data), err, broken)
	}
	// 대기열이 가득 차 읽는 goroutine이 보내기를 기다리는 동안 닫아도 끝나야 한다. 끝없는 입력이라 끝까지 읽어서는
	// 끝나지 않는다.
	ahead = newGrepReadAhead(grepEndless{})
	ahead.Read(make([]byte, 10))
	for len(ahead.chunks) < grepReadAheadDepth {
		time.Sleep(time.Millisecond)
	}
	done := make(chan struct{})
	go func() {
		ahead.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return")
	}
}

func TestGrepGzipMatchesFileSearch(t *testing.T) {
	var content bytes.Buffer
	for index := 0; content.Len() < 3*grepReadAheadChunk; index++ {
		fmt.Fprintf(&content, "2026-10-27T10:%02d:00Z INFO request %d done\n", index%60, index)
		if index%5000 == 7 {
			fmt.Fprintf(&content, "2026-10-27T10:%02d:00Z ERROR order=%d failed\n", index%60, index)
		}
	}
	dir := t.TempDir()
	plain := filepath.Join(dir, "app.log")
	if err := os.WriteFile(plain, content.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	var zipped bytes.Buffer
	writer := gzip.NewWriter(&zipped)
	writer.Write(content.Bytes())
	writer.Close()
	compressed := filepath.Join(dir, "app.log.gz")
	if err := os.WriteFile(compressed, zipped.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"order="}, {"-n", "failed"}, {"-l", "ERROR"}, {"-C", "1", "order=7"}, {"--last", "2", "order="}} {
		wantCode, want, _ := grepCommand(t, "", append(append([]string{"--no-index"}, args...), plain)...)
		gotCode, got, stderr := grepCommand(t, "", append(append([]string{"--no-index"}, args...), compressed)...)
		if args[0] == "-l" {
			want = strings.ReplaceAll(want, plain, compressed)
		}
		if gotCode != wantCode || got != want || stderr != "" || want == "" {
			t.Fatalf("%v: code %d/%d stderr %q\ngot %q\nwant %q", args, gotCode, wantCode, stderr, got, want)
		}
	}
}

func TestGrepSearchFileSkipsVanishedFile(t *testing.T) {
	options, _, err := parseGrepOptions([]string{"--code", "needle"}, io.Discard, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	matcher, err := newGrepMatcher(options.pattern, options.regex, options.ignoreCase, nil)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	printer := &grepPrinter{out: bufio.NewWriter(&out), showPath: true}
	found, err := grepSearchFile(filepath.Join(t.TempDir(), "gone"), options, matcher, &grepBuffers{}, printer, &grepHints{options: options})
	if found || err != nil {
		t.Fatalf("found %v, err %v", found, err)
	}
}

// sysfs 파일은 크기를 4096으로 알리지만 내용은 그보다 짧다.
func TestGrepSearchFileReadsSysfsFile(t *testing.T) {
	const path = "/sys/devices/system/cpu/online"
	content, err := os.ReadFile(path)
	if err != nil {
		t.Skip(err)
	}
	if info, err := os.Stat(path); err != nil || info.Size() <= int64(len(content)) {
		t.Skipf("%s의 크기가 내용보다 크지 않다", path)
	}
	for _, args := range [][]string{{"--code"}, {"--no-index"}} {
		code, stdout, stderr := grepCommand(t, "", append(args, strings.TrimSpace(string(content)), path)...)
		if code != 0 || stderr != "" || !strings.Contains(stdout, strings.TrimSpace(string(content))) {
			t.Fatalf("%v: code %d stdout %q stderr %q", args, code, stdout, stderr)
		}
	}
}

// grepSemanticSearch는 뜻 구역만 찾는다. edc search --meaning과 같다.
func grepSemanticSearch(options searchOptions, input io.Reader, terminal bool, stdout, stderr io.Writer) int {
	options.meaning = true
	return runSearchSections(options, input, terminal, stdout, stderr)
}

// grepSemanticStubInstalled는 모델이 설치된 것으로 본다. grepSemanticEnsure를 바꿔 끼운 시험이 키워드 순위로 빠지지 않게 한다.
func grepSemanticStubInstalled(t *testing.T) {
	t.Helper()
	old := grepSemanticInstalled
	t.Cleanup(func() { grepSemanticInstalled = old })
	grepSemanticInstalled = func() bool { return true }
}
