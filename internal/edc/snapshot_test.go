package edc

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func snapshotResultsByProbe(results []Result) map[string]Result {
	indexed := map[string]Result{}
	for _, result := range results {
		indexed[result.Probe] = result
	}
	return indexed
}

func TestCollectSnapshotSkipsASectionThatNeverReturns(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	sections := []snapshotSection{
		{name: "info.host", run: func(context.Context) []Result { return []Result{{Probe: "info.host", Status: StatusPass}} }},
		{name: "info.disk", run: func(context.Context) []Result { <-block; return []Result{{Probe: "info.disk:/", Status: StatusPass}} }},
		{name: "listen", run: func(context.Context) []Result { return []Result{{Probe: "listen", Status: StatusPass}} }},
	}
	budget, grace := 50*time.Millisecond, 50*time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	started := time.Now()
	results := collectSnapshot(ctx, sections, grace)
	if elapsed := time.Since(started); elapsed > budget+grace+time.Second {
		t.Fatalf("collectSnapshot waited %s, want about %s", elapsed, budget+grace)
	}
	indexed := snapshotResultsByProbe(results)
	if len(results) != 3 {
		t.Fatalf("results = %+v, want one per section", results)
	}
	skipped, ok := indexed["info.disk"]
	// 문장의 시간은 collectSnapshot이 시작할 때 남은 시간이라, context를 만든 뒤 늦게 시작하면 budget보다 짧다.
	before, after, _ := strings.Cut(T("snapshot.skip.timeout", "info.disk", "|"), "|")
	shown, err := time.ParseDuration(strings.TrimSuffix(strings.TrimPrefix(skipped.Summary, before), after))
	if !ok || skipped.Status != StatusSkip || err != nil || shown <= 0 || shown > budget || skipped.Summary != T("snapshot.skip.timeout", "info.disk", shown) {
		t.Fatalf("info.disk = %+v, want a timeout skip", skipped)
	}
	if indexed["info.host"].Status != StatusPass || indexed["listen"].Status != StatusPass {
		t.Fatalf("results = %+v, the other sections must stay", results)
	}
}

