package edc

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func topGroupLocalOptions() (topGroupOptions, *bytes.Buffer, *bytes.Buffer) {
	stdout, stderr := new(bytes.Buffer), new(bytes.Buffer)
	return topGroupOptions{local: true, interval: 200 * time.Millisecond, count: 1, json: true, jsonPath: "-", rank: topViewCPU,
		localHistory: []string{}, stdout: stdout, stderr: stderr}, stdout, stderr
}

// --local만 주면 inventory와 token 파일 없이 이 머신 한 행을 쓴다. 첫 주기부터 not_ready가 아니어야 한다.
func TestTopGroupLocalWithoutGroup(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	options, stdout, stderr := topGroupLocalOptions()
	if code := runTopGroup(options); code != 0 {
		t.Fatalf("exit %d, stderr %q, stdout %q", code, stderr, stdout)
	}
	results := topGroupJSONLines(t, stdout.String())
	if len(results) != 1 || results[0].Host != topGroupLocalName || results[0].State != topGroupStateOK || results[0].Sample == nil {
		t.Fatalf("results %+v", results)
	}
}

// --group과 함께 주면 inventory 호스트 뒤에 로컬 행이 붙고, 원격 호스트는 지금처럼 serve로 읽는다.
func TestTopGroupLocalAfterGroupHosts(t *testing.T) {
	fixture := newTopGroupFixture(t, map[string]http.Handler{"a": topGroupServe(200, topGroupSampleBody("a", nil))}, "a")
	options := fixture.options
	options.local, options.interval, options.json, options.jsonPath, options.localHistory = true, 200*time.Millisecond, true, "-", []string{}
	if code := runTopGroup(options); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, fixture.stderr)
	}
	results := topGroupJSONLines(t, fixture.stdout.String())
	if len(results) != 2 || results[0].Host != "a" || results[1].Host != topGroupLocalName {
		t.Fatalf("results %+v", results)
	}
	for _, result := range results {
		if result.State != topGroupStateOK {
			t.Fatalf("%s: %s %s", result.Host, result.State, result.Detail)
		}
	}
}

func TestTopGroupLocalHistory(t *testing.T) {
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "top.db")
	recording := topServeTestRecording(t, path, 10*time.Second, time.Second, time.Hour, 0)
	cpus := []float64{10, 20, 30}
	for index, cpu := range cpus {
		sample := historyFixtureSample(1, cpu, topProcess{PID: 1})
		sample.Time, sample.Processes = base.Add(time.Duration(index)*time.Second), nil
		if err := recording.recorder.Record(sample); err != nil {
			t.Fatal(err)
		}
	}
	if err := recording.recorder.Close("finished"); err != nil {
		t.Fatal(err)
	}
	read := func(paths []string) []topGroupHistoryLine {
		options, stdout, stderr := topGroupLocalOptions()
		options.history, options.from, options.to, options.limit, options.localHistory = true, base.Add(-time.Minute), base.Add(time.Hour), 100, paths
		runTopGroup(options)
		if stderr.Len() != 0 {
			t.Fatalf("stderr %q", stderr)
		}
		return topGroupHistoryLines(t, stdout.String())
	}
	// 없는 후보는 건너뛰고 다음 DB를 읽는다.
	lines := read([]string{filepath.Join(t.TempDir(), "absent.db"), path})
	if len(lines) != len(cpus) {
		t.Fatalf("%d lines, want %d: %+v", len(lines), len(cpus), lines)
	}
	for _, line := range lines {
		if line.Host != topGroupLocalName || line.State != topGroupStateOK {
			t.Fatalf("line %+v", line)
		}
	}
	lines = read([]string{filepath.Join(t.TempDir(), "absent.db")})
	if len(lines) != 1 || lines[0].State != topGroupStateNoHistory {
		t.Fatalf("without a DB: %+v", lines)
	}
}

func TestTopLocalOptionChecks(t *testing.T) {
	for _, args := range [][]string{
		{"--local", "--inventory", "inventory.yaml"},
		{"--local", "--token-file", "token"},
		{"--local", "--process", "nginx"},
		{"--local", "-w"},
	} {
		if code := runTop(args, "test"); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
}

// inventory의 group_options.<group>.local이 true면 --local 없이도 로컬 행이 붙는다.
func TestTopGroupLocalFromGroupOptions(t *testing.T) {
	fixture := newTopGroupFixture(t, map[string]http.Handler{"a": topGroupServe(200, topGroupSampleBody("a", nil))}, "a")
	file, err := os.OpenFile(fixture.options.inventoryPath, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	file.WriteString("group_options:\n  fleet:\n    local: true\n")
	file.Close()
	options := fixture.options
	options.interval, options.json, options.jsonPath, options.localHistory = 200*time.Millisecond, true, "-", []string{}
	if code := runTopGroup(options); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, fixture.stderr)
	}
	results := topGroupJSONLines(t, fixture.stdout.String())
	if len(results) != 2 || results[1].Host != topGroupLocalName || results[1].State != topGroupStateOK {
		t.Fatalf("results %+v", results)
	}
}

func TestRemoteGroupOptionsLocal(t *testing.T) {
	base := "hosts:\n  - name: a\ngroups:\n  lab: [a]\nparallel: 2\n"
	for content, want := range map[string]bool{
		"group_options:\n  lab:\n    local: true\n":                   true,
		"group_options:\n  lab:\n    local: true\n    parallel: 3\n":  true,
		"group_options:\n  lab:\n    parallel: 0\n":                   false,
		"group_options:\n  lab:\n    local: false\n":                  false,
		"group_options:\n  lab:\n    local: true\n    parallel: -1\n": false,
	} {
		path := filepath.Join(t.TempDir(), "inventory.yaml")
		if err := os.WriteFile(path, []byte(base+content), 0o600); err != nil {
			t.Fatal(err)
		}
		inventory, err := loadRemoteInventory(path)
		if (err == nil) != want {
			t.Errorf("%q: err %v, want valid %v", content, err, want)
			continue
		}
		// local만 둔 그룹은 inventory의 parallel을 그대로 쓴다.
		if err == nil && inventory.Options["lab"].Parallel == 0 && remoteParallelForGroup(inventory, "lab", 0) != 2 {
			t.Errorf("%q: parallel %d, want 2", content, remoteParallelForGroup(inventory, "lab", 0))
		}
	}
}
