package edc

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// topGroupHistoryHandler는 cpus마다 sample 하나를 1초 간격으로 기록한 DB에 실제 serve 핸들러를 붙인다.
func topGroupHistoryHandler(t *testing.T, name string, base time.Time, cpus []float64) (http.Handler, *topServeHistory) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "history.db")
	recording := topServeTestRecording(t, path, 10*time.Second, time.Second, time.Hour, 0)
	for index, cpu := range cpus {
		sample := historyFixtureSample(1, cpu, topProcess{PID: 1})
		sample.Time, sample.Processes = base.Add(time.Duration(index)*time.Second), nil
		// Record는 대기열이 차면 실패하므로, 수백 건을 쓰는 시험은 쓰기 goroutine이 따라올 때까지 기다린다.
		for len(recording.recorder.queue) >= historyQueueSize/2 {
			time.Sleep(time.Millisecond)
		}
		if err := recording.recorder.Record(sample); err != nil {
			t.Fatal(err)
		}
	}
	if err := recording.recorder.Close("finished"); err != nil {
		t.Fatal(err)
	}
	db, err := openHistoryDB(path, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	hub := newTopServeHub()
	t.Cleanup(hub.Close)
	history := &topServeHistory{db: db, name: name}
	return newTopServeHandler(topGroupTestToken, hub, history), history
}

func topGroupHistoryOptions(fixture topGroupFixture, base time.Time, limit int, json bool) topGroupOptions {
	options := fixture.options
	options.history, options.json, options.jsonPath = true, json, ""
	if json {
		options.jsonPath = "-"
	}
	options.from, options.to, options.limit = base.Add(-time.Minute), base.Add(time.Hour), limit
	return options
}

func topGroupHistoryLines(t *testing.T, output string) []topGroupHistoryLine {
	t.Helper()
	var lines []topGroupHistoryLine
	for _, text := range strings.Split(strings.TrimSpace(output), "\n") {
		var line topGroupHistoryLine
		if err := json.Unmarshal([]byte(text), &line); err != nil {
			t.Fatalf("line %q: %v", text, err)
		}
		lines = append(lines, line)
	}
	return lines
}

func topGroupHistoryTimes(t *testing.T, lines []topGroupHistoryLine, host string) []time.Time {
	t.Helper()
	var times []time.Time
	for _, line := range lines {
		if line.Host != host || line.Sample == nil {
			continue
		}
		var sample topServeHistorySample
		if err := json.Unmarshal(line.Sample, &sample); err != nil {
			t.Fatal(err)
		}
		times = append(times, sample.Time)
	}
	return times
}

func TestTopGroupHistoryPagesMatchOneRead(t *testing.T) {
	base := time.Now().UTC().Truncate(time.Second).Add(-10 * time.Minute)
	cpus := make([]float64, 2*topGroupHistoryPage+50)
	for index := range cpus {
		cpus[index] = float64(20 + index%50)
	}
	long, history := topGroupHistoryHandler(t, "a", base, cpus)
	short, _ := topGroupHistoryHandler(t, "b", base, []float64{30, 40, 50})
	fixture := newTopGroupFixture(t, map[string]http.Handler{"a": long, "b": short}, "a", "b")
	options := topGroupHistoryOptions(fixture, base, topGroupHistoryLimit, true)
	if code := runTopGroup(options); code != 0 {
		t.Fatalf("exit %d, stderr %s", code, fixture.stderr)
	}
	lines := topGroupHistoryLines(t, fixture.stdout.String())
	for _, line := range lines {
		if line.State != topGroupStateOK || line.Sample == nil {
			t.Fatalf("line %+v, want only ok samples", line)
		}
	}
	got := topGroupHistoryTimes(t, lines, "a")
	reply, err := history.read(context.Background(), topServeHistoryQuery{from: options.from, to: options.to, limit: topServeHistoryMax})
	if err != nil || reply.Next != nil {
		t.Fatalf("one read: %v %v", err, reply.Next)
	}
	if len(got) != len(reply.Samples) || len(got) != len(cpus) {
		t.Fatalf("paged %d samples, one read %d, recorded %d", len(got), len(reply.Samples), len(cpus))
	}
	for index, sample := range reply.Samples {
		if !got[index].Equal(sample.Time) {
			t.Fatalf("sample %d at %v, one read has %v", index, got[index], sample.Time)
		}
	}
	if len(topGroupHistoryTimes(t, lines, "b")) != 3 {
		t.Fatalf("host b: %s", fixture.stdout)
	}
	if hits := fixture.hits.Load(); hits != 4 {
		t.Fatalf("%d requests, want 3 pages for a and 1 for b", hits)
	}
}

