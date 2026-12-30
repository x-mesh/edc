package edc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestFSWatchGlob(t *testing.T) {
	for _, test := range []struct {
		pattern, path string
		want          bool
	}{
		{"text.txt", "text.txt", true}, {"text.txt", "sub/text.txt", false},
		{"**/*.go", "main.go", true}, {"**/*.go", "src/sub/main.go", true},
		{"*.go", "src/main.go", false}, {"src/**/test?.[ch]", "src/test1.c", true},
		{"src/**/test?.[ch]", "src/a/b/test2.h", true}, {"src/**/test?.[ch]", "src/a/b/test22.h", false},
		{".git/**", ".git", true}, {".git/**", ".git/objects/x", true}, {"**", "a/b", true},
		{"**/node_modules/**", "node_modules", true}, {"**/node_modules/**", "web/node_modules/react/index.js", true},
		{"**/node_modules/**", "web/node_modules_old/x", false}, {"**/.git/**", "a/b.git/c", false},
		{"**/[ab]/**", "x/a/y", true}, {`**/\*/**`, "x/*/y", true}, {`**/\*/**`, `x/\*/y`, false},
	} {
		if err := validateFSWatchGlob(test.pattern); err != nil {
			t.Fatal(err)
		}
		if got := matchFSWatchGlob(test.pattern, test.path); got != test.want {
			t.Fatalf("%s %s = %v", test.pattern, test.path, got)
		}
	}
	for _, pattern := range []string{"", "/a", "../a", "a/../b", "a//b", "[", "a/"} {
		if err := validateFSWatchGlob(pattern); err == nil {
			t.Fatalf("invalid glob accepted: %q", pattern)
		}
	}
}

// -r은 --recursive의 짧은 이름이다. 위치와 값 형태가 달라도 같게 동작하고, 규칙 파일의 recursive보다 우선한다.
func TestFSWatchShortRecursiveFlagIsTheSameAsLong(t *testing.T) {
	root := t.TempDir()
	for _, test := range []struct {
		name string
		args []string
		want bool
	}{
		{"none", []string{root}, false},
		{"-r before the directory", []string{"-r", root}, true},
		{"-r after the directory", []string{root, "-r"}, true},
		{"--recursive", []string{root, "--recursive"}, true},
		{"-r with other flags", []string{"-r", "--event", "modify", root}, true},
		{"-r=false", []string{"-r=false", root}, false},
		{"-r=true", []string{"-r=true", root}, true},
	} {
		options, err := parseFSWatchOptions(test.args, io.Discard)
		if err != nil {
			t.Errorf("%s: %v", test.name, err)
			continue
		}
		if options.recursive != test.want {
			t.Errorf("%s: recursive = %t, want %t", test.name, options.recursive, test.want)
		}
	}
	// 규칙 파일이 recursive: false여도 명령줄의 -r이 이긴다. 반대로 -r=false는 recursive: true를 끈다.
	for _, test := range []struct {
		name, contents string
		args           []string
		want           bool
	}{
		{"-r over false", "directory: .\nrecursive: false\nrules:\n  - name: pull\n    events: [create]\n    match: text.txt\n    command: [git-kit, pull]\n    debounce: 0s\n    timeout: 2s\n", []string{"-r"}, true},
		{"-r=false over true", "directory: .\nrecursive: true\nrules:\n  - name: pull\n    events: [create]\n    match: text.txt\n    command: [git-kit, pull]\n    debounce: 0s\n    timeout: 2s\n", []string{"-r=false"}, false},
		{"file only", "directory: .\nrecursive: true\nrules:\n  - name: pull\n    events: [create]\n    match: text.txt\n    command: [git-kit, pull]\n    debounce: 0s\n    timeout: 2s\n", nil, true},
	} {
		config := filepath.Join(root, "watch.yaml")
		if err := os.WriteFile(config, []byte(test.contents), 0600); err != nil {
			t.Fatal(err)
		}
		options, err := parseFSWatchOptions(append([]string{root, "--rules", config}, test.args...), io.Discard)
		if err != nil {
			t.Errorf("%s: %v", test.name, err)
			continue
		}
		if options.recursive != test.want {
			t.Errorf("%s: recursive = %t, want %t", test.name, options.recursive, test.want)
		}
	}
}

func TestWatchFSHelpShowsTheShortRecursiveFlag(t *testing.T) {
	previous := currentLanguage()
	defer setLanguage(previous)
	for _, language := range []string{"en", "ko", "ja"} {
		setLanguage(language)
		var output bytes.Buffer
		printWatchSubcommandHelp(&output, "fs")
		if !strings.Contains(output.String(), "-r, --recursive") {
			t.Errorf("%s fs help lacks -r, --recursive:\n%s", language, output.String())
		}
	}
}

