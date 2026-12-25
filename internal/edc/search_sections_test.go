package edc

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func searchSectionsTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range map[string]string{
		".git/HEAD":         "ref: refs/heads/main\n",
		".gitignore":        "build/\n",
		"src/token.go":      "package src\n\n// ValidateToken checks the token.\nfunc ValidateToken() {}\n",
		"src/token_test.go": "package src\n\nfunc TestValidateToken() { ValidateToken() }\n",
		"src/other.go":      "package src\n\nfunc Other() { ValidateToken() }\n",
		"build/token.go":    "package build\nfunc ValidateToken() {}\n",
		".hid/token.go":     "package hid\nfunc ValidateToken() {}\n",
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
	return root
}

func searchKeywordOnly(t *testing.T) {
	t.Helper()
	old := grepSemanticInstalled
	t.Cleanup(func() { grepSemanticInstalled = old })
	grepSemanticInstalled = func() bool { return false }
}

// 구역을 고르지 않으면 이름, 글자, 뜻을 한 번에 찾아 구역 제목 아래에 보인다. 결과가 없는 구역은 쓰지 않는다.
func TestSearchShowsEverySectionWithoutAScopeFlag(t *testing.T) {
	searchSectionsTree(t)
	searchKeywordOnly(t)
	code, out, stderr := searchCommand(t, "", "ValidateToken")
	if code != 0 || !strings.Contains(stderr, T("grep.search.note.keyword")) {
		t.Fatalf("code %d stderr %q", code, stderr)
	}
	for _, want := range []string{T("grep.search.text") + " · 4", "  src/token.go:4: func ValidateToken() {}", T("grep.search.meaning_keyword")} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, T("grep.search.names")+" ·") || strings.Contains(out, "build/") || strings.Contains(out, ".hid/") {
		t.Errorf("an empty section or an excluded path is shown:\n%s", out)
	}
	code, out, _ = searchCommand(t, "", "token")
	if code != 0 || !strings.Contains(out, T("grep.search.names")+" · 3") || !strings.Contains(out, "  src/token.go\n") || !strings.Contains(out, "  .hid/token.go\n") {
		t.Fatalf("names: code %d\n%s", code, out)
	}
	// 구역마다 -m개까지만 보이고 자른 수를 제목에 적는다.
	code, out, _ = searchCommand(t, "", "-m", "2", "ValidateToken")
	if code != 0 || !strings.Contains(out, T("grep.search.text")+" · "+T("grep.search.cut", 2, 4)) {
		t.Fatalf("cut: code %d\n%s", code, out)
	}
	if code, out, stderr = searchCommand(t, "", "no_such_word_zz"); code != 1 || out != "" || !strings.Contains(stderr, T("grep.note.both", 1, 2)) {
		t.Fatalf("none: code %d out %q stderr %q", code, out, stderr)
	}
}

// 구역 하나만 고르면 edc find와 edc grep --code의 출력과 같고, -m을 줄 때만 자른다.
func TestSearchSingleSectionMatchesFindAndGrep(t *testing.T) {
	searchSectionsTree(t)
	code, out, stderr := searchCommand(t, "", "--name", "token")
	var listed strings.Builder
	if find := runFindWith([]string{"token", "."}, testFindEnv(&listed, &strings.Builder{})); code != 0 || find != 0 || out != listed.String() || stderr != "" {
		t.Fatalf("name: code %d find %d\nsearch %q\nfind %q\nstderr %q", code, find, out, listed.String(), stderr)
	}
	code, out, stderr = searchCommand(t, "", "--text", "ValidateToken", ".")
	grepCode, grepOut, _ := grepCommand(t, "", "--code", "ValidateToken", ".")
	if code != 0 || grepCode != 0 || out != grepOut || strings.Count(out, "\n") != 4 || stderr != "" {
		t.Fatalf("text: code %d grep %d\nsearch %q\ngrep %q\nstderr %q", code, grepCode, out, grepOut, stderr)
	}
	for _, args := range [][]string{{"--text", "-i", "validatetoken"}, {"--text", "-E", "Validate[A-Z]oken\\("}, {"--text", "--hidden", "--no-ignore", "ValidateToken"}} {
		code, out, _ = searchCommand(t, "", args...)
		grepCode, grepOut, _ = grepCommand(t, "", append([]string{"--code"}, args[1:]...)...)
		if code != 0 || code != grepCode || out != grepOut {
			t.Errorf("%v: code %d grep %d\nsearch %q\ngrep %q", args, code, grepCode, out, grepOut)
		}
	}
	code, out, stderr = searchCommand(t, "", "--text", "-m", "1", "ValidateToken")
	if code != 0 || strings.Count(out, "\n") != 1 || !strings.Contains(stderr, T("grep.search.note.cut", 1, 4)) {
		t.Fatalf("text -m: code %d out %q stderr %q", code, out, stderr)
	}
	code, out, stderr = searchCommand(t, "", "--name", "-m", "1", "token")
	if code != 0 || strings.Count(out, "\n") != 1 || !strings.Contains(stderr, T("grep.search.note.cut", 1, 3)) {
		t.Fatalf("name -m: code %d out %q stderr %q", code, out, stderr)
	}
	// 단어 수 한도는 뜻 구역의 것이다.
	long := strings.Repeat("term ", 33)
	if code, _, _ = searchCommand(t, "", "--text", long); code != 1 {
		t.Fatalf("a long query with --text: code %d", code)
	}
	if code, _, _ = searchCommand(t, "", "--meaning", long); code != 2 {
		t.Fatalf("a long query with --meaning: code %d", code)
	}
}