func TestTopGroupHistoryTableSummary(t *testing.T) {
	base := time.Now().UTC().Truncate(time.Second).Add(-10 * time.Minute)
	busy, _ := topGroupHistoryHandler(t, "busy", base, []float64{20, 40, 60})
	empty, _ := topGroupHistoryHandler(t, "empty", base.Add(-24*time.Hour), []float64{50})
	fixture := newTopGroupFixture(t, map[string]http.Handler{
		"busy": busy, "empty": empty,
		"plain":  topGroupServe(http.StatusNotFound, []byte("404 page not found\n")),
		"denied": topGroupServe(http.StatusUnauthorized, nil),
	}, "busy", "empty", "plain", "denied")
	if code := runTopGroup(topGroupHistoryOptions(fixture, base, topGroupHistoryLimit, false)); code != 1 {
		t.Fatalf("exit %d, want 1 for the hosts that failed", code)
	}
	rows := map[string][]string{}
	for _, line := range strings.Split(strings.TrimSpace(fixture.stdout.String()), "\n")[1:] {
		fields := strings.Fields(line)
		rows[fields[0]] = fields
	}
	if got := strings.Join(rows["busy"][1:5], " "); got != "ok 3 40.0/60.0 92.0/92.0" {
		t.Fatalf("busy row %q", rows["busy"])
	}
	if got := strings.Join(rows["empty"][1:4], " "); got != "ok 0 -" {
		t.Fatalf("empty row %q", rows["empty"])
	}
	if !strings.Contains(fixture.stdout.String(), T("topgroup.state.no_history")) || !strings.Contains(fixture.stdout.String(), T("topgroup.detail.no_history")) {
		t.Fatalf("a serve without -w is not named:\n%s", fixture.stdout)
	}
	if rows["denied"][1] != T("topgroup.state.unauthorized") {
		t.Fatalf("denied row %q", rows["denied"])
	}
}

func TestTopGroupHistoryLimit(t *testing.T) {
	base := time.Now().UTC().Truncate(time.Second).Add(-10 * time.Minute)
	handler, _ := topGroupHistoryHandler(t, "a", base, []float64{10, 20, 30, 40, 50})
	fixture := newTopGroupFixture(t, map[string]http.Handler{"a": handler}, "a")
	if code := runTopGroup(topGroupHistoryOptions(fixture, base, 5, true)); code != 0 {
		t.Fatalf("limit equal to the samples: exit %d", code)
	}
	lines := topGroupHistoryLines(t, fixture.stdout.String())
	if len(lines) != 5 || lines[4].State != topGroupStateOK {
		t.Fatalf("limit equal to the samples must not truncate: %s", fixture.stdout)
	}

	fixture.stdout.Reset()
	if code := runTopGroup(topGroupHistoryOptions(fixture, base, 3, true)); code != 0 {
		t.Fatalf("truncated: exit %d", code)
	}
	lines = topGroupHistoryLines(t, fixture.stdout.String())
	last := lines[len(lines)-1]
	if len(lines) != 4 || last.State != topGroupStateTruncated || last.Next == nil || !last.Next.Equal(base.Add(3*time.Second)) || last.Sample != nil {
		t.Fatalf("truncated lines: %s", fixture.stdout)
	}
	if !strings.Contains(last.Detail, last.Next.Format(time.RFC3339Nano)) {
		t.Fatalf("detail %q does not name the next --from", last.Detail)
	}
}

// topGroupHistoryPageBody는 sample 하나와 next를 담은 /v1/history 본문이다.
func topGroupHistoryPageBody(next *time.Time) []byte {
	reply := map[string]any{"schema_version": topServeSchemaVersion, "samples": []json.RawMessage{topGroupSampleBody("a", nil)}}
	if next != nil {
		reply["next"] = next
	}
	data, _ := json.Marshal(reply)
	return data
}

func TestTopGroupHistoryFailsMidway(t *testing.T) {
	base := time.Now().UTC().Truncate(time.Second).Add(-10 * time.Minute)
	var calls atomic.Int32
	next := base.Add(time.Second)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Write(topGroupHistoryPageBody(&next))
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	})
	fixture := newTopGroupFixture(t, map[string]http.Handler{"a": handler}, "a")
	if code := runTopGroup(topGroupHistoryOptions(fixture, base, topGroupHistoryLimit, true)); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	lines := topGroupHistoryLines(t, fixture.stdout.String())
	if len(lines) != 2 || lines[0].State != topGroupStateOK || lines[1].State != topGroupStateInvalid || !strings.Contains(lines[1].Detail, "500") {
		t.Fatalf("lines: %s", fixture.stdout)
	}
}