func TestFSWatchOptionsAndStrictRules(t *testing.T) {
	root := t.TempDir()
	config := filepath.Join(root, "watch.yaml")
	contents := "directory: .\nrecursive: true\nrules:\n  - name: pull\n    events: [create]\n    match: text.txt\n    command: [git-kit, pull]\n    debounce: 0s\n    timeout: 2s\n"
	if err := os.WriteFile(config, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	options, err := parseFSWatchOptions([]string{root, "--rules", config, "--recursive=false", "--exclude", "build/**"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	realRoot, _ := filepath.EvalSymlinks(root)
	if options.root != realRoot || options.recursive || len(options.rules) != 1 || options.rules[0].debounce != 0 || options.rules[0].timeout != 2*time.Second || options.rules[0].CWD != realRoot {
		t.Fatalf("options = %+v", options)
	}
	if len(options.exclude) != len(fsWatchDefaultExcludes)+1 || options.exclude[len(options.exclude)-1] != "build/**" {
		t.Fatalf("excludes = %v", options.exclude)
	}
	cli, err := parseFSWatchOptions([]string{root, "--event", "create", "--match", "text.txt", "--exec", "git-kit pull"}, io.Discard)
	if err != nil || len(cli.rules) != 1 || cli.rules[0].Command[2] != "git-kit pull" {
		t.Fatalf("CLI = %+v, %v", cli, err)
	}
	for _, args := range [][]string{
		{root, "--event", "read"}, {root, "--debounce=-1s"}, {root, "--timeout=0s"}, {root, "--duration=-1s"},
		{root, "--match", "["}, {root, "extra"}, {root, "--exec", "true", "--rules", config},
		{root, "--json", config, "--rules", config}, {root, "--wat"}, {root, "--exec"},
	} {
		if _, err := parseFSWatchOptions(args, io.Discard); err == nil {
			t.Fatalf("invalid args accepted: %v", args)
		}
	}
	alias := filepath.Join(root, "alias.yaml")
	if err := os.Symlink(config, alias); err != nil {
		t.Fatal(err)
	}
	if _, err := parseFSWatchOptions([]string{"--rules", config, "--json", alias}, io.Discard); err == nil {
		t.Fatal("rules file could be overwritten via symlink")
	}
	for _, invalid := range []string{
		"recursive: true\nrulez: []\n", "rules: []\n", contents + "---\nrules: []\n",
		"rules: [{command: echo}]\n", "rules: [{command: []}]\n",
		"rules: [{name: dup, command: [true]}, {name: dup, command: [true]}]\n",
		"rules: [{command: [true], events: [read]}]\n",
	} {
		if err := os.WriteFile(config, []byte(invalid), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := parseFSWatchOptions([]string{"--rules", config}, io.Discard); err == nil {
			t.Fatalf("invalid rules accepted: %s", invalid)
		}
	}
}

// fsWatchEventWait는 운영체제가 알리는 파일 이벤트를 기다리는 최대 시간이다. 패키지 전체 테스트가 함께 돌면 macOS FSEvents가 이벤트를
// 8초 넘게 늦게 보낸 적이 있다. 이벤트가 오면 바로 끝나므로 통과하는 테스트는 느려지지 않는다.
const fsWatchEventWait = 30 * time.Second

func fsWatchWaitEvent(t *testing.T, source fsWatchSource, kind, path string) {
	t.Helper()
	fsWatchWaitEvents(t, source, fsWatchEvent{Event: kind, Path: path})
}

// fsWatchWaitEvents는 want가 순서와 관계없이 모두 올 때까지 기다린다.
func fsWatchWaitEvents(t *testing.T, source fsWatchSource, want ...fsWatchEvent) {
	t.Helper()
	timer := time.NewTimer(fsWatchEventWait)
	defer timer.Stop()
	for {
		select {
		case event, ok := <-source.events:
			if !ok {
				t.Fatal("event source closed")
			}
			want = slices.DeleteFunc(want, func(wanted fsWatchEvent) bool { return event.Event == wanted.Event && event.Path == wanted.Path })
			if len(want) == 0 {
				return
			}
		case err := <-source.errors:
			t.Fatalf("watch error: %v", err)
		case <-timer.C:
			t.Fatalf("missing %s %s", want[0].Event, want[0].Path)
		}
	}
}

func TestFSWatchDefaultExcludesCanBeTurnedOff(t *testing.T) {
	root := t.TempDir()
	excluded := func(options fsWatchOptions, name string) bool {
		for _, pattern := range options.exclude {
			if matchFSWatchGlob(pattern, name) {
				return true
			}
		}
		return false
	}
	defaults, err := parseFSWatchOptions([]string{root}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".git", "app/.git/HEAD", "web/node_modules/react/index.js", "api/.venv/lib/site.py", "api/pkg/__pycache__/x.pyc"} {
		if !excluded(defaults, name) {
			t.Fatalf("default excludes miss %s", name)
		}
	}
	for _, name := range []string{"build/out.js", "dist/app", "src/main.go"} {
		if excluded(defaults, name) {
			t.Fatalf("default excludes hide %s", name)
		}
	}
	all, err := parseFSWatchOptions([]string{root, "--no-default-exclude", "--exclude", "build/**"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if excluded(all, "web/node_modules/react/index.js") || excluded(all, ".git/HEAD") || !excluded(all, "build/out.js") {
		t.Fatalf("excludes = %v", all.exclude)
	}
}

// fsWatchEachDriver는 이 OS에서 쓸 수 있는 감시 방식마다 test를 실행한다. auto가 고르는 방식만 시험하면 다른 방식이
// 시험되지 않는다.
func fsWatchEachDriver(t *testing.T, test func(t *testing.T, driver string)) {
	for _, driver := range fsWatchTestDrivers {
		t.Run(driver, func(t *testing.T) {
			fsWatchSkipUnavailableDriver(t, driver)
			test(t, driver)
		})
	}
}

func fsWatchTestSource(t *testing.T, root string, recursive bool, driver string) fsWatchSource {
	t.Helper()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	source, err := newFSWatchSource(fsWatchOptions{root: root, recursive: recursive, driver: driver, exclude: []string{".git/**"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(source.close)
	if driver != fsWatchDriverAuto && source.driver != driver {
		t.Fatalf("driver = %q, want %q", source.driver, driver)
	}
	return source
}

func TestFSWatchNativeFileLifecycle(t *testing.T) {
	fsWatchEachDriver(t, func(t *testing.T, driver string) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "existing.txt"), []byte("before"), 0600); err != nil {
			t.Fatal(err)
		}
		source := fsWatchTestSource(t, root, false, driver)
		file := filepath.Join(root, "text.txt")
		if err := os.WriteFile(file, []byte("created"), 0600); err != nil {
			t.Fatal(err)
		}
		fsWatchWaitEvent(t, source, "create", "text.txt")
		if err := os.WriteFile(file, []byte("changed"), 0600); err != nil {
			t.Fatal(err)
		}
		fsWatchWaitEvent(t, source, "modify", "text.txt")
		renamed := filepath.Join(root, "renamed.txt")
		if err := os.Rename(file, renamed); err != nil {
			t.Fatal(err)
		}
		// 새 이름의 create도 기다린다. FSEvents는 변경을 모아 보내므로, 그 전에 지우면 새 이름은 한 번도 확인되지 않아 remove가 나오지 않는다.
		fsWatchWaitEvents(t, source, fsWatchEvent{Event: "rename", Path: "text.txt"}, fsWatchEvent{Event: "create", Path: "renamed.txt"})
		if err := os.Remove(renamed); err != nil {
			t.Fatal(err)
		}
		fsWatchWaitEvent(t, source, "remove", "renamed.txt")
	})
}

func TestFSWatchRecursiveNewTreeAndRename(t *testing.T) {
	fsWatchEachDriver(t, func(t *testing.T, driver string) {
		root := t.TempDir()
		source := fsWatchTestSource(t, root, true, driver)
		sub := filepath.Join(root, "new", "deep")
		if err := os.MkdirAll(sub, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sub, "text.txt"), []byte("new"), 0600); err != nil {
			t.Fatal(err)
		}
		fsWatchWaitEvent(t, source, "create", "new/deep/text.txt")
		if err := os.Rename(filepath.Join(root, "new"), filepath.Join(root, "moved")); err != nil {
			t.Fatal(err)
		}
		fsWatchWaitEvent(t, source, "create", "moved/deep/text.txt")
		if err := os.WriteFile(filepath.Join(root, "moved", "deep", "later.txt"), []byte("later"), 0600); err != nil {
			t.Fatal(err)
		}
		fsWatchWaitEvent(t, source, "create", "moved/deep/later.txt")
	})
}

// 디렉터리를 통째로 지우면 그 안의 항목도 하나씩 remove로 알리고, 디렉터리 자신은 마지막에 알린다. fanotify는
// 이벤트를 읽을 때 부모 디렉터리가 이미 지워졌어도 그 디렉터리의 삭제 이벤트로 경로를 잇는다.
func TestFSWatchRemovedTreeReportsEveryEntry(t *testing.T) {
	fsWatchEachDriver(t, func(t *testing.T, driver string) {
		root := t.TempDir()
		missing := map[string]bool{"tree": true}
		for _, directory := range []string{"a", "a/deep", "b"} {
			if err := os.MkdirAll(filepath.Join(root, "tree", directory), 0700); err != nil {
				t.Fatal(err)
			}
			missing["tree/"+directory] = true
			for _, name := range []string{"one.txt", "two.txt"} {
				if err := os.WriteFile(filepath.Join(root, "tree", directory, name), nil, 0600); err != nil {
					t.Fatal(err)
				}
				missing["tree/"+directory+"/"+name] = true
			}
		}
		source := fsWatchTestSource(t, root, true, driver)
		if err := os.RemoveAll(filepath.Join(root, "tree")); err != nil {
			t.Fatal(err)
		}
		timer := time.NewTimer(fsWatchEventWait)
		defer timer.Stop()
		var removed []string
		for len(missing) > 0 {
			select {
			case event, ok := <-source.events:
				if !ok {
					t.Fatal("event source closed")
				}
				if event.Event == "remove" {
					delete(missing, event.Path)
					removed = append(removed, event.Path)
				}
			case err := <-source.errors:
				t.Fatalf("watch error: %v", err)
			case <-timer.C:
				t.Fatalf("missing remove %v after %v", slices.Sorted(maps.Keys(missing)), removed)
			}
		}
		if removed[len(removed)-1] != "tree" {
			t.Fatalf("tree removed before its entries: %v", removed)
		}
	})
}

func TestFSWatchDriverOption(t *testing.T) {
	root := t.TempDir()
	options, err := parseFSWatchOptions([]string{root}, io.Discard)
	if err != nil || options.driver != fsWatchDriverAuto {
		t.Fatalf("default driver = %q, %v", options.driver, err)
	}
	options, err = parseFSWatchOptions([]string{root, "--driver", "inotify"}, io.Discard)
	if err != nil || options.driver != fsWatchDriverInotify {
		t.Fatalf("driver = %q, %v", options.driver, err)
	}
	if _, err := parseFSWatchOptions([]string{root, "--driver", "kqueue"}, io.Discard); err == nil || !strings.Contains(err.Error(), "kqueue") {
		t.Fatalf("unknown driver error = %v", err)
	}
}

func TestFSWatchReportsAnOldFileMovedIn(t *testing.T) {
	fsWatchEachDriver(t, func(t *testing.T, driver string) {
		root, outside := t.TempDir(), t.TempDir()
		old := filepath.Join(outside, "old.txt")
		if err := os.WriteFile(old, []byte("old"), 0600); err != nil {
			t.Fatal(err)
		}
		source := fsWatchTestSource(t, root, false, driver)
		if err := os.Rename(old, filepath.Join(root, "old.txt")); err != nil {
			t.Fatal(err)
		}
		fsWatchWaitEvent(t, source, "create", "old.txt")
	})
}

func TestFSWatchNoInitialOrExcludedEvents(t *testing.T) {
	fsWatchEachDriver(t, func(t *testing.T, driver string) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, ".git"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(root, "nested"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "existing.txt"), []byte("before"), 0600); err != nil {
			t.Fatal(err)
		}
		source := fsWatchTestSource(t, root, false, driver)
		if err := os.WriteFile(filepath.Join(root, ".git", "HEAD"), []byte("ignored"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "nested", "child"), []byte("ignored"), 0600); err != nil {
			t.Fatal(err)
		}
		select {
		case event := <-source.events:
			t.Fatalf("unexpected event: %+v", event)
		case err := <-source.errors:
			t.Fatal(err)
		case <-time.After(150 * time.Millisecond):
		}
	})
}

type fsWatchTestSink struct {
	mutex   sync.Mutex
	data    bytes.Buffer
	records chan fsWatchRecord
}

func newFSWatchTestSink() *fsWatchTestSink {
	return &fsWatchTestSink{records: make(chan fsWatchRecord, 100)}
}
func (sink *fsWatchTestSink) Write(data []byte) (int, error) {
	sink.mutex.Lock()
	defer sink.mutex.Unlock()
	// 터미널이 아닌 출력은 기록을 모아 한 번에 쓰므로 줄마다 푼다.
	for _, line := range bytes.Split(bytes.TrimSuffix(data, []byte("\n")), []byte("\n")) {
		var record fsWatchRecord
		if err := json.Unmarshal(line, &record); err != nil {
			return 0, err
		}
		sink.records <- record
	}
	return sink.data.Write(data)
}
func (sink *fsWatchTestSink) wait(t *testing.T, kind string) fsWatchRecord {
	t.Helper()
	for {
		select {
		case record := <-sink.records:
			if record.Type == kind {
				return record
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("missing record: %s", kind)
		}
	}
}

func TestFSWatchSerialActionsCoalesceWhileRunning(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan fsWatchEvent, 20)
	source := fsWatchSource{events: events, errors: make(chan error)}
	rule := fsWatchRule{Name: "test", Events: []string{"modify"}, Match: "**/*.go", Command: []string{"test"}}
	sink := newFSWatchTestSink()
	starts := make(chan fsWatchEvent, 5)
	release := make(chan struct{})
	runner := func(ctx context.Context, rule fsWatchRule, event fsWatchEvent, root string) fsWatchRecord {
		starts <- event
		select {
		case <-release:
		case <-ctx.Done():
		}
		return fsWatchRecord{Type: "action_result", Rule: rule.Name, Path: event.Path, Status: "success"}
	}
	done := make(chan int, 1)
	go func() {
		code, err := streamFSWatch(ctx, sink, source, fsWatchOptions{root: ".", events: []string{"modify"}, match: "**", rules: []fsWatchRule{rule}, jsonPath: "-"}, runner)
		if err != nil {
			done <- 99
		} else {
			done <- code
		}
	}()
	sink.wait(t, "ready")
	events <- fsWatchEvent{Event: "modify", Path: "first.go"}
	select {
	case <-starts:
	case <-time.After(3 * time.Second):
		t.Fatal("first action did not start")
	}
	sink.wait(t, "event")
	for _, name := range []string{"one.go", "two.go", "last.go"} {
		events <- fsWatchEvent{Event: "modify", Path: name}
		sink.wait(t, "event")
	}
	select {
	case <-starts:
		t.Fatal("actions ran concurrently")
	default:
	}
	release <- struct{}{}
	select {
	case event := <-starts:
		if event.Path != "last.go" {
			t.Fatalf("queued event=%+v", event)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("pending action missing")
	}
	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit=%d", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("watch did not stop")
	}
	count := 0
	decoder := json.NewDecoder(&sink.data)
	for {
		var record fsWatchRecord
		if err := decoder.Decode(&record); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if record.Type == "action_result" {
			count++
		}
	}
	if count != 2 {
		t.Fatalf("actions=%d", count)
	}
}

func TestFSWatchDryRunAndCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan fsWatchEvent, 1)
	sink := newFSWatchTestSink()
	done := make(chan int, 1)
	options := fsWatchOptions{root: ".", events: []string{"create"}, match: "**", jsonPath: "-", dryRun: true, rules: []fsWatchRule{{Name: "dry", Events: []string{"create"}, Match: "text.txt", Command: []string{"should-not-run"}}}}
	go func() {
		code, _ := streamFSWatch(ctx, sink, fsWatchSource{events: events, errors: make(chan error)}, options, func(context.Context, fsWatchRule, fsWatchEvent, string) fsWatchRecord { panic("dry-run executed") })
		done <- code
	}()
	sink.wait(t, "ready")
	events <- fsWatchEvent{Event: "create", Path: "text.txt"}
	if record := sink.wait(t, "action_result"); record.Status != "dry_run" {
		t.Fatalf("result=%+v", record)
	}
	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit=%d", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("stop timed out")
	}
	already, cancelAlready := context.WithCancel(context.Background())
	cancelAlready()
	if code, err := streamFSWatch(already, &bytes.Buffer{}, fsWatchSource{}, fsWatchOptions{}, nil); code != 0 || err != nil {
		t.Fatalf("already cancelled: %d %v", code, err)
	}
}

