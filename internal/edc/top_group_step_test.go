package edc

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// topGroupStepBuckets는 /v1/history의 sample을 직접 묶은 기대값이다. serve의 구간 값은 이것과 같아야 한다.
func topGroupStepBuckets(t *testing.T, samples []topServeHistorySample, step time.Duration) []topServeHistoryBucket {
	t.Helper()
	var buckets []topServeHistoryBucket
	var summary topGroupHistorySummary
	var current time.Time
	flush := func() {
		if summary.samples > 0 {
			buckets = append(buckets, topServeHistoryBucket{Start: current, Count: summary.samples, CPU: summary.cpu.span(),
				Memory: summary.memory.span(), Load: summary.load.span(), Disk: summary.disk.span(), Net: summary.net.span()})
		}
		summary = topGroupHistorySummary{}
	}
	for _, sample := range samples {
		start := sample.Time.Truncate(step)
		if !start.Equal(current) {
			flush()
			current = start
		}
		data, _ := json.Marshal(sample)
		var metrics topGroupMetrics
		if err := json.Unmarshal(data, &metrics); err != nil {
			t.Fatal(err)
		}
		summary.add(metrics)
	}
	flush()
	return buckets
}

func topGroupStepLines(t *testing.T, output, host string) []topServeHistoryBucket {
	t.Helper()
	var buckets []topServeHistoryBucket
	for _, line := range topGroupHistoryLines(t, output) {
		if line.Host != host || line.Bucket == nil {
			continue
		}
		var bucket topServeHistoryBucket
		if err := json.Unmarshal(line.Bucket, &bucket); err != nil {
			t.Fatal(err)
		}
		buckets = append(buckets, bucket)
	}
	return buckets
}

func topGroupStepEqual(got, want []topServeHistoryBucket) bool {
	if len(got) != len(want) {
		return false
	}
	near := func(a, b topServeHistoryRange) bool {
		return math.Abs(a.Avg-b.Avg) < 1e-9 && math.Abs(a.Max-b.Max) < 1e-9
	}
	for index := range got {
		g, w := got[index], want[index]
		if !g.Start.Equal(w.Start) || g.Count != w.Count || !near(g.CPU, w.CPU) || !near(g.Memory, w.Memory) || !near(g.Load, w.Load) || !near(g.Disk, w.Disk) || !near(g.Net, w.Net) {
			return false
		}
	}
	return true
}

func TestTopGroupStepMatchesSamples(t *testing.T) {
	// 첫 표본이 구간 중간에서 시작해 첫 구간과 마지막 구간이 잘린다.
	base := time.Now().UTC().Truncate(time.Minute).Add(-10*time.Minute + 3*time.Second)
	cpus := make([]float64, 95)
	for index := range cpus {
		cpus[index] = float64(15 + (index*7)%60)
	}
	handler, history := topGroupHistoryHandler(t, "a", base, cpus)
	fixture := newTopGroupFixture(t, map[string]http.Handler{"a": handler}, "a")
	options := topGroupHistoryOptions(fixture, base, topGroupHistoryLimit, true)
	options.step = 10 * time.Second
	if code := runTopGroup(options); code != 0 {
		t.Fatalf("exit %d, stderr %s", code, fixture.stderr)
	}
	reply, err := history.read(context.Background(), topServeHistoryQuery{from: options.from, to: options.to, limit: topServeHistoryMax})
	if err != nil || reply.Next != nil {
		t.Fatalf("one read: %v %v", err, reply.Next)
	}
	want := topGroupStepBuckets(t, reply.Samples, options.step)
	got := topGroupStepLines(t, fixture.stdout.String(), "a")
	if len(want) != 10 || want[0].Count != 7 || want[len(want)-1].Count != 8 {
		t.Fatalf("fixture buckets %+v", want)
	}
	if !topGroupStepEqual(got, want) {
		t.Fatalf("serve buckets\n%+v\nwant\n%+v", got, want)
	}
	if hits := fixture.hits.Load(); hits != 1 {
		t.Fatalf("%d requests for 10 buckets", hits)
	}
}