func TestTopGroupHistoryStopsWhenNextStalls(t *testing.T) {
	base := time.Now().UTC().Truncate(time.Second).Add(-10 * time.Minute)
	stuck := base.Add(-time.Minute)
	fixture := newTopGroupFixture(t, map[string]http.Handler{"a": topGroupServe(http.StatusOK, topGroupHistoryPageBody(&stuck))}, "a")
	if code := runTopGroup(topGroupHistoryOptions(fixture, base, topGroupHistoryLimit, true)); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if hits := fixture.hits.Load(); hits != 1 {
		t.Fatalf("%d requests for a next that does not move", hits)
	}
	lines := topGroupHistoryLines(t, fixture.stdout.String())
	if last := lines[len(lines)-1]; last.State != topGroupStateInvalid || last.Detail != T("topgroup.detail.stalled") {
		t.Fatalf("last line %+v", last)
	}
}

func TestTopGroupHistoryStopsOnEmptyPageWithNext(t *testing.T) {
	var calls atomic.Int64
	base := time.Now().UTC().Truncate(time.Second).Add(-10 * time.Minute)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next := base.Add(time.Duration(calls.Add(1)) * time.Millisecond)
		data, _ := json.Marshal(map[string]any{"schema_version": topServeSchemaVersion, "samples": []json.RawMessage{}, "next": next})
		w.Write(data)
	})
	fixture := newTopGroupFixture(t, map[string]http.Handler{"a": handler}, "a")
	if code := runTopGroup(topGroupHistoryOptions(fixture, base, topGroupHistoryLimit, true)); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if calls.Load() != 1 {
		t.Fatalf("%d requests for empty pages", calls.Load())
	}
	lines := topGroupHistoryLines(t, fixture.stdout.String())
	if len(lines) != 1 || lines[0].State != topGroupStateInvalid || lines[0].Detail != T("topgroup.detail.stalled") {
		t.Fatalf("lines %s", fixture.stdout)
	}
}

func TestTopGroupHistorySchemaMismatch(t *testing.T) {
	body := []byte(fmt.Sprintf(`{"schema_version":%d,"samples":[]}`, topServeSchemaVersion+1))
	fixture := newTopGroupFixture(t, map[string]http.Handler{"a": topGroupServe(http.StatusOK, body)}, "a")
	if code := runTopGroup(topGroupHistoryOptions(fixture, time.Now(), topGroupHistoryLimit, true)); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if lines := topGroupHistoryLines(t, fixture.stdout.String()); lines[0].State != topGroupStateSchema {
		t.Fatalf("lines %s", fixture.stdout)
	}
}

func TestTopGroupHistoryRejectsLargeBody(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		chunk := []byte(strings.Repeat(" ", 1<<20))
		for written := 0; written <= topGroupHistoryBodyLimit; written += len(chunk) {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	})
	fixture := newTopGroupFixture(t, map[string]http.Handler{"a": handler}, "a")
	if code := runTopGroup(topGroupHistoryOptions(fixture, time.Now(), topGroupHistoryLimit, true)); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	lines := topGroupHistoryLines(t, fixture.stdout.String())
	if len(lines) != 1 || lines[0].State != topGroupStateInvalid || lines[0].Detail != T("topgroup.detail.too_large", topGroupHistoryBodyLimit) {
		t.Fatalf("lines %s", fixture.stdout)
	}
}

func TestTopGroupHistoryStopsWhenOutputCloses(t *testing.T) {
	base := time.Now().UTC().Truncate(time.Second).Add(-10 * time.Minute)
	handler, _ := topGroupHistoryHandler(t, "a", base, make([]float64, 2*topGroupHistoryPage+1))
	fixture := newTopGroupFixture(t, map[string]http.Handler{"a": handler}, "a")
	options := topGroupHistoryOptions(fixture, base, topGroupHistoryLimit, true)
	options.stdout = topGroupBrokenWriter{}
	if code := runTopGroup(options); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if hits := fixture.hits.Load(); hits != 1 {
		t.Fatalf("%d requests after the output closed", hits)
	}
	if !strings.Contains(fixture.stderr.String(), "disk full") {
		t.Fatalf("stderr %q", fixture.stderr)
	}
}