func TestCollectSnapshotKeepsResultsReturnedDuringTheGrace(t *testing.T) {
	sections := []snapshotSection{
		{name: "audit", run: func(ctx context.Context) []Result {
			<-ctx.Done()
			time.Sleep(10 * time.Millisecond)
			return []Result{{Probe: "audit.net.exposed", Status: StatusSkip, Summary: "partial"}}
		}},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	results := collectSnapshot(ctx, sections, time.Second)
	if len(results) != 1 || results[0].Probe != "audit.net.exposed" || results[0].Summary != "partial" {
		t.Fatalf("results = %+v, want the section's own results", results)
	}
}

func TestCollectSnapshotKeepsAFailedSectionAndTheOthers(t *testing.T) {
	started := time.Now()
	sections := []snapshotSection{
		{name: "info.memory", run: func(context.Context) []Result {
			return []Result{snapshotMemoryResult(started, infoMemory{}, errors.New("meminfo unreadable"))}
		}},
		{name: "info.host", run: func(context.Context) []Result {
			return []Result{snapshotHostResult(started, hostDetails{Cores: 2}, nil)}
		}},
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	indexed := snapshotResultsByProbe(collectSnapshot(ctx, sections, 0))
	failed := indexed["info.memory"]
	if failed.Status != StatusFail || failed.Error == nil || failed.Error.Kind != "snapshot" || !strings.Contains(failed.Summary, "meminfo unreadable") {
		t.Fatalf("info.memory = %+v, want a fail Result of kind snapshot", failed)
	}
	if indexed["info.host"].Status != StatusPass {
		t.Fatalf("info.host = %+v, want pass", indexed["info.host"])
	}
}

func TestSnapshotConvertersReturnFailOnError(t *testing.T) {
	started := time.Now()
	err := errors.New("boom")
	results := []Result{
		snapshotHostResult(started, hostDetails{}, err),
		snapshotMemoryResult(started, infoMemory{}, err),
		snapshotProcessResult(started, nil, err),
	}
	results = append(results, snapshotDiskResults(started, nil, nil, err)...)
	for index, probe := range []string{"info.host", "info.memory", "info.processes", "info.disk"} {
		result := results[index]
		if result.Probe != probe || result.Status != StatusFail || result.Error == nil || result.Error.Kind != "snapshot" {
			t.Errorf("result %d = %+v, want a fail Result for %s", index, result, probe)
		}
	}
}

func TestSnapshotHostResultHoldsScalarMetrics(t *testing.T) {
	details := hostDetails{OS: "Ubuntu", Version: "24.04", Release: "6.8.0", Machine: "x86_64", Model: "Xeon", Cores: 4,
		Uptime: 90 * time.Minute, Load: [3]float64{0.5, 0.25, 0.1}, MemoryTotal: 8 << 30, SwapUsed: 1 << 20, SwapTotal: 2 << 30,
		RLimitSoft: 1024, RLimitHard: 4096}
	result := snapshotHostResult(time.Now(), details, nil)
	if result.Status != StatusPass {
		t.Fatalf("status = %s, want pass", result.Status)
	}
	if result.Metrics["uptime_seconds"] != int64(5400) {
		t.Errorf("uptime_seconds = %v, want 5400", result.Metrics["uptime_seconds"])
	}
	// report diff는 저장된 JSON을 읽어 비교하므로 왕복한 값이 scalar여야 한다.
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	result = Result{}
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"os", "version", "release", "machine", "model", "cores", "uptime_seconds", "load1", "load5", "load15",
		"memory_total_bytes", "swap_used_bytes", "swap_total_bytes", "nofile_soft", "nofile_hard"} {
		value, ok := result.Metrics[key]
		if !ok || !isScalarMetric(value) {
			t.Errorf("metric %s = %#v, want a scalar", key, value)
		}
	}
}

func TestSnapshotMemoryResultWarnsAtTheDiskLimit(t *testing.T) {
	for _, test := range []struct {
		available uint64
		want      Status
	}{{1010, StatusPass}, {1000, StatusWarn}} {
		// total 10000에서 available 1010은 89.9%, 1000은 90%다.
		result := snapshotMemoryResult(time.Now(), infoMemory{Total: 10000, Available: test.available}, nil)
		if result.Status != test.want {
			t.Errorf("available %d: status = %s (%v%%), want %s", test.available, result.Status, result.Metrics["used_percent"], test.want)
		}
		if result.Metrics["used_bytes"] != uint64(10000)-test.available {
			t.Errorf("used_bytes = %v", result.Metrics["used_bytes"])
		}
	}
}

func TestSnapshotPressureResultCoversMissingFacts(t *testing.T) {
	started := time.Now()
	none := snapshotPressureResult(started, infoSignals{})
	if none.Status != StatusSkip || none.Summary != T("snapshot.skip.pressure_unavailable") {
		t.Fatalf("no PSI or OOM = %+v, want a skip", none)
	}
	zero, one := uint64(0), uint64(1)
	oomOnly := snapshotPressureResult(started, infoSignals{OOMKills: &zero})
	if oomOnly.Status != StatusPass || oomOnly.Metrics["oom_kills"] != uint64(0) || len(oomOnly.Warnings) != 1 {
		t.Fatalf("OOM only = %+v, want pass with a PSI warning", oomOnly)
	}
	if _, ok := oomOnly.Metrics["psi_cpu_some_avg10"]; ok {
		t.Fatalf("OOM only = %+v, must not invent PSI values", oomOnly)
	}
	killed := snapshotPressureResult(started, infoSignals{OOMKills: &one, Pressure: []float64{0, 0, 0}})
	if killed.Status != StatusWarn || len(killed.Warnings) != 0 {
		t.Fatalf("one OOM kill = %+v, want warn", killed)
	}
	pressured := snapshotPressureResult(started, infoSignals{OOMKills: &zero, Pressure: []float64{1, 10, 2}})
	if pressured.Status != StatusWarn || pressured.Metrics["psi_memory_some_avg10"] != 10.0 {
		t.Fatalf("PSI 10 = %+v, want warn", pressured)
	}
	calm := snapshotPressureResult(started, infoSignals{OOMKills: &zero, Pressure: []float64{1, 9.9, 2}})
	if calm.Status != StatusPass {
		t.Fatalf("PSI 9.9 = %+v, want pass", calm)
	}
}

func TestSnapshotDiskResultsSetStatusAndKeepOnePerMount(t *testing.T) {
	disks := []diskDetails{
		{Mount: "/", Device: "/dev/sda1", Used: 899, Total: 1000, Percent: 89.9},
		{Mount: "/data", Device: "/dev/sdb1", Used: 900, Total: 1000, Percent: 90},
		{Mount: "/ro", Device: "/dev/sdc1", Used: 1, Total: 1000, Percent: 0.1},
		{Mount: "/full", Device: "/dev/sdd1", Used: 1, Total: 1000, Percent: 0.1},
		{Mount: "/data", Device: "/dev/sde1", Used: 100, Total: 1000, Percent: 10},
	}
	signals := map[string]diskSignal{"/ro": {ReadOnly: true}, "/full": {InodesUsed: 80, InodesTotal: 100}, "/": {InodesUsed: 1, InodesTotal: 100}}
	results := snapshotDiskResults(time.Now(), disks, signals, nil)
	if len(results) != 4 {
		t.Fatalf("results = %+v, want one per mount", results)
	}
	indexed := snapshotResultsByProbe(results)
	for probe, want := range map[string]Status{"info.disk:/": StatusPass, "info.disk:/data": StatusPass, "info.disk:/ro": StatusWarn, "info.disk:/full": StatusWarn} {
		if got := indexed[probe].Status; got != want {
			t.Errorf("%s = %s, want %s", probe, got, want)
		}
	}
	if indexed["info.disk:/data"].Metrics["device"] != "/dev/sde1" {
		t.Errorf("/data = %+v, want the last df row", indexed["info.disk:/data"])
	}
	if _, ok := indexed["info.disk:/ro"].Metrics["inodes_used_percent"]; ok {
		t.Errorf("/ro has inodes_used_percent without inode counts")
	}
	at90 := snapshotDiskResults(time.Now(), []diskDetails{{Mount: "/", Percent: 90}}, nil, nil)
	if at90[0].Status != StatusWarn {
		t.Errorf("90%% = %s, want warn", at90[0].Status)
	}
}

// 지워졌지만 열린 파일은 mount의 10% 이상을 잡을 때만 warn이다. 그 아래는 metric과 근거로만 남는다.
func TestSnapshotDiskResultsWarnOnDeletedOpenFiles(t *testing.T) {
	disk := []diskDetails{{Mount: "/var", Device: "/dev/sda2", Used: 500, Total: 1000, Percent: 50}}
	top := []deletedOpenFile{{Path: "/var/log/app.log", Size: 90, PID: 42, Comm: "java"}}
	small := snapshotDiskResults(time.Now(), disk, map[string]diskSignal{"/var": {DeletedOpen: deletedOpenSummary{Files: 1, Bytes: 90, Top: top}}}, nil)[0]
	if small.Status != StatusPass || small.Metrics["deleted_open_bytes"] != uint64(90) || len(small.Warnings) != 0 || len(small.Evidence) != 1 || !strings.Contains(small.Evidence[0].Value, "pid 42 java  /var/log/app.log") {
		t.Fatalf("small = %+v", small)
	}
	large := snapshotDiskResults(time.Now(), disk, map[string]diskSignal{"/var": {DeletedOpen: deletedOpenSummary{Files: 2, Bytes: 100, Partial: true, Top: top}}}, nil)[0]
	if large.Status != StatusWarn || len(large.Warnings) != 1 || !strings.Contains(large.Warnings[0], "deleted-open ≥100 B in 2 files, java") || large.Metrics["deleted_open_partial"] != true {
		t.Fatalf("large = %+v", large)
	}
	none := snapshotDiskResults(time.Now(), disk, map[string]diskSignal{"/var": {}}, nil)[0]
	if _, ok := none.Metrics["deleted_open_files"]; ok || len(none.Evidence) != 0 {
		t.Fatalf("none = %+v", none)
	}
}

func TestSnapshotProcessResultKeepsTheTopFive(t *testing.T) {
	var processes []topProcess
	for pid := 1; pid <= 8; pid++ {
		processes = append(processes, topProcess{PID: pid, RSS: uint64(pid) << 20, Command: "proc", Threads: 2})
	}
	result := snapshotProcessResult(time.Now(), processes, nil)
	if result.Metrics["count"] != 8 || result.Metrics["threads"] != 16 {
		t.Fatalf("metrics = %+v", result.Metrics)
	}
	if len(result.Evidence) != 1 {
		t.Fatalf("evidence = %+v", result.Evidence)
	}
	lines := strings.Split(result.Evidence[0].Value, "\n")
	if len(lines) != 5 || !strings.HasPrefix(lines[0], "PID 8 ") {
		t.Fatalf("evidence lines = %q, want five, largest RSS first", lines)
	}
}

func TestSnapshotProcessResultUsesRSSNotFootprint(t *testing.T) {
	base := []topProcess{{PID: 1, Command: "alpha", RSS: 2 << 20, Threads: 1}, {PID: 2, Command: "beta", RSS: 1 << 20, Threads: 2}}
	withFootprint := append([]topProcess(nil), base...)
	withFootprint[0].Memory, withFootprint[0].MemoryValid = 1<<20, true
	withFootprint[1].Memory, withFootprint[1].MemoryValid = 9<<30, true
	plain, footprint := snapshotProcessResult(time.Unix(1, 0), base, nil), snapshotProcessResult(time.Unix(1, 0), withFootprint, nil)
	if !reflect.DeepEqual(plain.Metrics, footprint.Metrics) || !reflect.DeepEqual(plain.Evidence, footprint.Evidence) {
		t.Fatalf("snapshot output changed with footprint: %+v %+v", plain, footprint)
	}
	if got := strings.Split(plain.Evidence[0].Value, "\n"); len(got) != 2 || !strings.HasPrefix(got[0], "PID 1 ") || !strings.Contains(got[0], "2.0M") || !strings.HasPrefix(got[1], "PID 2 ") || !strings.Contains(got[1], "1.0M") {
		t.Fatalf("evidence = %q, want RSS order and values", got)
	}
}

func TestWriteSnapshotFileCreatesMode0600AndRefusesExisting(t *testing.T) {
	directory := t.TempDir()
	report := buildReport("test", time.Now(), nil, []Result{{Probe: "info.host", Status: StatusPass}}, false)
	path := filepath.Join(directory, "a.json")
	if err := writeSnapshotFile(path, report, false); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o, want 600", info.Mode().Perm())
	}
	before, _ := os.ReadFile(path)
	err = writeSnapshotFile(path, report, false)
	if !errors.Is(err, errSnapshotExists) || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("second write err = %v, want errSnapshotExists naming --force", err)
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Fatal("the refused write changed the file")
	}
}

