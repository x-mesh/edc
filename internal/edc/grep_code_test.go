package edc

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

func TestGrepCodeAndFileSearch(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		".gitignore":         "ignored/\n*.gen\n!keep.gen\n",
		"src/.gitignore":     "secret.go\n",
		"src/auth.go":        "package src\nfunc AuthToken() {}\n",
		"src/secret.go":      "AuthToken secret\n",
		"src/a.gen":          "AuthToken generated\n",
		"src/keep.gen":       "AuthToken kept\n",
		"ignored/auth.go":    "AuthToken ignored\n",
		".hidden/auth.go":    "AuthToken hidden\n",
		"src/a[.txt":         "bracket\n",
		"ignored/.gitignore": "drop.go\n",
		"ignored/drop.go":    "AuthToken dropped\n",
		"ignored/a.gen":      "AuthToken generated in ignored\n",
		// edc grep -f는 edc find의 탐색을 쓰고, find는 git 작업 트리 안에서만 .gitignore를 적용한다.
		".git/HEAD": "ref: refs/heads/main\n",
	}
	for name, content := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		args         []string
		want, absent []string
	}{
		{[]string{"--code", "AuthToken", root}, []string{"src/auth.go:2:", "src/keep.gen:1:"}, []string{"secret.go", "a.gen", "ignored/", ".hidden/"}},
		{[]string{"--code", "--hidden", "--no-ignore", "AuthToken", root}, []string{"secret.go", "a.gen", "ignored/", ".hidden/"}, nil},
		{[]string{"--files", "auth", root}, []string{"src/auth.go", ".hidden/auth.go"}, []string{"ignored/"}},
		{[]string{"--files", "-E", "-i", "AUTH\\.GO$", root}, []string{"src/auth.go", ".hidden/auth.go"}, []string{"ignored/"}},
		{[]string{"--files", "--no-ignore", "auth", root}, []string{"src/auth.go", "ignored/auth.go", ".hidden/auth.go"}, []string{".git/"}},
		// 글자 그대로 맞춘다. 정규식 문자가 든 이름도 찾는다.
		{[]string{"--files", "[", root}, []string{"src/a[.txt"}, []string{"auth.go"}},
		// 이름으로 준 제외 디렉터리 안에서는 그 디렉터리의 .gitignore만 따른다.
		{[]string{"--code", "AuthToken", filepath.Join(root, "ignored")}, []string{"ignored/auth.go:1:", "ignored/a.gen:1:"}, []string{"ignored/drop.go"}},
		{[]string{"--files", "auth", filepath.Join(root, "ignored")}, []string{"ignored/auth.go"}, nil},
		{[]string{"--code", "AuthToken", filepath.Join(root, "ignored")}, []string{"ignored/auth.go:1:"}, nil},
		{[]string{"--code", "-l", "AuthToken", root}, []string{"src/auth.go\n"}, []string{"src/auth.go:2:"}},
	} {
		code, out, err := grepCommand(t, "", tc.args...)
		if code != 0 {
			t.Fatalf("%v: code %d stderr %s", tc.args, code, err)
		}
		for _, want := range tc.want {
			if !strings.Contains(out, filepath.FromSlash(want)) {
				t.Errorf("%v missing %q: %s", tc.args, want, out)
			}
		}
		for _, absent := range tc.absent {
			if strings.Contains(out, filepath.FromSlash(absent)) {
				t.Errorf("%v includes %q: %s", tc.args, absent, out)
			}
		}
	}
	for _, args := range [][]string{{"--files", "--code", "auth", root}, {"--files", "-l", "auth", root}, {"--code", "--index", "auth", root}, {"--files", "-E", "[", root}} {
		code, _, _ := grepCommand(t, "", args...)
		if code != 2 {
			t.Errorf("%v: code %d", args, code)
		}
	}
}