func TestTopGroupHistoryRange(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	from, to, err := topGroupHistoryRange(30*time.Minute, "", "", now)
	if err != nil || !to.Equal(now) || to.Sub(from) != 30*time.Minute {
		t.Fatalf("since: %v %v %v", from, to, err)
	}
	from, to, err = topGroupHistoryRange(0, "", "2026-12-08T09:00:00Z", now)
	if err != nil || !to.Equal(now.Add(-time.Hour)) || to.Sub(from) != topServeHistorySpan {
		t.Fatalf("to only: %v %v %v", from, to, err)
	}
	from, to, err = topGroupHistoryRange(0, "2026-12-08T08:00:00+09:00", "", now)
	if err != nil || !to.Equal(now) || !from.Equal(now.Add(-11*time.Hour)) || from.Location() != time.UTC {
		t.Fatalf("from only: %v %v %v", from, to, err)
	}
	for _, pair := range [][2]string{{"yesterday", ""}, {"", "2026-12-08"}, {"2026-12-08T10:00:00Z", "2026-12-08T10:00:00Z"}, {"2026-12-08T11:00:00Z", ""}} {
		if _, _, err := topGroupHistoryRange(0, pair[0], pair[1], now); err == nil {
			t.Errorf("%q: accepted", pair)
		}
	}
}

func TestCheckTopGroupHistory(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		given      []string
		group      bool
		since      time.Duration
		from, to   string
		limit      int
		step       time.Duration
		history    bool
		problem    string
		start, end time.Time
	}{
		{given: []string{"since"}, since: time.Hour, limit: 5, problem: T("observe.top.group_needed", "--since")},
		{given: []string{"from"}, from: "2026-12-08T09:00:00Z", limit: 5, problem: T("observe.top.group_needed", "--from")},
		{given: []string{"limit"}, limit: 5, problem: T("observe.top.group_needed", "--limit")},
		{given: []string{"limit"}, group: true, limit: 5, problem: T("observe.top.history_needed", "--limit")},
		{given: []string{"step"}, step: time.Minute, limit: 5, problem: T("observe.top.group_needed", "--step")},
		{given: []string{"step"}, group: true, step: time.Minute, limit: 5, problem: T("observe.top.history_needed", "--step")},
		{given: []string{"since", "step"}, group: true, since: time.Hour, step: 500 * time.Millisecond, limit: 5, history: true, problem: T("observe.top.step_minimum", topServeHistoryStepMin)},
		{given: []string{"since", "step"}, group: true, since: 30 * time.Minute, step: time.Second, limit: 5, history: true, start: now.Add(-30 * time.Minute), end: now},
		{given: []string{"since", "count"}, group: true, since: time.Hour, limit: 5, history: true, problem: T("observe.top.history_conflict", "--count")},
		{given: []string{"since", "interval"}, group: true, since: time.Hour, limit: 5, history: true, problem: T("observe.top.history_conflict", "--interval")},
		{given: []string{"to", "interactive"}, group: true, to: "2026-12-08T09:00:00Z", limit: 5, history: true, problem: T("observe.top.history_conflict", "--interactive")},
		{given: []string{"since", "top"}, group: true, since: time.Hour, limit: 5, history: true, problem: T("observe.top.history_conflict", "--top")},
		{given: []string{"since", "sort"}, group: true, since: time.Hour, limit: 5, history: true, problem: T("observe.top.history_conflict", "--sort")},
		{given: []string{"since", "to"}, group: true, since: time.Hour, to: "2026-12-08T09:00:00Z", limit: 5, history: true, problem: T("observe.top.since_conflict")},
		{given: []string{"since"}, group: true, limit: 5, history: true, problem: T("observe.top.since_minimum")},
		{given: []string{"since", "limit"}, group: true, since: time.Hour, history: true, problem: T("observe.top.limit_minimum")},
		{given: []string{"from"}, group: true, from: "yesterday", limit: 5, history: true, problem: T("history.error.time")},
		{group: true, limit: topGroupHistoryLimit},
		{given: []string{"since"}, group: true, since: 30 * time.Minute, limit: 5, history: true, start: now.Add(-30 * time.Minute), end: now},
		{given: []string{"from", "to"}, group: true, from: "2026-12-08T08:00:00Z", to: "2026-12-08T09:00:00Z", limit: 5, history: true,
			start: now.Add(-2 * time.Hour), end: now.Add(-time.Hour)},
	}
	for _, test := range cases {
		given := map[string]bool{}
		for _, name := range test.given {
			given[name] = true
		}
		history, start, end, problem := checkTopGroupHistory(given, test.group, test.since, test.from, test.to, test.limit, test.step, now)
		if history != test.history || problem != test.problem || !start.Equal(test.start) || !end.Equal(test.end) {
			t.Errorf("%v group=%v: got %v %v %v %q, want %v %v %v %q", test.given, test.group, history, start, end, problem, test.history, test.start, test.end, test.problem)
		}
	}
}

