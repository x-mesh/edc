package edc

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type catTestRun struct {
	stdout, stderr bytes.Buffer
	ok             bool
}

func runCatTest(t *testing.T, output catOutput, options catOptions, paths ...string) *catTestRun {
	t.Helper()
	run := &catTestRun{}
	writer := bufio.NewWriter(&run.stdout)
	output.stdout, output.stderr = writer, &run.stderr
	run.ok = catPaths(&output, paths, options)
	if err := writer.Flush(); err != nil {
		t.Fatal(err)
	}
	return run
}

func writeCatFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// pipe에서는 위치 줄, 색, escape 제거가 없어야 `edc cat a b > out`이 원본을 이어 붙인 파일이 된다.
func TestCatPipeWritesBytesUnchanged(t *testing.T) {
	files := map[string]string{".env": "A=1\r\nB=\x1b[31m2", "blob.bin": "a\x00b", "note.txt": "last line"}
	root := writeCatFiles(t, files)
	run := runCatTest(t, catOutput{}, catOptions{}, filepath.Join(root, ".env"), filepath.Join(root, "blob.bin"), filepath.Join(root, "note.txt"))
	if want := files[".env"] + files["blob.bin"] + files["note.txt"]; !run.ok || run.stdout.String() != want {
		t.Fatalf("ok=%v stdout=%q, want %q", run.ok, run.stdout.String(), want)
	}
}

// 터미널에서는 NO_COLOR여도 위치 줄로 파일을 구분하고, 내용의 escape를 지우며 tab을 4칸 경계에 맞춘다.
func TestCatTerminalWritesPathLinesWithoutColor(t *testing.T) {
	root := writeCatFiles(t, map[string]string{".env": "A=1\nB=\x1b[31mred\x1b[0m\tx", "empty.txt": "", "note.txt": "text\n"})
	env, empty, note := filepath.Join(root, ".env"), filepath.Join(root, "empty.txt"), filepath.Join(root, "note.txt")
	run := runCatTest(t, catOutput{terminal: true}, catOptions{}, env, empty, note)
	want := "==> " + env + " (dotenv · 20 B)\nA=1\nB=red   x\n\n==> " + empty + " (0 B)\n\n==> " + note + " (5 B)\ntext\n"
	if !run.ok || run.stdout.String() != want {
		t.Fatalf("ok=%v stdout:\n%q\nwant:\n%q", run.ok, run.stdout.String(), want)
	}
}

func TestCatTerminalColorsConfigFiles(t *testing.T) {
	root := writeCatFiles(t, map[string]string{"app.toml": "# note\n[owner]\nname = \"Tom\"\nage = 3\n"})
	path := filepath.Join(root, "app.toml")
	run := runCatTest(t, catOutput{terminal: true, color: true}, catOptions{}, path)
	want := richDim("==>") + " " + richBold(path) + richDim(" (toml · 36 B)") + "\n" +
		richDim("# note") + "\n" +
		richPaint("[owner]", richMagenta, true) + "\n" +
		richPaint("name", richCyan, false) + " = " + richPaint(`"Tom"`, richGreen, false) + "\n" +
		richPaint("age", richCyan, false) + " = " + richPaint("3", richYellow, false) + "\n"
	if run.stdout.String() != want {
		t.Fatalf("stdout:\n%q\nwant:\n%q", run.stdout.String(), want)
	}
}

func TestCatTerminalOmitsBinaryContent(t *testing.T) {
	root := writeCatFiles(t, map[string]string{"blob.bin": "ab\x00cd"})
	path := filepath.Join(root, "blob.bin")
	run := runCatTest(t, catOutput{terminal: true}, catOptions{}, path)
	if want := "==> " + path + " (binary · 5 B · " + T("cat.binary_omitted") + ")\n"; !run.ok || run.stdout.String() != want {
		t.Fatalf("ok=%v stdout=%q, want %q", run.ok, run.stdout.String(), want)
	}
}