func TestGrepCodeReadsParentIgnoreAndCurrentContents(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{".git", "src"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("src/skip.go\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"keep.go", "skip.go"} {
		if err := os.WriteFile(filepath.Join(root, "src", name), []byte("first\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	code, out, err := grepCommand(t, "", "--code", "first", filepath.Join(root, "src"))
	if code != 0 || strings.Contains(out, "skip.go") {
		t.Fatalf("code %d out %q err %q", code, out, err)
	}
	if err := os.WriteFile(filepath.Join(root, "src", "keep.go"), []byte("second\n"), 0600); err != nil {
		t.Fatal(err)
	}
	code, out, err = grepCommand(t, "", "--code", "second", filepath.Join(root, "src"))
	if code != 0 || !strings.Contains(out, "keep.go:1:second") {
		t.Fatalf("code %d out %q err %q", code, out, err)
	}
}

func TestGrepCodeOptionsAreCompleted(t *testing.T) {
	for name, script := range map[string]string{"bash": bashCompletion, "zsh": zshCompletion} {
		for _, option := range []string{"--code", "--files", "--hidden", "--no-ignore"} {
			if !strings.Contains(script, option) {
				t.Errorf("%s completion missing %s", name, option)
			}
		}
	}
}

func TestGrepSelectsModeFromInputAndArguments(t *testing.T) {
	for _, tc := range []struct {
		args                  []string
		terminal, code, files bool
		paths                 int
	}{
		{[]string{"needle"}, true, true, false, 0},
		{[]string{"-i", "needle"}, true, true, false, 0},
		{[]string{"-f", "needle"}, true, false, true, 0},
		{[]string{"--files", "needle"}, false, false, true, 0},
		{[]string{"needle"}, false, false, false, 0},
		{[]string{"needle", "."}, true, false, false, 1},
		{[]string{"needle", "app.log"}, true, false, false, 1},
		{[]string{"--level", "error", "needle"}, true, false, false, 0},
		{[]string{"--no-index", "needle"}, true, false, false, 0},
		{[]string{"--code", "needle", "."}, false, true, false, 1},
	} {
		opts, paths, err := parseGrepOptionsForInput(tc.args, io.Discard, time.Now(), tc.terminal)
		if err != nil || opts.codeMode != tc.code || opts.pathMode != tc.files || len(paths) != tc.paths {
			t.Errorf("args=%v terminal=%t: opts=%+v paths=%v err=%v", tc.args, tc.terminal, opts, paths, err)
		}
	}
	code, out, err := grepCommand(t, "needle from stdin\n", "needle")
	if code != 0 || out != "needle from stdin\n" {
		t.Fatalf("stdin: %d %q %q", code, out, err)
	}
}

func TestGrepFilePathHighlightsOnlyMatchingRelativePart(t *testing.T) {
	root := filepath.Join(t.TempDir(), "auth-root")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args                  []string
		relative, highlighted string
	}{
		{[]string{"-f", "auth"}, "src/auth.go", "auth"},
		{[]string{"-f", "-i", "auth"}, "AUTH.go", "AUTH"},
		{[]string{"-f", "-E", "[a-z]+\\.go$"}, "src/auth.go", "auth.go"},
		{[]string{"-f", "-i", "K"}, "K.go", "K"},
	} {
		options, _, err := parseGrepOptions(tc.args, io.Discard, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		matcher, err := newGrepPathMatcher(options, []string{root})
		if err != nil {
			t.Fatal(err)
		}
		path := root + "/" + tc.relative
		if plain := findHighlight(path, matcher, false); plain != path {
			t.Fatalf("plain %q != %q", plain, path)
		}
		colored := findHighlight(path, matcher, true)
		// 시작 디렉터리 이름의 auth는 칠하지 않는다.
		if ansi.Strip(colored) != path || strings.Count(colored, richPaint(tc.highlighted, richRed, true)) != 1 {
			t.Errorf("%v: %q", tc.args, colored)
		}
	}
	options, _, err := parseGrepOptions([]string{"-f", "auth-root"}, io.Discard, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	matcher, err := newGrepPathMatcher(options, []string{root})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := matcher.score(root+"/src/main.go", findBase(root+"/src/main.go")); ok {
		t.Fatal("the name of the start directory matched")
	}
	// 파일을 직접 주면 이름만 본다.
	file, err := newGrepPathMatcher(options, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := file.score(root+"/main.go", findBase(root+"/main.go")); ok {
		t.Fatal("the directory of a named file matched")
	}
}

// 제외 규칙이나 숨김 규칙이 뺀 항목이 있고 결과가 없으면, 터미널이 아니어도 그 사실을 알린다.
func TestGrepCodeAndFilesReportIgnoredPathsWithoutAMatch(t *testing.T) {
	root := t.TempDir()
	for name, content := range map[string]string{
		".gitignore":    "build/\n",
		".git/HEAD":     "ref: refs/heads/main\n",
		"build/out.txt": "needle\n",
		".hid/h.txt":    "needle\n",
		"src/a.go":      "package src\n",
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	code, out, stderr := grepCommand(t, "", "--code", "needle", root)
	if code != 1 || out != "" || stderr != T("grep.note.both", 1, 2)+"\n" {
		t.Fatalf("code: %d %q %q", code, out, stderr)
	}
	code, out, stderr = grepCommand(t, "", "--code", "package", root)
	if code != 0 || stderr != "" {
		t.Fatalf("a match must not add a note off a terminal: %d %q %q", code, out, stderr)
	}
	code, out, stderr = grepCommand(t, "", "-f", "out.txt", root)
	if code != 1 || out != "" || !strings.Contains(stderr, T("find.note.ignored", 1)) {
		t.Fatalf("files: %d %q %q", code, out, stderr)
	}
	// 시작 경로가 하나라도 없으면 grep의 종료 코드는 2다.
	if code, out, _ = grepCommand(t, "", "-f", "a.go", root, filepath.Join(root, "missing")); code != 2 || !strings.Contains(out, "a.go") {
		t.Fatalf("missing path: %d %q", code, out)
	}
}

// 터미널, /dev/null, 닫힌 stdin만 입력이 없는 것이다. 소켓으로 받은 로그를 버리고 현재 디렉터리를 찾지 않는다.
func TestGrepNoInputIsOnlyATerminalNullOrAClosedStdin(t *testing.T) {
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	file, err := os.Create(filepath.Join(t.TempDir(), "stdin"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	socket := os.NewFile(uintptr(pair[0]), "socket")
	defer socket.Close()
	defer syscall.Close(pair[1])
	closed, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	// /dev/zero는 문자 장치지만 읽을 데이터가 있다.
	zero, err := os.Open("/dev/zero")
	if err != nil {
		t.Fatal(err)
	}
	defer zero.Close()
	for name, tc := range map[string]struct {
		stdin *os.File
		want  bool
	}{"null": {null, true}, "closed": {closed, true}, "pipe": {reader, false}, "file": {file, false}, "socket": {socket, false}, "zero": {zero, false}} {
		if got := grepNoInput(tc.stdin); got != tc.want {
			t.Errorf("%s: no input = %t, want %t", name, got, tc.want)
		}
	}
}

func TestGrepCodeHonorsIgnoreForUncleanRoots(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{".git", "src/node_modules"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("node_modules/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"src/keep.go", "src/node_modules/skip.go"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("needle\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	src := filepath.Join(root, "src")
	for _, path := range []string{src, src + "/", root + "/./src", root + "//src/"} {
		code, out, err := grepCommand(t, "", "--code", "needle", path)
		if code != 0 || !strings.Contains(out, "keep.go") || strings.Contains(out, "skip.go") {
			t.Fatalf("%s: code %d out %q err %q", path, code, out, err)
		}
	}
}

func TestSearchLifecycleWordsDispatchInAnyPosition(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"index", "init", "--yes"}, "init --yes"},
		{[]string{"--yes", "index", "init"}, "init --yes"},
		{[]string{"index", "init", "--yes", "dir"}, "init --yes dir"},
		{[]string{"model", "clear", "dir"}, "model-clear dir"},
		{[]string{"init", "src"}, ""},
		{[]string{"status", "src"}, ""},
		{[]string{"clear", "src"}, ""},
		{[]string{"model", "src"}, ""},
		{[]string{"needle", "index", "clear", "src"}, ""},
		{[]string{"needle", "model", "clear", "src"}, ""},
		{[]string{"--", "status", "src"}, ""},
	} {
		action, rest, ok := searchLifecycleArgs(tc.args)
		got := append([]string{action}, rest...)
		if ok != (tc.want != "") || strings.Join(got, " ") != tc.want {
			t.Fatalf("%v: got %v %t", tc.args, got, ok)
		}
	}
}

func TestSearchBareLifecycleWordPrintsUsageInsteadOfSearching(t *testing.T) {
	oldEnsure := grepSemanticEnsure
	oldInstalled := grepSemanticInstalled
	t.Cleanup(func() { grepSemanticEnsure, grepSemanticInstalled = oldEnsure, oldInstalled })
	grepSemanticInstalled = func() bool { return true }
	searched := false
	grepSemanticEnsure = func(io.Reader, bool, bool, io.Writer) error {
		searched = true
		return errors.New("stop")
	}
	for _, tc := range []struct {
		args  []string
		usage string
	}{
		{[]string{"model"}, "edc search model clear"},
		{[]string{"--json", "model"}, "edc search model clear"},
		{[]string{"index"}, "edc search index init|status|files|clear [directory]"},
		{[]string{"-m", "5", "index", "--yes"}, "edc search index init|status|files|clear [directory]"},
	} {
		searched = false
		code, _, stderr := searchCommand(t, "", tc.args...)
		if code != 2 || searched || !strings.Contains(stderr, T("cli.usage", tc.usage)) {
			t.Fatalf("%v: code %d searched %t stderr %q", tc.args, code, searched, stderr)
		}
	}
	dir := t.TempDir()
	for _, args := range [][]string{{"--", "model"}, {"model", dir}, {"index", dir}} {
		searched = false
		searchCommand(t, "", args...)
		if !searched {
			t.Fatalf("%v: query was not searched", args)
		}
	}
	// 이름이나 글자만 찾을 때는 임베딩이 시작되지 않으므로 그 단어를 그대로 찾는다.
	if err := os.WriteFile(filepath.Join(dir, "model.go"), []byte("package index\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	for _, args := range [][]string{{"--name", "model"}, {"--text", "index"}, {"--name=true", "model"}, {"--text=true", "index"}} {
		searched = false
		code, out, stderr := searchCommand(t, "", args...)
		if code != 0 || searched || !strings.Contains(out, "model.go") {
			t.Fatalf("%v: code %d searched %t out %q stderr %q", args, code, searched, out, stderr)
		}
	}
}

func TestGrepCodeParallelSearchKeepsSequentialOutput(t *testing.T) {
	root := t.TempDir()
	for index := range 120 {
		dir := filepath.Join(root, fmt.Sprintf("d%d", index%7))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		var content strings.Builder
		// 일부 파일은 표본보다 커서 파일에서 다시 읽는 길도 지난다.
		lines := 5 + index%11
		if index%17 == 0 {
			lines = grepSampleSize / 10
		}
		for line := range lines {
			if (line+index)%4 == 0 {
				fmt.Fprintf(&content, "line %d Needle %d\n", line, index)
			} else {
				fmt.Fprintf(&content, "line %d plain\n", line)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%03d.go", index)), []byte(content.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"--code", "Needle"},
		{"--code", "-C", "1", "Needle"},
		{"--code", "-l", "Needle"},
		{"--code", "-i", "needle"},
		{"--code", "-E", "Needle [0-9]+5$"},
		// 겹치는 경로 인자로 같은 파일이 두 번 들어와도 두 번 낸다.
		{"--code", "Needle", filepath.Join(root, "d0", "f000.go")},
	} {
		args = append(args, root)
		options, paths, err := parseGrepOptions(args, io.Discard, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		targets, _, _ := grepCodeTargets(paths, options)
		matcher, err := newGrepMatcher(options.pattern, options.regex, options.ignoreCase, nil)
		if err != nil {
			t.Fatal(err)
		}
		var want bytes.Buffer
		printer := &grepPrinter{out: bufio.NewWriter(&want), showPath: true, numbers: options.numbers, context: options.context}
		for _, path := range targets {
			if _, err := grepSearchFile(path, options, matcher, &grepBuffers{}, printer, &grepHints{options: options}); err != nil {
				t.Fatal(err)
			}
		}
		printer.out.Flush()
		// CPU가 하나인 환경에서도 병렬 경로를 지나도록 worker를 여럿 둔다.
		previous := runtime.GOMAXPROCS(max(runtime.GOMAXPROCS(0), 4))
		code, got, stderr := grepCommand(t, "", args...)
		runtime.GOMAXPROCS(previous)
		if code != 0 || stderr != "" || got != want.String() || want.Len() == 0 {
			t.Fatalf("%v: code %d stderr %q\ngot:\n%s\nwant:\n%s", args, code, stderr, got, want.String())
		}
	}
}

func TestGrepCodeWalkBoundsGoroutines(t *testing.T) {
	root := t.TempDir()
	// 상위 goroutine은 하위 결과를 기다리는 동안 살아 있으므로, 깊은 사슬은 깊이만큼 goroutine을 쌓을 수 있다.
	dir := root
	for range 200 {
		dir = filepath.Join(dir, "d")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "leaf.go"), []byte("needle\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// 앞선 테스트가 남긴 goroutine도 runtime.NumGoroutine에 잡히므로, 스택에 탐색 함수가 있는 goroutine만 센다.
	walking := func(stacks []byte) int64 {
		count := int64(0)
		for _, stack := range bytes.Split(stacks, []byte("\n\ngoroutine ")) {
			if bytes.Contains(stack, []byte("(*grepCodeWalk).dir")) {
				count++
			}
		}
		return count
	}
	var peak atomic.Int64
	done := make(chan struct{})
	sampled := make(chan struct{})
	go func() {
		defer close(sampled)
		stacks := make([]byte, 8<<20)
		for {
			select {
			case <-done:
				return
			default:
				if count := walking(stacks[:runtime.Stack(stacks, true)]); count > peak.Load() {
					peak.Store(count)
				}
			}
		}
	}()
	files, _, problems := grepCodeTargets([]string{root}, grepOptions{})
	close(done)
	<-sampled
	if len(files) != 1 || len(problems) != 0 {
		t.Fatalf("files %v problems %v", files, problems)
	}
	// 탐색을 부른 이 goroutine도 스택에 탐색 함수가 있으므로 하나를 더한다.
	if limit := int64(1 + runtime.GOMAXPROCS(0)*grepCodeWalkSpawnPerCPU); peak.Load() > limit {
		t.Fatalf("walk ran %d goroutines, limit %d", peak.Load(), limit)
	}
}

// 디렉터리 하나에 항목이 많아도 stop이 켜지면 나머지를 읽지 않는다.
func TestGrepCodeWalkStopsInsideALargeDirectory(t *testing.T) {
	root := t.TempDir()
	const count = 3 * grepCodeReadEntries
	for i := range count {
		if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("f%05d", i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, allowed := range []int64{1, 2, 10} {
		var calls atomic.Int64
		files, _, problems := grepCodeTargets([]string{root}, grepOptions{stop: func() bool { return calls.Add(1) > allowed }})
		if len(files) > int(allowed) || len(problems) != 0 {
			t.Fatalf("allowed %d: %d files, problems %v", allowed, len(files), problems)
		}
	}
	files, _, problems := grepCodeTargets([]string{root}, grepOptions{stop: func() bool { return false }})
	whole, _, _ := grepCodeTargets([]string{root}, grepOptions{})
	if len(whole) != count || !slices.Equal(files, whole) || len(problems) != 0 {
		t.Fatalf("live stop changed the result: %d and %d files, problems %v", len(files), len(whole), problems)
	}
}

// 디렉터리 목록은 나눠 읽고 그 사이마다 stop을 본다. 반환된 파일 수만으로는 목록을 끝까지 읽고 버린 경우와 구분되지 않는다.
func TestGrepReadDirStopsBetweenReads(t *testing.T) {
	root := t.TempDir()
	const reads = 3
	for i := range reads * grepCodeReadEntries {
		if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("f%05d", i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for stopAt := 1; stopAt < reads; stopAt++ {
		calls := 0
		entries, err := grepReadDir(root, func() bool { calls++; return calls >= stopAt })
		if err != nil || len(entries) != 0 || calls != stopAt {
			t.Errorf("stop at read %d: %d entries, %d checks, error %v", stopAt, len(entries), calls, err)
		}
	}
	calls := 0
	entries, err := grepReadDir(root, func() bool { calls++; return false })
	if err != nil || len(entries) != reads*grepCodeReadEntries || calls < reads {
		t.Errorf("live stop: %d entries, %d checks, error %v", len(entries), calls, err)
	}
}