func TestTopGroupHistoryCancelWritesNoFailure(t *testing.T) {
	entered := make(chan struct{}, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		<-r.Context().Done()
	})
	fixture := newTopGroupFixture(t, map[string]http.Handler{"a": handler}, "a")
	options := topGroupHistoryOptions(fixture, time.Now(), topGroupHistoryLimit, true)
	options.stderr = fixture.stderr
	targets := []topGroupTarget{{name: "a", endpoint: options.endpoint(remoteHost{Name: "a"}, false, 0)}}
	client, err := newTopGroupClient("", topGroupTestToken)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-entered
		cancel()
	}()
	if code := runTopGroupHistory(ctx, options, client, targets, fixture.stdout); code != 1 {
		t.Fatalf("exit %d after Ctrl-C, want 1 for an incomplete read", code)
	}
	if fixture.stdout.Len() != 0 {
		t.Fatalf("a cancelled read wrote %q", fixture.stdout)
	}
}

func TestTopGroupHistoryTableShowsTruncated(t *testing.T) {
	// 시각에 따라 걸치는 구간 수가 달라 권하는 step도 바뀐다. 시작을 정시에 맞춰 늘 같은 값이 나오게 한다.
	base := time.Now().UTC().Truncate(time.Hour).Add(-24 * time.Hour)
	handler, _ := topGroupHistoryHandler(t, "a", base, []float64{10, 20, 30})
	fixture := newTopGroupFixture(t, map[string]http.Handler{"a": handler}, "a")
	if code := runTopGroup(topGroupHistoryOptions(fixture, base, 2, false)); code != 0 {
		t.Fatalf("exit %d", code)
	}
	row := strings.Fields(strings.Split(strings.TrimSpace(fixture.stdout.String()), "\n")[1])
	if row[1] != T("topgroup.state.truncated") || row[2] != "2" || !strings.Contains(fixture.stdout.String(), T("topgroup.detail.truncated_samples", 2, 1, base.Add(2*time.Second).Format(time.RFC3339Nano))) {
		t.Fatalf("table:\n%s", fixture.stdout)
	}
}

// 권한 --step으로 다시 읽으면 구간 수가 limit을 넘지 않아야 한다.
func TestTopGroupHistoryStepHoursFitsTheLimit(t *testing.T) {
	day := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name     string
		from, to time.Time
		limit    int
		want     int64
	}{
		{"a week", day, day.Add(7 * 24 * time.Hour), topGroupHistoryLimit, 1},
		{"exactly the limit", day, day.Add(10 * time.Hour), 10, 1},
		{"one more period than the limit", day.Add(30 * time.Minute), day.Add(10*time.Hour + 30*time.Minute), 10, 2},
		{"500 days", day, day.Add(500 * 24 * time.Hour), topGroupHistoryLimit, 2},
		{"no step fits", day, day.Add(5000 * 24 * time.Hour), 3, 0},
	} {
		if got := topGroupHistoryStepHours(topGroupHistoryWindow{from: test.from, to: test.to, limit: test.limit}); got != test.want {
			t.Errorf("%s: step %dh, want %dh", test.name, got, test.want)
		}
	}
}

// 맞는 --step이 없으면 --step을 권하지 않는다.
func TestTopGroupHistoryTruncatedWithoutAFittingStep(t *testing.T) {
	base := time.Now().UTC().Truncate(time.Second).Add(-10 * time.Minute)
	handler, _ := topGroupHistoryHandler(t, "a", base, []float64{10, 20, 30})
	fixture := newTopGroupFixture(t, map[string]http.Handler{"a": handler}, "a")
	options := topGroupHistoryOptions(fixture, base, 2, false)
	options.from = base.Add(-5000 * 24 * time.Hour)
	if code := runTopGroup(options); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if text := fixture.stdout.String(); !strings.Contains(text, T("topgroup.detail.truncated", 2, base.Add(2*time.Second).Format(time.RFC3339Nano))) || strings.Contains(text, "--step") {
		t.Fatalf("table:\n%s", text)
	}
}