func TestWriteSnapshotFileRefusesASymlink(t *testing.T) {
	directory := t.TempDir()
	target := filepath.Join(directory, "target")
	if err := os.WriteFile(target, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(directory, "link.json")
	dangling := filepath.Join(directory, "dangling.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(directory, "missing"), dangling); err != nil {
		t.Fatal(err)
	}
	report := buildReport("test", time.Now(), nil, nil, false)
	for _, path := range []string{link, dangling} {
		if err := writeSnapshotFile(path, report, false); !errors.Is(err, errSnapshotExists) {
			t.Errorf("%s: err = %v, want errSnapshotExists", path, err)
		}
	}
	if data, _ := os.ReadFile(target); string(data) != "keep" {
		t.Fatalf("target = %q, the symlink target changed", data)
	}
	if _, err := os.Lstat(filepath.Join(directory, "missing")); !os.IsNotExist(err) {
		t.Fatalf("the dangling symlink target was created: %v", err)
	}
	if err := writeSnapshotFile(link, report, true); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm() != 0o600 {
		t.Fatalf("link after --force = %v %v, want a 0600 regular file", info, err)
	}
	if data, _ := os.ReadFile(target); string(data) != "keep" {
		t.Fatalf("target = %q, --force wrote through the symlink", data)
	}
}

func TestWriteSnapshotFileForceReplaces0644With0600(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "a.json")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	report := buildReport("test", time.Now(), nil, []Result{{Probe: "info.host", Status: StatusPass}}, false)
	if err := writeSnapshotFile(path, report, true); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o, want 600", info.Mode().Perm())
	}
	if _, err := loadReport(path); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(directory)
	if len(entries) != 1 {
		t.Fatalf("directory holds %d entries, the temp file stayed", len(entries))
	}
}