func TestCatDirectoryFiles(t *testing.T) {
	root := writeCatFiles(t, map[string]string{
		".env": "A=1\n", ".gitignore": "ignored.txt\n", "b.txt": "b\n", "a.txt": "a\n", "ignored.txt": "i\n",
		"sub/c.txt": "c\n", "sub/.hidden": "h\n", ".git/config": "[core]\n",
	})
	if err := os.Symlink(filepath.Join(root, "sub", "c.txt"), filepath.Join(root, "link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "missing"), filepath.Join(root, "broken.txt")); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name    string
		options catOptions
		want    []string
	}{
		{"direct files, with the file a symlink names", catOptions{}, []string{"a.txt", "b.txt", "ignored.txt", "link.txt"}},
		{"hidden files", catOptions{hidden: true}, []string{".env", ".gitignore", "a.txt", "b.txt", "ignored.txt", "link.txt"}},
		{"recursive applies .gitignore", catOptions{recursive: true}, []string{"a.txt", "b.txt", "sub/c.txt"}},
		{"recursive with hidden files", catOptions{recursive: true, hidden: true}, []string{".env", ".gitignore", "a.txt", "b.txt", "sub/.hidden", "sub/c.txt"}},
		{"recursive without .gitignore", catOptions{recursive: true, noIgnore: true}, []string{"a.txt", "b.txt", "ignored.txt", "sub/c.txt"}},
	} {
		files, problems := catDirectoryFiles(root, test.options)
		if len(problems) > 0 {
			t.Errorf("%s: problems %v", test.name, problems)
		}
		var got []string
		for _, file := range files {
			relative, err := filepath.Rel(root, file)
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, filepath.ToSlash(relative))
		}
		if strings.Join(got, " ") != strings.Join(test.want, " ") {
			t.Errorf("%s:\n got %v\nwant %v", test.name, got, test.want)
		}
	}
}

func TestCatDirectoryWithoutFilesSaysHowToIncludeMore(t *testing.T) {
	root := writeCatFiles(t, map[string]string{".env": "A=1\n", "sub/c.txt": "c\n"})
	run := runCatTest(t, catOutput{terminal: true}, catOptions{}, root)
	if want := T("cat.no_files", root) + "\n"; !run.ok || run.stdout.Len() != 0 || run.stderr.String() != want {
		t.Fatalf("ok=%v stdout=%q stderr=%q, want stderr %q", run.ok, run.stdout.String(), run.stderr.String(), want)
	}
}

// 디렉터리에서 읽은 파일 이름이 stderr로 나가므로, 이름에 든 escape가 터미널을 움직이면 안 된다.
func TestCatProblemLinesHoldNoEscape(t *testing.T) {
	root := writeCatFiles(t, map[string]string{"a\x1b[2Jb.bin": "s3cr3t\n"})
	run := runCatTest(t, catOutput{terminal: true, mask: true}, catOptions{}, root)
	if run.ok || strings.Contains(run.stderr.String(), "\x1b") || !strings.Contains(run.stderr.String(), "ab.bin") {
		t.Fatalf("ok=%v stderr=%q", run.ok, run.stderr.String())
	}
}

func TestCatMissingFileFailsAndKeepsGoing(t *testing.T) {
	root := writeCatFiles(t, map[string]string{"note.txt": "text\n"})
	run := runCatTest(t, catOutput{}, catOptions{}, filepath.Join(root, "missing"), filepath.Join(root, "note.txt"))
	if run.ok || run.stdout.String() != "text\n" || !strings.Contains(run.stderr.String(), "missing") {
		t.Fatalf("ok=%v stdout=%q stderr=%q", run.ok, run.stdout.String(), run.stderr.String())
	}
}

// --mask는 pipe에서도 값을 가리고, 가리지 않는 부분의 바이트와 줄 끝은 그대로 둔다.
func TestCatMaskHidesValuesInAPipe(t *testing.T) {
	root := writeCatFiles(t, map[string]string{".env": "# note\r\nTOKEN=s3cr3t\r\nKEY=\"s3cr3t\ns3cr3t=\"\tx"})
	run := runCatTest(t, catOutput{mask: true}, catOptions{}, filepath.Join(root, ".env"))
	want := "# note\r\nTOKEN=" + catMaskText + "\r\nKEY=" + catMaskText + "\n" + catMaskText
	if !run.ok || run.stdout.String() != want {
		t.Fatalf("ok=%v stdout=%q, want %q", run.ok, run.stdout.String(), want)
	}
}

