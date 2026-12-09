package edc

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"
)

func TestTopServeHistoryQuery(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	query, ok := parseTopServeHistoryQuery("", now)
	if !ok || !query.to.Equal(now) || !query.from.Equal(now.Add(-time.Hour)) || query.limit != topServeHistoryDefault {
		t.Fatalf("default query = %+v %v", query, ok)
	}
	query, ok = parseTopServeHistoryQuery("from=2026-12-08T09:00:00Z&to=2026-12-08T09:30:00Z&limit=5", now)
	if !ok || query.limit != 5 || query.to.Sub(query.from) != 30*time.Minute {
		t.Fatalf("query = %+v %v", query, ok)
	}
	query, ok = parseTopServeHistoryQuery("step=5m", now)
	if !ok || query.step != 5*time.Minute {
		t.Fatalf("step query = %+v %v", query, ok)
	}
	for _, raw := range []string{
		"step=500ms", "step=x", "step=0s",
		"from=yesterday", "to=2026-12-08", "limit=0", "limit=2001", "limit=x", "top=5", "from=a&from=b",
		"from=2026-12-08T10:00:00Z&to=2026-12-08T09:00:00Z", "from=2026-12-08T09:00:00Z&to=2026-12-08T09:00:00Z", "%zz",
	} {
		if _, ok := parseTopServeHistoryQuery(raw, now); ok {
			t.Errorf("%q: accepted", raw)
		}
	}
}

func topServeHistoryGet(t *testing.T, server *httptest.Server, query url.Values) (int, topServeHistoryReply) {
	t.Helper()
	response := topServeGet(t, server, topServeHistoryPath+"?"+query.Encode())
	defer response.Body.Close()
	var reply topServeHistoryReply
	if response.StatusCode == http.StatusOK {
		if err := json.NewDecoder(response.Body).Decode(&reply); err != nil {
			t.Fatal(err)
		}
	}
	return response.StatusCode, reply
}

func TestTopServeHistoryPagesServeSamplesOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.db")
	other := topHistoryFixture(t, path)
	base := time.Now().UTC().Truncate(time.Second)
	sample := historyFixtureSample(1, 90, topProcess{PID: 7})
	sample.Time = base.Add(5 * time.Second)
	if err := other.Record(sample); err != nil {
		t.Fatal(err)
	}
	if err := other.Close("finished"); err != nil {
		t.Fatal(err)
	}
	recording := topServeTestRecording(t, path, 10*time.Second, time.Second, time.Hour, 3)
	for second := 0; second <= 30; second += 10 {
		if err := recording.observe(topServeTestSnapshot(base.Add(time.Duration(second)*time.Second), 5)); err != nil {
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
	server := httptest.NewServer(newTopServeHandler(topServeTestToken, hub, &topServeHistory{db: db, name: "web-1"}))
	t.Cleanup(func() {
		hub.Close()
		server.Close()
	})

	window := url.Values{"from": {base.Add(-time.Minute).Format(time.RFC3339)}, "to": {base.Add(time.Minute).Format(time.RFC3339)}}
	window.Set("limit", "2")
	code, first := topServeHistoryGet(t, server, window)
	if code != http.StatusOK || first.Name != "web-1" || first.SchemaVersion != topServeSchemaVersion || len(first.Samples) != 2 || first.Next == nil {
		t.Fatalf("first page: %d %+v", code, first)
	}
	if !first.Samples[0].Time.Before(first.Samples[1].Time) || first.Samples[0].WindowS != 10 || first.Samples[0].Hostname != "fixture" {
		t.Fatalf("first page samples: %+v", first.Samples)
	}
	window.Set("from", first.Next.Format(time.RFC3339Nano))
	code, second := topServeHistoryGet(t, server, window)
	if code != http.StatusOK || len(second.Samples) != 1 || second.Next != nil || !second.Samples[0].Time.After(first.Samples[1].Time) {
		t.Fatalf("second page: %d %+v", code, second)
	}
	data, _ := json.Marshal(first.Samples[0])
	var fields map[string]json.RawMessage
	json.Unmarshal(data, &fields)
	if _, ok := fields["processes"]; ok {
		t.Fatalf("a history sample carries processes: %s", data)
	}

	code, empty := topServeHistoryGet(t, server, url.Values{"from": {base.Add(-time.Hour).Format(time.RFC3339)}, "to": {base.Add(-30 * time.Minute).Format(time.RFC3339)}})
	if code != http.StatusOK || empty.Samples == nil || len(empty.Samples) != 0 {
		t.Fatalf("empty window: %d %+v", code, empty)
	}
	steps := url.Values{"from": {base.Add(-time.Minute).Format(time.RFC3339)}, "to": {base.Add(time.Minute).Format(time.RFC3339)}, "step": {"1h"}}
	code, grouped := topServeHistoryGet(t, server, steps)
	total := 0
	for _, bucket := range grouped.Buckets {
		total += bucket.Count
	}
	if code != http.StatusOK || grouped.StepS != 3600 || total != len(first.Samples)+len(second.Samples) {
		t.Fatalf("step reply counts %d samples, want the %d of serve: %d %+v", total, len(first.Samples)+len(second.Samples), code, grouped)
	}
	if code, _ := topServeHistoryGet(t, server, url.Values{"limit": {"0"}}); code != http.StatusBadRequest {
		t.Fatalf("bad limit: %d", code)
	}
	response := topServeRequest(t, http.MethodGet, server.URL+topServeHistoryPath, "")
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no token: %d", response.StatusCode)
	}
}

func TestTopServeHistoryPagesThroughSamplesOfOneTime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.db")
	recording := topServeTestRecording(t, path, 10*time.Second, time.Second, time.Hour, 0)
	base := time.Now().UTC().Truncate(time.Second)
	for _, offset := range []time.Duration{0, time.Second, time.Second, time.Second, 2 * time.Second} {
		sample := historyFixtureSample(1, 50, topProcess{PID: 1})
		sample.Time, sample.Processes = base.Add(offset), nil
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
	history := &topServeHistory{db: db, name: "web-1"}
	query := topServeHistoryQuery{from: base.Add(-time.Minute), to: base.Add(time.Minute), limit: 2}
	var pages [][]int
	for page := 0; page < 6; page++ {
		reply, err := history.read(context.Background(), query)
		if err != nil {
			t.Fatal(err)
		}
		var seconds []int
		for _, sample := range reply.Samples {
			seconds = append(seconds, int(sample.Time.Sub(base)/time.Second))
		}
		pages = append(pages, seconds)
		if reply.Next == nil {
			break
		}
		if !reply.Next.After(query.from) {
			t.Fatalf("next %v does not move past from %v: pages %v", reply.Next, query.from, pages)
		}
		query.from = *reply.Next
	}
	if got := fmt.Sprint(pages); got != "[[0] [1 1 1] [2]]" {
		t.Fatalf("pages = %s, want every sample once", got)
	}
}

func TestTopServeHistoryAbsentWithoutWrite(t *testing.T) {
	server, _ := topServeTestServer(t)
	response := topServeGet(t, server, topServeHistoryPath)
	response.Body.Close()
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("status %d, want 404", response.StatusCode)
	}
}