func TestWriteSnapshotFileLeavesNothingOnError(t *testing.T) {
	directory := t.TempDir()
	report := buildReport("test", time.Now(), nil, nil, false)
	missing := filepath.Join(directory, "missing", "a.json")
	for _, force := range []bool{false, true} {
		if err := writeSnapshotFile(missing, report, force); err == nil || errors.Is(err, errSnapshotExists) {
			t.Errorf("force=%v: err = %v, want a write error", force, err)
		}
	}
	target := filepath.Join(directory, "dir.json")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeSnapshotFile(target, report, true); err == nil {
		t.Fatal("--force over a directory succeeded")
	}
	entries, _ := os.ReadDir(directory)
	if len(entries) != 1 {
		t.Fatalf("directory holds %d entries, a temp file stayed", len(entries))
	}
}

func TestSnapshotReportsRoundTripThroughReportDiff(t *testing.T) {
	directory := t.TempDir()
	started := time.Now()
	disks := func(used uint64) []diskDetails {
		return []diskDetails{{Mount: "/", Device: "/dev/sda1", Used: used, Total: 1000, Percent: float64(used) / 10}}
	}
	first := append([]Result{snapshotMemoryResult(started, infoMemory{Total: 1000, Available: 500}, nil)}, snapshotDiskResults(started, disks(100), nil, nil)...)
	second := append([]Result{snapshotMemoryResult(started, infoMemory{Total: 1000, Available: 400}, nil)}, snapshotDiskResults(started, disks(300), nil, nil)...)
	sortResults(first)
	sortResults(second)
	since := map[string]interface{}{"since": (6 * time.Hour).String()}
	before, after := filepath.Join(directory, "before.json"), filepath.Join(directory, "after.json")
	if err := writeSnapshotFile(before, buildReport("test", started, since, first, false), false); err != nil {
		t.Fatal(err)
	}
	if err := writeSnapshotFile(after, buildReport("test", started, since, second, false), false); err != nil {
		t.Fatal(err)
	}
	loadedBefore, err := loadReport(before)
	if err != nil {
		t.Fatal(err)
	}
	loadedAfter, err := loadReport(after)
	if err != nil {
		t.Fatal(err)
	}
	diff := diffReports(before, loadedBefore, after, loadedAfter)
	found := map[string]float64{}
	for _, entry := range diff.Entries {
		for _, metric := range entry.Metrics {
			if metric.Key == "used_bytes" && metric.Delta != nil {
				found[entry.Probe] = *metric.Delta
			}
		}
	}
	if found["info.memory"] != 100 || found["info.disk:/"] != 200 {
		t.Fatalf("used_bytes deltas = %v, entries = %+v", found, diff.Entries)
	}
}