// 형식을 모르는 파일은 어디가 값인지 알 수 없다. 가리지 못한 채 내보내면 --mask를 준 뜻과 어긋난다.
func TestCatMaskSkipsFilesItCannotMask(t *testing.T) {
	root := writeCatFiles(t, map[string]string{"id_rsa": "s3cr3t\n", "blob.json": "{\"a\": \"s3cr3t\x00\"}", "app.json": "{\"a\": \"s3cr3t\"}\n"})
	key, blob, app := filepath.Join(root, "id_rsa"), filepath.Join(root, "blob.json"), filepath.Join(root, "app.json")
	for _, terminal := range []bool{false, true} {
		run := runCatTest(t, catOutput{terminal: terminal, mask: true}, catOptions{}, key, blob, app)
		if run.ok || strings.Contains(run.stdout.String(), "s3cr3t") || !strings.Contains(run.stdout.String(), `{"a": `+catMaskText+"}") {
			t.Errorf("terminal=%v ok=%v stdout=%q", terminal, run.ok, run.stdout.String())
		}
		if want := T("cat.mask_unsupported", key) + "\n" + T("cat.mask_unsupported", blob) + "\n"; run.stderr.String() != want {
			t.Errorf("terminal=%v stderr=%q, want %q", terminal, run.stderr.String(), want)
		}
	}
}

func TestCatNumbersRestartInEachFile(t *testing.T) {
	root := writeCatFiles(t, map[string]string{"a.txt": "one\ntwo\n", ".env": "A=1"})
	text, env := filepath.Join(root, "a.txt"), filepath.Join(root, ".env")
	terminal := runCatTest(t, catOutput{terminal: true, numbers: true}, catOptions{}, text, env)
	if want := "==> " + text + " (8 B)\n   1  one\n   2  two\n\n==> " + env + " (dotenv · 3 B)\n   1  A=1\n"; terminal.stdout.String() != want {
		t.Errorf("terminal:\n%q\nwant:\n%q", terminal.stdout.String(), want)
	}
	colored := runCatTest(t, catOutput{terminal: true, color: true, numbers: true}, catOptions{}, env)
	if want := richDim("   1") + "  " + richPaint("A", richCyan, false) + "=" + richPaint("1", richYellow, false) + "\n"; !strings.HasSuffix(colored.stdout.String(), "\n"+want) {
		t.Errorf("colored: %q, want the suffix %q", colored.stdout.String(), want)
	}
	pipe := runCatTest(t, catOutput{numbers: true}, catOptions{}, text, env)
	if want := "     1\tone\n     2\ttwo\n     1\tA=1"; pipe.stdout.String() != want {
		t.Errorf("pipe: %q, want %q", pipe.stdout.String(), want)
	}
}

func TestCatReadsStdin(t *testing.T) {
	const content = "token: s3cr3t # note\nport: 80\n"
	yaml, _ := catSyntaxNamed("yaml")
	bash, _ := catSyntaxNamed("bash")
	for _, test := range []struct {
		name   string
		output catOutput
		ok     bool
		want   string
	}{
		{"pipe", catOutput{}, true, content},
		{"terminal without a format", catOutput{terminal: true}, true, "==> stdin\n" + content},
		{"terminal with a format", catOutput{terminal: true, as: &yaml}, true, "==> stdin (yaml)\n" + content},
		{"mask with a format", catOutput{mask: true, as: &yaml}, true, "token: " + catMaskText + "\nport: " + catMaskText + "\n"},
		{"mask without a format", catOutput{mask: true}, false, ""},
		{"mask with a source code format", catOutput{mask: true, as: &bash}, false, ""},
		{"mask with a source code format in a terminal", catOutput{terminal: true, mask: true, as: &bash}, false, ""},
	} {
		test.output.stdin = strings.NewReader(content)
		run := runCatTest(t, test.output, catOptions{}, catStdinName)
		if run.ok != test.ok || run.stdout.String() != test.want {
			t.Errorf("%s: ok=%v stdout=%q, want ok=%v stdout=%q", test.name, run.ok, run.stdout.String(), test.ok, test.want)
		}
		if !test.ok && run.stderr.String() != T("cat.mask_unsupported", catStdinTitle)+"\n" {
			t.Errorf("%s: stderr=%q", test.name, run.stderr.String())
		}
	}
}