// JSON은 기존 필드를 그대로 두고 이름과 글자 구역을 더한다.
func TestSearchJSONKeepsResultsAndAddsSections(t *testing.T) {
	searchSectionsTree(t)
	searchKeywordOnly(t)
	code, out, stderr := searchCommand(t, "", "--json", "-m", "2", "ValidateToken", ".")
	if code != 0 || stderr != "" {
		t.Fatalf("code %d stderr %q", code, stderr)
	}
	var output grepSearchOutput
	if err := json.Unmarshal([]byte(out), &output); err != nil {
		t.Fatal(err)
	}
	if output.SchemaVersion != 1 || output.Method != "keyword" || output.Query != "ValidateToken" || !output.Complete || len(output.Scopes) != 1 ||
		len(output.Results) != 2 || output.Results[0].Start == 0 || output.Results[0].Snippet == "" {
		t.Fatalf("the old fields changed: %s", out)
	}
	if output.NamesTotal == nil || *output.NamesTotal != 0 || output.Names == nil || !strings.Contains(out, `"names":[]`) ||
		output.TextTotal == nil || *output.TextTotal != 4 || output.Text == nil || len(*output.Text) != 2 {
		t.Fatalf("sections: %s", out)
	}
	if first := (*output.Text)[0]; first.Path != "src/other.go" || first.Line != 3 || !strings.Contains(first.Text, "ValidateToken") {
		t.Fatalf("text: %s", out)
	}
	if output.MeaningComplete == nil || !*output.MeaningComplete {
		t.Fatalf("meaning_complete: %s", out)
	}
	// 구역 하나만 고르면 다른 구역의 필드는 없다.
	_, out, _ = searchCommand(t, "", "--json", "--name", "token")
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["text_total"]; ok || string(raw["results"]) != "[]" || string(raw["names_total"]) != "3" || string(raw["method"]) != `"none"` {
		t.Fatalf("name only: %s", out)
	}
	if _, ok := raw["meaning_complete"]; ok {
		t.Fatalf("name only has meaning_complete: %s", out)
	} // 구역 하나만 고르면 JSON도 -m을 줄 때만 자른다.
	for i := 0; i < 12; i++ {
		if err := os.WriteFile(filepath.Join("src", fmt.Sprintf("many%02d.go", i)), []byte("package src\n// manyword\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"--json", "--name", "many"}, {"--json", "--text", "manyword"}} {
		_, out, _ = searchCommand(t, "", args...)
		var whole grepSearchOutput
		if err := json.Unmarshal([]byte(out), &whole); err != nil {
			t.Fatalf("%v: %v: %s", args, err, out)
		}
		names, text := 0, 0
		if whole.Names != nil {
			names = len(*whole.Names)
		}
		if whole.Text != nil {
			text = len(*whole.Text)
		}
		if names+text != 12 {
			t.Fatalf("%v: %d names and %d text entries, want 12: %s", args, names, text, out)
		}
	}
	_, out, _ = searchCommand(t, "", "--json", "--name", "-m", "3", "many")
	var cut grepSearchOutput
	if err := json.Unmarshal([]byte(out), &cut); err != nil || len(*cut.Names) != 3 || *cut.NamesTotal != 12 {
		t.Fatalf("-m 3: %v: %s", err, out)
	}
}

// 구역을 고르지 않았을 때 뜻 구역이 한도에서 멈춰도 이름과 글자 결과는 온전하다. 알리기만 하고 실패로 끝내지 않는다.
// --meaning으로 직접 고르면 예전처럼 2다.
func TestSearchKeepsNamesAndTextWhenMeaningStopsAtItsLimit(t *testing.T) {
	root := t.TempDir()
	half := strings.Repeat("x\n", grepAskMaxChunks/2*grepAskChunkLines)
	for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(half), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "needle.go"), []byte("package needle\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	searchKeywordOnly(t)
	code, out, stderr := searchCommand(t, "", "--json", "needle")
	var output grepSearchOutput
	if err := json.Unmarshal([]byte(out), &output); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if code != 0 || output.Complete || output.MeaningComplete == nil || *output.MeaningComplete || *output.NamesTotal != 1 || *output.TextTotal != 1 ||
		!strings.Contains(stderr, T("grep.ask.budget")) {
		t.Fatalf("code %d output %s stderr %q", code, out, stderr)
	}
	grepSemanticStubInstalled(t)
	oldEnsure := grepSemanticEnsure
	t.Cleanup(func() { grepSemanticEnsure = oldEnsure })
	grepSemanticEnsure = func(io.Reader, bool, bool, io.Writer) error { return nil }
	if code, _, _ = searchCommand(t, "", "--meaning", "needle"); code != 2 {
		t.Fatalf("--meaning at the limit: code %d", code)
	}
}

// --yes는 모델을 내려받아도 된다는 뜻이므로 키워드 순위로 내려가지 않고 모델 확인으로 간다.
func TestSearchYesReachesTheModelWithoutMeaning(t *testing.T) {
	searchSectionsTree(t)
	searchKeywordOnly(t)
	oldEnsure := grepSemanticEnsure
	t.Cleanup(func() { grepSemanticEnsure = oldEnsure })
	var yes []bool
	grepSemanticEnsure = func(_ io.Reader, _, allowed bool, _ io.Writer) error {
		yes = append(yes, allowed)
		return errors.New("stop")
	}
	if code, _, _ := searchCommand(t, "", "--yes", "ValidateToken"); code != 2 || len(yes) != 1 || !yes[0] {
		t.Fatalf("--yes: code %d calls %v", code, yes)
	}
	yes = nil
	if code, _, _ := searchCommand(t, "", "ValidateToken"); code != 0 || len(yes) != 0 {
		t.Fatalf("default: code %d calls %v", code, yes)
	}
}

// 아무 일도 하지 않는 옵션 조합은 받지 않는다.
func TestSearchRejectsOptionsThatDoNothing(t *testing.T) {
	searchSectionsTree(t)
	for _, args := range [][]string{{"-i", "token"}, {"-E", "--name", "token"}, {"--hidden", "--name", "token"}, {"--hidden", "--meaning", "token"}, {"--no-ignore", "--meaning", "token"}} {
		if code, out, stderr := searchCommand(t, "", args...); code != 2 || out != "" || !strings.Contains(stderr, T("grep.search.error.unused_option")) {
			t.Errorf("%v: code %d out %q stderr %q", args, code, out, stderr)
		}
	}
	searchKeywordOnly(t)
	for _, args := range [][]string{{"--hidden", "ValidateToken"}, {"--no-ignore", "--name", "token"}, {"--no-ignore", "ValidateToken"}} {
		if code, _, stderr := searchCommand(t, "", args...); code != 0 {
			t.Errorf("%v: code %d stderr %q", args, code, stderr)
		}
	}
}

// 모델이 있으면 뜻 구역은 임베딩과 키워드를 함께 쓴다. --meaning은 모델이 없어도 키워드로 내려가지 않는다.
func TestSearchMeaningUsesTheModelWhenInstalled(t *testing.T) {
	searchSectionsTree(t)
	grepSemanticTestSetup(t)
	code, out, stderr := searchCommand(t, "", "--json", "ValidateToken", ".")
	var output grepSearchOutput
	if err := json.Unmarshal([]byte(out), &output); err != nil {
		t.Fatalf("%v: %s %s", err, out, stderr)
	}
	if code != 0 || output.Method != "semantic+keyword" || len(output.Results) == 0 || strings.Contains(stderr, T("grep.search.note.keyword")) {
		t.Fatalf("code %d method %q results %d stderr %q", code, output.Method, len(output.Results), stderr)
	}
}

type searchFullWriter struct{}

func (searchFullWriter) Write([]byte) (int, error) { return 0, errors.New("no space left on device") }

// 결과를 다 쓰지 못했으면 찾았더라도 성공이 아니다.
func TestSearchTextReportsAFailedWrite(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("needle\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"--text", "needle", root}, {"--text", "-m", "5", "needle", root}} {
		var stderr strings.Builder
		if code := runSearchWithInput(args, strings.NewReader(""), false, searchFullWriter{}, &stderr); code != 2 || !strings.Contains(stderr.String(), "no space left") {
			t.Errorf("%v: code %d stderr %q", args, code, stderr.String())
		}
	}
}