func TestSnapshotRedactedReportStillLoads(t *testing.T) {
	hostname, _ := os.Hostname()
	results := []Result{
		snapshotHostResult(time.Now(), hostDetails{Model: hostname, Cores: 1}, nil),
		{Probe: "listen", Status: StatusPass, Summary: "10.0.0.1:22", Metrics: map[string]interface{}{"address": "10.0.0.1"}},
	}
	sortResults(results)
	path := filepath.Join(t.TempDir(), snapshotDefaultPath(hostname, time.Now(), true))
	if err := writeSnapshotFile(path, buildReport("test", time.Now(), map[string]interface{}{"since": "6h0m0s"}, results, true), false); err != nil {
		t.Fatal(err)
	}
	report, err := loadReport(path)
	if err != nil {
		t.Fatal(err)
	}
	if !report.Redaction.Enabled || strings.Contains(report.Results[0].Summary, "10.0.0.1") {
		t.Fatalf("report = %+v, want a redacted report", report)
	}
}

func TestSnapshotDefaultPathSanitizesTheHost(t *testing.T) {
	started := time.Date(2026, 10, 12, 6, 54, 24, 0, time.FixedZone("KST", 9*3600))
	for _, test := range []struct {
		host   string
		redact bool
		want   string
	}{
		{"web-01.example", false, "edc-snapshot-web-01.example-20261011T215424Z.json"},
		{"my host/../x", false, "edc-snapshot-my-host-..-x-20261011T215424Z.json"},
		{"web-01", true, "edc-snapshot-20261011T215424Z.json"},
		{"", false, "edc-snapshot-20261011T215424Z.json"},
	} {
		if got := snapshotDefaultPath(test.host, started, test.redact); got != test.want {
			t.Errorf("snapshotDefaultPath(%q, %v) = %q, want %q", test.host, test.redact, got, test.want)
		}
	}
}