// --as는 파일 이름으로 정한 형식보다 먼저다.
func TestCatAsOverridesTheFileName(t *testing.T) {
	root := writeCatFiles(t, map[string]string{"settings": "A=1\n"})
	path := filepath.Join(root, "settings")
	env, _ := catSyntaxNamed("dotenv")
	run := runCatTest(t, catOutput{terminal: true, as: &env}, catOptions{}, path)
	if want := "==> " + path + " (dotenv · 4 B)\nA=1\n"; run.stdout.String() != want {
		t.Fatalf("stdout=%q, want %q", run.stdout.String(), want)
	}
}

// 소스 코드는 --mask가 가릴 수 없다. 색을 입히는 lexer가 생겼다고 값을 가린 것처럼 내보내면 안 된다.
func TestCatMaskSkipsSourceCode(t *testing.T) {
	root := writeCatFiles(t, map[string]string{"deploy.sh": "export TOKEN=s3cr3t # s3cr3t\n"})
	path := filepath.Join(root, "deploy.sh")
	for _, output := range []catOutput{{mask: true}, {terminal: true, mask: true}, {terminal: true, color: true, mask: true}} {
		run := runCatTest(t, output, catOptions{}, path)
		if run.ok || run.stdout.Len() != 0 || run.stderr.String() != T("cat.mask_unsupported", path)+"\n" {
			t.Errorf("terminal=%v color=%v: ok=%v stdout=%q stderr=%q", output.terminal, output.color, run.ok, run.stdout.String(), run.stderr.String())
		}
	}
}

func TestCatPagerCommand(t *testing.T) {
	for _, test := range []struct {
		term  string
		value string
		set   bool
		want  string
	}{
		{"xterm-256color", "", false, "less"},
		{"xterm-256color", "", true, ""},
		{"xterm-256color", " cat ", true, ""},
		{"xterm-256color", "less -S", true, "less -S"},
		{"dumb", "", false, ""},
		{"", "less -S", true, ""},
	} {
		got := catPagerCommand(func(name string) (string, bool) {
			if name == "TERM" {
				return test.term, test.term != ""
			}
			return test.value, test.set
		})
		if got != test.want {
			t.Errorf("TERM=%q PAGER=%q set=%v: %q, want %q", test.term, test.value, test.set, got, test.want)
		}
	}
}

// 쓰다가 실패하면 남은 파일을 읽지 않는다. pager를 일찍 닫았을 때 큰 디렉터리를 끝까지 읽지 않게 한다.
func TestCatStopsAfterAWriteFails(t *testing.T) {
	root := writeCatFiles(t, map[string]string{"a.txt": "a\n", "b.txt": "b\n"})
	var stderr bytes.Buffer
	output := &catOutput{stdout: bufio.NewWriterSize(catFailingWriter{}, 16), stderr: &stderr, terminal: true}
	if !catPaths(output, []string{filepath.Join(root, "a.txt"), filepath.Join(root, "b.txt")}, catOptions{}) {
		t.Error("a write failure is not a problem with a file")
	}
	if output.failed == nil || output.shown != 1 || stderr.Len() != 0 {
		t.Fatalf("failed=%v shown=%d stderr=%q", output.failed, output.shown, stderr.String())
	}
}

type catFailingWriter struct{}

func (catFailingWriter) Write([]byte) (int, error) { return 0, syscall.EPIPE }