// 재지 못한 disk와 network 지표는 column이 NULL이고 sample에는 0으로 나간다. 구간 값도 0으로 세야 두 응답이 맞는다.
func TestTopServeStepReadsUnmeasuredMetricsLikeSamples(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.db")
	base := time.Now().UTC().Truncate(time.Minute).Add(-10 * time.Minute)
	recording := topServeTestRecording(t, path, 10*time.Second, time.Second, time.Hour, 0)
	snapshot := func(index int) resourceSnapshot {
		total := uint64(1000 * (index + 1) * (index + 1))
		return resourceSnapshot{TakenAt: base.Add(time.Duration(index-1) * time.Second), CPUTotal: total, CPUUser: total / 4,
			DiskRead: total, DiskWrite: 2 * total, NetInterfaces: []netInterfaceCounters{{Name: "eth0", BytesIn: 3 * total, BytesOut: total}}}
	}
	for index := range 4 {
		previous, current := snapshot(index), snapshot(index+1)
		current.DiskMissing, current.NetMissing = index%2 == 1, index%2 == 0
		sample := newHistoryTopSample(hostDetails{}, previous, current, calculateRate(previous, current), "")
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
	defer db.Close()
	var disk, network int
	if err := db.QueryRow("SELECT count(*) FILTER (WHERE disk_read_bytes_per_s IS NULL AND net_in_bytes_per_s > 0), count(*) FILTER (WHERE net_in_bytes_per_s IS NULL AND disk_read_bytes_per_s > 0) FROM top_samples").Scan(&disk, &network); err != nil || disk != 2 || network != 2 {
		t.Fatalf("rows without disk = %d, without network = %d, %v", disk, network, err)
	}
	history := &topServeHistory{db: db, name: "a"}
	query := topServeHistoryQuery{from: base, to: base.Add(time.Minute), limit: 10}
	samples, err := history.read(context.Background(), query)
	if err != nil {
		t.Fatal(err)
	}
	query.step = 2 * time.Second
	steps, err := history.read(context.Background(), query)
	if want := topGroupStepBuckets(t, samples.Samples, query.step); err != nil || len(want) != 2 || !topGroupStepEqual(steps.Buckets, want) {
		t.Fatalf("buckets %+v, want %+v, %v", steps.Buckets, want, err)
	}
}

func TestTopServeStepUsesTheMetricsIndex(t *testing.T) {
	db, err := openHistoryDB(filepath.Join(t.TempDir(), "history.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query("EXPLAIN QUERY PLAN "+topServeStepQuery(), 0, 1, historySourceServe)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if text := strings.Join(plan, "\n"); !strings.Contains(text, "COVERING INDEX top_time_metrics") || strings.Contains(text, "TEMP B-TREE") {
		t.Fatalf("plan:\n%s", text)
	}
}

func TestTopGroupStepLimitContinues(t *testing.T) {
	base := time.Now().UTC().Truncate(time.Minute).Add(-10 * time.Minute)
	handler, _ := topGroupHistoryHandler(t, "a", base, make([]float64, 50))
	fixture := newTopGroupFixture(t, map[string]http.Handler{"a": handler}, "a")
	options := topGroupHistoryOptions(fixture, base, topGroupHistoryLimit, true)
	options.step = 10 * time.Second
	if code := runTopGroup(options); code != 0 {
		t.Fatalf("exit %d", code)
	}
	whole := topGroupStepLines(t, fixture.stdout.String(), "a")
	fixture.stdout.Reset()
	options.limit = 3
	if code := runTopGroup(options); code != 0 {
		t.Fatalf("exit %d", code)
	}
	lines := topGroupHistoryLines(t, fixture.stdout.String())
	end := lines[len(lines)-1]
	first := topGroupStepLines(t, fixture.stdout.String(), "a")
	if len(first) != 3 || end.State != topGroupStateTruncated || end.Next == nil || !end.Next.Equal(base.Add(30*time.Second)) {
		t.Fatalf("limited run: %s", fixture.stdout)
	}
	fixture.stdout.Reset()
	options.from, options.limit = *end.Next, topGroupHistoryLimit
	if code := runTopGroup(options); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if rest := topGroupStepLines(t, fixture.stdout.String(), "a"); !topGroupStepEqual(append(first, rest...), whole) {
		t.Fatalf("limit and continue %+v, one run %+v", append(first, rest...), whole)
	}
}

func TestTopGroupStepRowBudgetEndsPagesEarly(t *testing.T) {
	base := time.Now().UTC().Truncate(time.Minute).Add(-10 * time.Minute)
	handler, history := topGroupHistoryHandler(t, "a", base, make([]float64, 50))
	fixture := newTopGroupFixture(t, map[string]http.Handler{"a": handler}, "a")
	options := topGroupHistoryOptions(fixture, base, topGroupHistoryLimit, true)
	options.step = 10 * time.Second
	if code := runTopGroup(options); code != 0 {
		t.Fatalf("exit %d", code)
	}
	whole := topGroupStepLines(t, fixture.stdout.String(), "a")
	saved := topServeHistoryStepRows
	topServeHistoryStepRows = 15
	t.Cleanup(func() { topServeHistoryStepRows = saved })
	reply, err := history.read(context.Background(), topServeHistoryQuery{from: options.from, to: options.to, limit: 200, step: options.step})
	if err != nil || len(reply.Buckets) != 2 || reply.Next == nil || !reply.Next.Equal(base.Add(20*time.Second)) {
		t.Fatalf("budget page: %v %+v", err, reply)
	}
	fixture.stdout.Reset()
	fixture.hits.Store(0)
	if code := runTopGroup(options); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if got := topGroupStepLines(t, fixture.stdout.String(), "a"); !topGroupStepEqual(got, whole) || fixture.hits.Load() != 3 {
		t.Fatalf("%d pages gave %+v, want %+v", fixture.hits.Load(), got, whole)
	}
}

func TestTopGroupStepOldServe(t *testing.T) {
	old := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("step") {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		w.Write([]byte(`{"schema_version":1,"samples":[]}`))
	})
	// step을 무시하고 sample을 보내는 serve는 step_s가 없다.
	ignoring := topGroupServe(http.StatusOK, topGroupHistoryPageBody(nil))
	fixture := newTopGroupFixture(t, map[string]http.Handler{"old": old, "ignoring": ignoring}, "old", "ignoring")
	options := topGroupHistoryOptions(fixture, time.Now(), topGroupHistoryLimit, true)
	options.step = time.Minute
	if code := runTopGroup(options); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	states := map[string]topGroupHistoryLine{}
	for _, line := range topGroupHistoryLines(t, fixture.stdout.String()) {
		states[line.Host] = line
	}
	if line := states["old"]; line.State != topGroupStateUnsupported || line.Detail != T("topgroup.detail.step_unsupported") {
		t.Fatalf("old serve: %+v", line)
	}
	if line := states["ignoring"]; line.State != topGroupStateInvalid {
		t.Fatalf("serve that ignores step: %+v", line)
	}
}

func TestTopGroupStepTable(t *testing.T) {
	base := time.Now().UTC().Truncate(time.Minute).Add(-10 * time.Minute)
	busy, _ := topGroupHistoryHandler(t, "busy", base, []float64{20, 40, 60, 80})
	quiet, _ := topGroupHistoryHandler(t, "quiet", base.Add(-24*time.Hour), []float64{50})
	fixture := newTopGroupFixture(t, map[string]http.Handler{
		"busy": busy, "quiet": quiet, "denied": topGroupServe(http.StatusUnauthorized, nil),
	}, "busy", "quiet", "denied")
	options := topGroupHistoryOptions(fixture, base, topGroupHistoryLimit, false)
	options.step = 2 * time.Second
	if code := runTopGroup(options); code != 1 {
		t.Fatalf("exit %d, want 1 for the denied host", code)
	}
	output := strings.Split(strings.TrimSpace(fixture.stdout.String()), "\n")
	if len(output) != 1+2+1+1 {
		t.Fatalf("rows:\n%s", fixture.stdout)
	}
	first := strings.Join(strings.Fields(output[1]), " ")
	want := "busy " + T("topgroup.state.ok") + " " + base.In(time.Local).Format("01-02 15:04:05") + " 2 30.0/40.0 92.0/92.0"
	if !strings.HasPrefix(first, want) {
		t.Fatalf("first bucket row %q, want prefix %q", first, want)
	}
	if !strings.HasPrefix(strings.Join(strings.Fields(output[3]), " "), "quiet "+T("topgroup.state.ok")+" - -") {
		t.Fatalf("a host without buckets has no row: %q", output[3])
	}
	if !strings.HasPrefix(strings.Join(strings.Fields(output[4]), " "), "denied "+T("topgroup.state.unauthorized")) {
		t.Fatalf("denied row %q", output[4])
	}
}