// section 이름 하나로 skip을 남기면 report diff가 개별 점검을 removed로만 보이고 악화로 세지 않는다.
func TestCollectSnapshotSkipsEachKnownIDOnTimeout(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	sections := []snapshotSection{{
		name: "audit",
		run:  func(context.Context) []Result { <-block; return nil },
		ids:  func() []string { return []string{"audit.net.exposed", "audit.ssh.root_login"} },
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	results := collectSnapshot(ctx, sections, 20*time.Millisecond)
	indexed := snapshotResultsByProbe(results)
	if len(results) != 2 || indexed["audit.net.exposed"].Status != StatusSkip || indexed["audit.ssh.root_login"].Status != StatusSkip {
		t.Fatalf("results = %+v, want one timeout skip per known ID", results)
	}
	if _, ok := indexed["audit"]; ok {
		t.Fatalf("results = %+v, the section name must not replace the IDs", results)
	}
}

func TestSnapshotSectionIDsAreStable(t *testing.T) {
	for _, section := range snapshotSections(6*time.Hour, []string{"/data"}, time.Minute) {
		if section.ids == nil {
			continue
		}
		ids := section.ids()
		seen := map[string]bool{}
		for _, id := range ids {
			if !strings.HasPrefix(id, section.name+".") || seen[id] {
				t.Errorf("%s: id %q is not unique or not under the section", section.name, id)
			}
			seen[id] = true
		}
		if len(ids) == 0 {
			t.Errorf("%s: no ids", section.name)
		}
	}
}

// 수집은 timeout까지 걸리므로 쓸 수 없는 경로는 수집 전에 실패해야 한다.
func TestCheckSnapshotPath(t *testing.T) {
	directory := t.TempDir()
	existing := filepath.Join(directory, "old.json")
	if err := os.WriteFile(existing, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name  string
		path  string
		force bool
		ok    bool
	}{
		{"new file", filepath.Join(directory, "new.json"), false, true},
		{"existing without force", existing, false, false},
		{"existing with force", existing, true, true},
		{"directory with force", directory, true, false},
		{"missing parent", filepath.Join(directory, "missing", "new.json"), false, false},
		{"parent is a file", filepath.Join(existing, "new.json"), true, false},
	}
	for _, tt := range tests {
		err := checkSnapshotPath(tt.path, tt.force)
		if (err == nil) != tt.ok {
			t.Errorf("%s: err = %v", tt.name, err)
		}
	}
	if err := checkSnapshotPath(existing, false); !errors.Is(err, errSnapshotExists) {
		t.Errorf("existing file err = %v, want errSnapshotExists", err)
	}
}

func TestSnapshotOutputHintsExplainFilesAndDatabase(t *testing.T) {
	restore := currentLanguage()
	defer setLanguage(restore)
	directory := filepath.Join(t.TempDir(), "saved reports")
	path := filepath.Join(directory, "snapshot's state.json")
	database := filepath.Join(directory, "history.db")
	for _, language := range []string{"en", "ko", "ja"} {
		setLanguage(language)
		for _, color := range []bool{false, true} {
			fileHints := strings.Join(snapshotOutputHints(textStyle{color: color}, path, "", "run-1"), "\n")
			for _, command := range []string{
				"edc report show " + quoteLocalShellWord(path),
				"edc report list " + quoteLocalShellWord(directory),
				"edc report diff <before> " + quoteLocalShellWord(path),
			} {
				if !strings.Contains(fileHints, command) {
					t.Fatalf("missing usable command %q: %q", command, fileHints)
				}
			}
			if !strings.Contains(fileHints, T("snapshot.file_only_hint")) || strings.Contains(fileHints, "edc history list") {
				t.Fatalf("file-only snapshot confused with DB recording: %q", fileHints)
			}
			dbHints := strings.Join(snapshotOutputHints(textStyle{color: color}, "", database, "run-1"), "\n")
			if !strings.Contains(dbHints, "edc history list "+quoteLocalShellWord(database)) || !strings.Contains(dbHints, "edc history export --run run-1 --output <file> "+quoteLocalShellWord(database)) || strings.Contains(dbHints, "edc report show") {
				t.Fatalf("DB commands lost the custom database path: %q", dbHints)
			}
			combined := strings.Join(snapshotOutputHints(textStyle{color: color}, path, database, "run-1"), "\n")
			if !strings.Contains(combined, "edc report show") || !strings.Contains(combined, "edc history list") || strings.Contains(combined, T("snapshot.file_only_hint")) {
				t.Fatalf("file+DB guidance is incomplete: %q", combined)
			}
		}
	}
}

func TestSnapshotAndHistoryHelpIncludeDefaultDatabase(t *testing.T) {
	path, err := defaultHistoryPath()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"snapshot", "history"} {
		var help strings.Builder
		if !printCommandHelp(&help, name) || !strings.Contains(help.String(), path) || !strings.Contains(help.String(), "edc report list") || !strings.Contains(help.String(), "edc report show") {
			t.Fatalf("%s help does not explain file browsing or database location: %s", name, help.String())
		}
	}
}

func TestSnapshotContentSummaryUsesCollectedResults(t *testing.T) {
	restore := currentLanguage()
	defer setLanguage(restore)
	results := []Result{
		{Probe: "info.host", Status: StatusPass},
		{Probe: "info.memory", Status: StatusWarn},
		{Probe: "info.disk:/", Status: StatusPass},
		{Probe: "info.disk:/data", Status: StatusWarn},
		{Probe: "info.pressure", Status: StatusSkip},
		{Probe: "audit", Status: StatusSkip},
		{Probe: "changes.packages", Status: StatusFail},
		{Probe: "changes.etc", Status: StatusSkip},
	}
	for _, language := range []string{"en", "ko", "ja"} {
		setLanguage(language)
		for _, color := range []bool{false, true} {
			lines := snapshotContentLines(results, color)
			if len(lines) != 7 {
				t.Fatalf("summary should show only the six collected sections: %q", lines)
			}
			for _, check := range []struct {
				line int
				key  string
				want []string
			}{{1, "host", []string{"1 pass"}}, {2, "memory", []string{"1 warn"}}, {3, "disk", []string{"1 pass", "1 warn"}}, {4, "pressure", []string{"1 skip"}}, {5, "audit", []string{"1 skip"}}, {6, "changes", []string{"1 fail", "1 skip"}}} {
				if !strings.Contains(lines[check.line], T("snapshot.contents."+check.key)) {
					t.Fatalf("missing section description: %q", lines[check.line])
				}
				for _, count := range check.want {
					if !strings.Contains(lines[check.line], count) {
						t.Fatalf("wrong collection status: %q", lines[check.line])
					}
				}
				if !color && strings.Contains(lines[check.line], "\x1b[") {
					t.Fatal("plain output contains ANSI")
				}
			}
			withDu := append(append([]Result{}, results...), Result{Probe: duProbeID + ":/var", Status: StatusPass}, Result{Probe: duProbeID + ":/tmp", Status: StatusSkip})
			lines = snapshotContentLines(withDu, color)
			last := lines[len(lines)-1]
			if len(lines) != 8 || !strings.Contains(last, T("snapshot.contents.du")) || !strings.Contains(last, "1 pass") || !strings.Contains(last, "1 skip") {
				t.Fatalf("optional du results were not grouped: %q", lines)
			}
		}
	}
}

func TestSnapshotDefaultsToDatabaseAndSupportsFileOnly(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	defaultPath := filepath.Join(state, "edc", "history.db")
	customPath, err := filepath.Abs("custom history.db")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name string
		args []string
		want string
		fail bool
	}{
		{name: "default", want: defaultPath},
		{name: "JSON plus default DB", args: []string{"--output", "state.json"}, want: defaultPath},
		{name: "stdout plus default DB", args: []string{"--output", "-"}, want: defaultPath},
		{name: "legacy short write", args: []string{"-w"}, want: defaultPath},
		{name: "legacy long write", args: []string{"--write"}, want: defaultPath},
		{name: "custom DB", args: []string{"-w", "custom history.db"}, want: customPath},
		{name: "custom DB and JSON", args: []string{"--write=custom history.db", "--output", "state.json"}, want: customPath},
		{name: "JSON only", args: []string{"--no-write", "--output", "state.json"}},
		{name: "stdout only", args: []string{"--output", "-", "--no-write"}},
		{name: "no-write false", args: []string{"--no-write=false"}, want: defaultPath},
		{name: "no destination", args: []string{"--no-write"}, fail: true},
		{name: "conflicting default write", args: []string{"--no-write", "-w", "--output", "state.json"}, fail: true},
		{name: "conflicting custom write", args: []string{"-w", "custom.db", "--output", "state.json", "--no-write"}, fail: true},
		{name: "empty explicit write", args: []string{"--write="}, fail: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			set := newFlagSet("snapshot")
			output := set.String("output", "", "")
			path := set.String("write", "", "")
			set.StringVar(path, "w", "", "")
			noWrite := set.Bool("no-write", false, "")
			args, defaultWrite := normalizeTopWriteArgs(test.args, set)
			if err := set.Parse(args); err != nil {
				t.Fatal(err)
			}
			requested := false
			set.Visit(func(f *flag.Flag) {
				if f.Name == "w" || f.Name == "write" {
					requested = true
				}
			})
			got, err := snapshotDatabasePath(*path, *output, *noWrite, requested, defaultWrite)
			if (err != nil) != test.fail || !test.fail && got != test.want {
				t.Fatalf("destination=%q err=%v, want=%q fail=%v", got, err, test.want, test.fail)
			}
		})
	}
	if _, err := os.Stat(defaultPath); !os.IsNotExist(err) {
		t.Fatal("resolving snapshot destinations unexpectedly created a database")
	}
}