// 줄바꿈이 없는 큰 입력은 catLineLimit씩 나누어 낸다. 번호는 줄의 처음에만 붙고, 가리기는 값의 끝을 모르므로 멈춘다.
func TestCatSplitsALineLongerThanTheLimit(t *testing.T) {
	long := strings.Repeat("x", 2*catLineLimit+10)
	root := writeCatFiles(t, map[string]string{"min.txt": long + "\nnext\n", ".env": "TOKEN=" + long + "\n"})
	pipe := runCatTest(t, catOutput{numbers: true}, catOptions{}, filepath.Join(root, "min.txt"))
	if want := "     1\t" + long + "\n     2\tnext\n"; !pipe.ok || pipe.stdout.String() != want {
		t.Errorf("pipe: ok=%v, %d bytes, stderr %q", pipe.ok, pipe.stdout.Len(), pipe.stderr.String())
	}
	terminal := runCatTest(t, catOutput{terminal: true, numbers: true}, catOptions{}, filepath.Join(root, "min.txt"))
	if want := "   1  " + long + "\n   2  next\n"; !terminal.ok || !strings.HasSuffix(terminal.stdout.String(), want) {
		t.Errorf("terminal: ok=%v, %d bytes, stderr %q", terminal.ok, terminal.stdout.Len(), terminal.stderr.String())
	}
	masked := runCatTest(t, catOutput{mask: true}, catOptions{}, filepath.Join(root, ".env"))
	if masked.ok || strings.Contains(masked.stdout.String(), "xxxx") || !strings.Contains(masked.stderr.String(), "cannot be masked") {
		t.Errorf("mask: ok=%v, stdout %q, stderr %q", masked.ok, masked.stdout.String(), masked.stderr.String())
	}
}

// 터미널에서는 마지막 줄에 줄바꿈이 없어도 줄을 끝낸다. 길이가 catLineLimit의 배수여서 나누어 읽은 조각으로 끝나는 줄도
// 같다. 터미널이 아니면 원본에 없는 줄바꿈을 붙이지 않는다.
func TestCatTerminalEndsALastLineThatWasCut(t *testing.T) {
	long := strings.Repeat("x", 2*catLineLimit)
	root := writeCatFiles(t, map[string]string{"min.txt": long, "next.txt": "next\n"})
	terminal := runCatTest(t, catOutput{terminal: true}, catOptions{}, filepath.Join(root, "min.txt"), filepath.Join(root, "next.txt"))
	if !terminal.ok || !strings.Contains(terminal.stdout.String(), long+"\n\n==> ") {
		t.Errorf("terminal: ok=%v, the next path line does not start on its own line, stderr %q", terminal.ok, terminal.stderr.String())
	}
	pipe := runCatTest(t, catOutput{numbers: true, color: true}, catOptions{}, filepath.Join(root, "min.txt"))
	if want := "     1\t" + long; !pipe.ok || pipe.stdout.String() != want {
		t.Errorf("pipe: ok=%v, %d bytes, want %d, stderr %q", pipe.ok, pipe.stdout.Len(), len(want), pipe.stderr.String())
	}
}

// pipe의 -n은 cat -n과 같은 byte를 쓴다. 줄 끝의 \r과 빈 줄은 그대로 두고, 읽기 buffer보다 긴 줄에는 번호를 한 번만
// 붙이며, 일곱 자리 번호는 여섯 칸을 넘어 그대로 쓴다.
func TestCatPipeNumbersMatchCatN(t *testing.T) {
	long := strings.Repeat("y", 200<<10)
	text := "one\r\n\r\n" + long + "\n" + strings.Repeat("\n", 999_997) + "last"
	root := writeCatFiles(t, map[string]string{"app.log": text})
	pipe := runCatTest(t, catOutput{numbers: true}, catOptions{}, filepath.Join(root, "app.log"))
	got := pipe.stdout.String()
	head := "     1\tone\r\n     2\t\r\n     3\t" + long + "\n     4\t\n"
	if !pipe.ok || !strings.HasPrefix(got, head) || !strings.HasSuffix(got, "999999\t\n1000000\t\n1000001\tlast") {
		t.Fatalf("ok=%v, %d bytes, stderr %q", pipe.ok, len(got), pipe.stderr.String())
	}
	if lines := strings.Count(got, "\n"); lines != 1_000_000 {
		t.Fatalf("%d lines, want 1000000", lines)
	}
}

type catSyncBuffer struct {
	lock   sync.Mutex
	buffer bytes.Buffer
}

func (buffer *catSyncBuffer) Write(data []byte) (int, error) {
	buffer.lock.Lock()
	defer buffer.lock.Unlock()
	return buffer.buffer.Write(data)
}

func (buffer *catSyncBuffer) String() string {
	buffer.lock.Lock()
	defer buffer.lock.Unlock()
	return buffer.buffer.String()
}