func TestFSWatchActionEnvironmentFailuresAndTimeout(t *testing.T) {
	root := t.TempDir()
	event := fsWatchEvent{Event: "create", Path: "text'; touch injected; '.txt"}
	rule := fsWatchRule{Name: "env", Command: []string{"/bin/sh", "-c", `printf '%s:%s' "$EDC_WATCH_PATH" "$EDC_WATCH_EVENT"`}, CWD: root, timeout: time.Second}
	record := executeFSWatchAction(context.Background(), rule, event, root)
	if record.Status != "success" || record.ExitCode == nil || *record.ExitCode != 0 || record.Output != event.Path+":create" {
		t.Fatalf("result=%+v", record)
	}
	if _, err := os.Stat(filepath.Join(root, "injected")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("event path executed as shell text")
	}
	rule.Command = []string{"/bin/sh", "-c", "exit 7"}
	record = executeFSWatchAction(context.Background(), rule, event, root)
	if record.Status != "failed" || record.ExitCode == nil || *record.ExitCode != 7 {
		t.Fatalf("failure=%+v", record)
	}
	rule.Command = []string{"/does-not-exist/edc-watch-test"}
	record = executeFSWatchAction(context.Background(), rule, event, root)
	if record.Status != "failed" || record.ExitCode != nil {
		t.Fatalf("start failure=%+v", record)
	}
	rule.Command = []string{"/bin/sh", "-c", `(sleep 2; printf bad > "$EDC_WATCH_ROOT/leaked.txt") & wait`}
	rule.timeout = 30 * time.Millisecond
	record = executeFSWatchAction(context.Background(), rule, event, root)
	if record.Status != "timeout" {
		t.Fatalf("timeout=%+v", record)
	}
	time.Sleep(2200 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(root, "leaked.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("timed-out descendant survived")
	}
}

func TestFSWatchActionOutputBoundedAndWatcherErrors(t *testing.T) {
	var output fsWatchActionOutput
	if n, err := output.Write([]byte(strings.Repeat("x", fsWatchOutputLimit+1))); n != fsWatchOutputLimit+1 || err != nil {
		t.Fatalf("write=%d %v", n, err)
	}
	if len(output.text()) != fsWatchOutputLimit || !output.truncated {
		t.Fatal("action output not bounded")
	}
	failures := make(chan error, 1)
	failures <- errors.New("overflow")
	var writer bytes.Buffer
	code, err := streamFSWatch(context.Background(), &writer, fsWatchSource{errors: failures}, fsWatchOptions{jsonPath: "-"}, nil)
	if code != 1 || err == nil || !strings.Contains(writer.String(), "watch_error") {
		t.Fatalf("watch error=%d %v %s", code, err, &writer)
	}
	if code, err := streamFSWatch(context.Background(), watchRejectSummary{}, fsWatchSource{}, fsWatchOptions{jsonPath: "-"}, nil); code != 2 || err == nil {
		t.Fatalf("write error=%d %v", code, err)
	}
}

func TestFSWatchDebounceAndFailureKeepsWatching(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan fsWatchEvent, 10)
	sink := newFSWatchTestSink()
	starts := make(chan fsWatchEvent, 5)
	rule := fsWatchRule{Name: "debounce", Events: []string{"modify"}, Match: "**", Command: []string{"test"}, debounce: 40 * time.Millisecond}
	done := make(chan int, 1)
	go func() {
		code, _ := streamFSWatch(ctx, sink, fsWatchSource{events: events, errors: make(chan error)}, fsWatchOptions{root: ".", events: rule.Events, match: "**", rules: []fsWatchRule{rule}, jsonPath: "-"}, func(ctx context.Context, rule fsWatchRule, event fsWatchEvent, root string) fsWatchRecord {
			starts <- event
			return fsWatchRecord{Type: "action_result", Rule: rule.Name, Path: event.Path, Status: "failed"}
		})
		done <- code
	}()
	sink.wait(t, "ready")
	for _, name := range []string{"one", "two", "last"} {
		events <- fsWatchEvent{Event: "modify", Path: name}
		sink.wait(t, "event")
	}
	select {
	case event := <-starts:
		if event.Path != "last" {
			t.Fatalf("debounce=%+v", event)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("debounced action missing")
	}
	sink.wait(t, "action_result")
	events <- fsWatchEvent{Event: "modify", Path: "after-failure"}
	select {
	case event := <-starts:
		if event.Path != "after-failure" {
			t.Fatalf("continued action=%+v", event)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("failure stopped watching")
	}
	sink.wait(t, "action_result")
	cancel()
	select {
	case code := <-done:
		if code != 1 {
			t.Fatalf("failure exit=%d", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("stop timed out")
	}
}

func TestFSWatchNativeOutputIsExcludedAndRootRenameFails(t *testing.T) {
	fsWatchEachDriver(t, func(t *testing.T, driver string) {
		root := t.TempDir()
		root, _ = filepath.EvalSymlinks(root)
		output := filepath.Join(root, "events.jsonl")
		file, err := os.Create(output)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		info, _ := file.Stat()
		source, err := newFSWatchSource(fsWatchOptions{root: root, driver: driver, outputPath: output, outputInfo: info})
		if err != nil {
			t.Fatal(err)
		}
		defer source.close()
		if _, err := file.WriteString("output\n"); err != nil {
			t.Fatal(err)
		}
		select {
		case event := <-source.events:
			t.Fatalf("self output event: %+v", event)
		case err := <-source.errors:
			t.Fatal(err)
		case <-time.After(100 * time.Millisecond):
		}
		moved := root + "-moved"
		if err := os.Rename(root, moved); err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(moved)
		select {
		case err := <-source.errors:
			if err == nil || !strings.Contains(err.Error(), root) {
				t.Fatalf("root error=%v", err)
			}
		case <-time.After(fsWatchEventWait):
			t.Fatal("root rename was not reported")
		}
	})
}

func TestFSWatchMovedTreeHidesOutputAndItsLink(t *testing.T) {
	fsWatchEachDriver(t, func(t *testing.T, driver string) {
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		tree := filepath.Join(t.TempDir(), "tree")
		if err := os.Mkdir(tree, 0700); err != nil {
			t.Fatal(err)
		}
		file, err := os.Create(filepath.Join(tree, "events.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		info, _ := file.Stat()
		if err := os.Symlink("events.jsonl", filepath.Join(tree, "link")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tree, "z.txt"), []byte("z"), 0600); err != nil {
			t.Fatal(err)
		}
		source, err := newFSWatchSource(fsWatchOptions{root: root, recursive: true, driver: driver, outputInfo: info})
		if err != nil {
			t.Fatal(err)
		}
		defer source.close()
		if err := os.Rename(tree, filepath.Join(root, "tree")); err != nil {
			t.Fatal(err)
		}
		// walk는 이름 순서로 알리므로 z.txt보다 먼저 나오는 출력 파일과 link가 이때까지 보이지 않아야 한다.
		timer := time.NewTimer(fsWatchEventWait)
		defer timer.Stop()
		for {
			select {
			case event := <-source.events:
				if event.Path == "tree/events.jsonl" || event.Path == "tree/link" {
					t.Fatalf("output event: %+v", event)
				}
				if event.Path == "tree/z.txt" {
					return
				}
			case err := <-source.errors:
				t.Fatal(err)
			case <-timer.C:
				t.Fatal("missing create tree/z.txt")
			}
		}
	})
}

func TestFSWatchSkipsTheTreeOfAnExcludedDirectory(t *testing.T) {
	fsWatchEachDriver(t, func(t *testing.T, driver string) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "build", "deep"), 0700); err != nil {
			t.Fatal(err)
		}
		resolved, err := filepath.EvalSymlinks(root)
		if err != nil {
			t.Fatal(err)
		}
		source, err := newFSWatchSource(fsWatchOptions{root: resolved, recursive: true, driver: driver, exclude: []string{"build"}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(source.close)
		if err := os.WriteFile(filepath.Join(root, "build", "deep", "out.o"), []byte("ignored"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "kept.txt"), []byte("kept"), 0600); err != nil {
			t.Fatal(err)
		}
		timeout := time.After(fsWatchEventWait)
		for kept := false; ; {
			select {
			case event := <-source.events:
				if strings.HasPrefix(event.Path, "build") {
					t.Fatalf("excluded tree event: %+v", event)
				}
				kept = kept || event.Path == "kept.txt"
			case err := <-source.errors:
				t.Fatal(err)
			case <-time.After(150 * time.Millisecond):
				if kept {
					return
				}
			case <-timeout:
				t.Fatal("missing create kept.txt")
			}
		}
	})
}

func TestFSWatchDirectorySymlinkNotFollowed(t *testing.T) {
	fsWatchEachDriver(t, func(t *testing.T, driver string) {
		root, outside := t.TempDir(), t.TempDir()
		if err := os.Symlink(outside, filepath.Join(root, "linked")); err != nil {
			t.Fatal(err)
		}
		source := fsWatchTestSource(t, root, true, driver)
		if err := os.WriteFile(filepath.Join(outside, "text.txt"), []byte("outside"), 0600); err != nil {
			t.Fatal(err)
		}
		select {
		case event := <-source.events:
			t.Fatalf("symlink subtree followed: %+v", event)
		case err := <-source.errors:
			t.Fatal(err)
		case <-time.After(100 * time.Millisecond):
		}
	})
}

func TestFSWatchSubcommandHelpStaysSpecific(t *testing.T) {
	previous := currentLanguage()
	defer setLanguage(previous)
	for _, language := range []string{"en", "ko", "ja"} {
		setLanguage(language)
		for _, mode := range []string{"http", "fs"} {
			var output bytes.Buffer
			printWatchSubcommandHelp(&output, mode)
			text := output.String()
			if mode == "fs" && (strings.Contains(text, "--expect-status") || strings.Contains(text, "--redact") || strings.Contains(text, "--interval")) {
				t.Fatalf("HTTP flags in fs help: %s", text)
			}
			if mode == "http" && (strings.Contains(text, "--exec") || strings.Contains(text, "--recursive")) {
				t.Fatalf("fs flags in HTTP help: %s", text)
			}
			for _, line := range strings.Split(text, "\n") {
				if liveWidth(line) > 80 {
					t.Fatalf("%s %s help too wide: %s", language, mode, line)
				}
			}
		}
	}
}

func TestTerminalJSONKeepsShellOperators(t *testing.T) {
	const command = "echo ok > out.txt && cat < in.txt"
	if got := terminalJSON(command); got != `"`+command+`"` {
		t.Fatalf("terminalJSON = %s", got)
	}
	if got := terminalJSON("a\x1b[31m한"); got != `"a\u001b[31m\ud55c"` {
		t.Fatalf("terminalJSON control and non-ASCII = %q", got)
	}
	if got := asciiJSON(command); !strings.Contains(got, `\u003e`) {
		t.Fatalf("asciiJSON changed the log header format: %s", got)
	}
}

func TestFSWatchTerminalLines(t *testing.T) {
	var buffer bytes.Buffer
	start := fsWatchRecord{Type: "action_start", Time: time.Now(), Rule: "command", Path: "text.txt", Command: []string{"/bin/sh", "-c", "echo ok > out.txt"}}
	if err := writeFSWatchRecord(&buffer, start, false, textStyle{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buffer.String(), "echo ok > out.txt") {
		t.Fatalf("start line = %q", buffer.String())
	}
	for reason, key := range map[string]string{"duration": "watchfs.stop.duration", "cancelled": "watchfs.stop.cancelled", "watch_error": "watchfs.stop.watch_error"} {
		buffer.Reset()
		if err := writeFSWatchRecord(&buffer, fsWatchRecord{Type: "summary", Time: time.Now(), StopReason: reason}, false, textStyle{}); err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(strings.TrimSpace(buffer.String()), T(key)) {
			t.Fatalf("%s summary = %q", reason, buffer.String())
		}
	}
	buffer.Reset()
	if err := writeFSWatchRecord(&buffer, fsWatchRecord{Type: "summary", Time: time.Now(), StopReason: "duration"}, true, textStyle{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buffer.String(), `"stop_reason":"duration"`) {
		t.Fatalf("JSON summary changed: %s", buffer.String())
	}
}

// 큐 goroutine은 버리는 중인 수를 닫힐 때 loss에 더한다. 요약은 source를 닫은 뒤에 세어야 그 수가 들어간다.
func TestFSWatchSummaryCountsLossesAddedWhenTheSourceCloses(t *testing.T) {
	loss := &fsWatchLoss{}
	source := fsWatchSource{events: make(chan fsWatchEvent), errors: make(chan error), close: func() {
		loss.drop(7)
		loss.rescan()
	}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var writer bytes.Buffer
	if code, err := streamFSWatch(ctx, &writer, source, fsWatchOptions{jsonPath: "-", loss: loss}, nil); code != 0 || err != nil {
		t.Fatalf("code=%d err=%v", code, err)
	}
	lines := strings.Split(strings.TrimSpace(writer.String()), "\n")
	var summary map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &summary); err != nil {
		t.Fatal(err)
	}
	if summary["incomplete"] != true || summary["dropped"] != 7.0 || summary["rescans"] != 1.0 {
		t.Fatalf("summary = %v", summary)
	}
	var line bytes.Buffer
	if err := writeFSWatchRecord(&line, fsWatchRecord{Type: "summary", StopReason: "cancelled", Incomplete: true, Dropped: 7, Rescans: 1}, false, textStyle{}); err != nil {
		t.Fatal(err)
	}
	if want := T("watchfs.incomplete", T("watchfs.incomplete_dropped", 7)+", "+T("watchfs.incomplete_rescans", 1)); !strings.Contains(line.String(), want) {
		t.Fatalf("line %q does not contain %q", line.String(), want)
	}
}

func TestFSWatchSummaryReportsLostEvents(t *testing.T) {
	// 드라이버와 큐가 더한 수가 요약에 실린다. 0인 항목은 JSON에 없고, 잃은 것이 없으면 incomplete만 false로 남는다.
	var loss fsWatchLoss
	loss.overflow()
	loss.overflow()
	loss.drop(5)
	summarize := func(loss *fsWatchLoss) map[string]any {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		var writer bytes.Buffer
		if code, err := streamFSWatch(ctx, &writer, fsWatchSource{events: make(chan fsWatchEvent), errors: make(chan error)}, fsWatchOptions{jsonPath: "-", loss: loss}, nil); code != 0 || err != nil {
			t.Fatalf("code=%d err=%v", code, err)
		}
		lines := strings.Split(strings.TrimSpace(writer.String()), "\n")
		var summary map[string]any
		if err := json.Unmarshal([]byte(lines[len(lines)-1]), &summary); err != nil {
			t.Fatal(err)
		}
		return summary
	}
	summary := summarize(&loss)
	if summary["type"] != "summary" || summary["incomplete"] != true || summary["overflows"] != 2.0 || summary["dropped"] != 5.0 {
		t.Fatalf("summary = %v", summary)
	}
	if _, ok := summary["rescans"]; ok {
		t.Fatalf("rescans present in %v", summary)
	}
	clean := summarize(nil)
	if clean["incomplete"] != false {
		t.Fatalf("clean summary = %v", clean)
	}
	for _, key := range []string{"overflows", "dropped", "rescans"} {
		if _, ok := clean[key]; ok {
			t.Fatalf("%s present in a clean summary", key)
		}
	}
	var line bytes.Buffer
	record := fsWatchRecord{Type: "summary", StopReason: "cancelled", Incomplete: true, Overflows: 2, Dropped: 5}
	if err := writeFSWatchRecord(&line, record, false, textStyle{}); err != nil {
		t.Fatal(err)
	}
	want := T("watchfs.incomplete", T("watchfs.incomplete_overflows", 2)+", "+T("watchfs.incomplete_dropped", 5))
	if !strings.Contains(line.String(), want) {
		t.Fatalf("line %q does not contain %q", line.String(), want)
	}
	var full fsWatchLoss
	full.rescan()
	if o, d, r := full.counts(); o != 0 || d != 0 || r != 1 {
		t.Fatalf("counts = %d %d %d", o, d, r)
	}
	var nothing *fsWatchLoss
	nothing.overflow()
	nothing.drop(1)
	nothing.rescan()
	if o, d, r := nothing.counts(); o != 0 || d != 0 || r != 0 {
		t.Fatalf("nil counts = %d %d %d", o, d, r)
	}
}