// pipe의 -n은 줄이 끝나지 않은 채 멈춘 입력도 cat -n처럼 받은 만큼 바로 낸다.
func TestCatPipeNumbersShowAnUnfinishedLine(t *testing.T) {
	reader, writer := io.Pipe()
	var stdout catSyncBuffer
	output := catOutput{numbers: true, stdout: bufio.NewWriter(&stdout), stderr: io.Discard}
	done := make(chan bool, 1)
	go func() { done <- output.content("-", "", reader, -1) }()
	if _, err := writer.Write([]byte("line one\npartial")); err != nil {
		t.Fatal(err)
	}
	want := "     1\tline one\n     2\tpartial"
	for deadline := time.Now().Add(5 * time.Second); stdout.String() != want; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("stdout = %q while the pipe stays open, want %q", stdout.String(), want)
		}
	}
	writer.Close()
	if !<-done || stdout.String() != want {
		t.Fatalf("after close: stdout %q", stdout.String())
	}
}

// pager가 edc보다 먼저 끝나면 그 뒤의 쓰기는 닫힌 pipe에 닿는다. 사용자가 pager를 닫은 것이라 EPIPE처럼 실패로 보지 않는다.
// 끝나지 않는 입력을 less로 보다가 q로 닫으면 이 경우가 된다.
func TestCatPagerEndingFirstIsNotAFailure(t *testing.T) {
	if _, err := exec.LookPath("true"); err != nil {
		t.Skip("true is not available")
	}
	pager := startCatPager("true")
	if pager == nil {
		t.Fatal("true did not start")
	}
	<-pager.exited
	output := &catOutput{stdout: bufio.NewWriter(pager.stdin), stderr: &pager.held, terminal: true}
	if !output.content(catStdinTitle, "", strings.NewReader("late line\n"), -1) {
		t.Error("a write failure is not a problem with the input")
	}
	if err := output.stdout.Flush(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("a write after the pager ended: %v, want os.ErrClosed", err)
	}
	if err := catFinish(output, pager); err != nil {
		t.Errorf("catFinish after the pager ended: %v, want no failure", err)
	}
	if err := catFinish(&catOutput{failed: syscall.EPIPE}, pager); err != nil {
		t.Errorf("catFinish with EPIPE from the pager: %v, want no failure", err)
	}
	if err := catFinish(&catOutput{failed: io.ErrShortWrite}, pager); err == nil {
		t.Error("catFinish forgave a write error that the pager did not cause")
	}
	if err := catFinish(&catOutput{failed: os.ErrClosed}, nil); err == nil {
		t.Error("catFinish forgave a closed stdout without a pager")
	}
}

// TestCatPagerHelper는 아래 시험이 띄우는 process다. pager가 떠 있는 동안 받은 Ctrl-C로는 죽지 않고, pager가 끝난 뒤의
// Ctrl-C로는 죽어야 한다.
func TestCatPagerHelper(t *testing.T) {
	if os.Getenv("EDC_CAT_PAGER_HELPER") != "1" {
		t.Skip("helper process for TestCatPagerIgnoresCtrlCOnlyWhileItRuns")
	}
	pager := startCatPager("sleep 30")
	if pager == nil {
		t.Fatal("sleep did not start")
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if err := pager.command.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-pager.exited
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	t.Fatal("Ctrl-C after the pager ended did not stop the process")
}

// pager가 떠 있는 동안에만 Ctrl-C를 무시한다. 끝나지 않는 입력을 읽다가 pager가 닫혀도 Ctrl-C로 edc를 멈출 수 있다.
func TestCatPagerIgnoresCtrlCOnlyWhileItRuns(t *testing.T) {
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("sleep is not available")
	}
	helper := exec.Command(os.Args[0], "-test.run=^TestCatPagerHelper$")
	helper.Env = append(os.Environ(), "EDC_CAT_PAGER_HELPER=1")
	output, err := helper.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("helper: %v\n%s", err, output)
	}
	if status, ok := exit.Sys().(syscall.WaitStatus); !ok || !status.Signaled() || status.Signal() != syscall.SIGINT {
		t.Fatalf("helper did not end by SIGINT: %v\n%s", err, output)
	}
}
