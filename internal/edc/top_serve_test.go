package edc

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"flag"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const topServeTestToken = "0123456789abcdef-test-token"

func topServeTestFrame(index int) *topServeFrame {
	frame := &topServeFrame{sample: topServeSample{SchemaVersion: topServeSchemaVersion, Name: "web-1"}}
	frame.sample.Load1 = float64(index)
	frame.sample.Hostname, frame.sample.Time = "web-1", time.Unix(1700000000, 0).UTC()
	for pid := 1; pid <= 5; pid++ {
		frame.cpu = append(frame.cpu, topProcessSample{PID: pid, Command: "cpu"})
		frame.mem = append(frame.mem, topProcessSample{PID: 100 + pid, Command: "mem"})
	}
	return frame
}

func topServeTestServer(t *testing.T) (*httptest.Server, *topServeHub) {
	t.Helper()
	hub := newTopServeHub()
	server := httptest.NewServer(newTopServeHandler(topServeTestToken, hub, nil))
	t.Cleanup(func() {
		hub.Close()
		server.Close()
	})
	return server, hub
}

func topServeRequest(t *testing.T, method, url, header string) *http.Response {
	t.Helper()
	request, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if header != "" {
		request.Header.Set("Authorization", header)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { response.Body.Close() })
	return response
}

func topServeGet(t *testing.T, server *httptest.Server, path string) *http.Response {
	t.Helper()
	return topServeRequest(t, http.MethodGet, server.URL+path, "Bearer "+topServeTestToken)
}

func topServeTokenFile(t *testing.T, mode os.FileMode, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestTopServeStartRefusesBadToken(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent")
	cases := map[string]string{
		"missing": missing,
		"0644":    topServeTokenFile(t, 0o644, topServeTestToken),
		"short":   topServeTokenFile(t, 0o600, "short"),
	}
	for name, path := range cases {
		t.Run(name, func(t *testing.T) {
			// 포트 0이 열렸다면 listener가 남으므로, 열기 전에 끝났는지는 주소를 점유해 둔 채 확인한다.
			occupied, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer occupied.Close()
			if code := runTopServe([]string{"--listen", occupied.Addr().String(), "--token-file", path}, "test"); code != 2 {
				t.Fatalf("exit code = %d, want 2 (a listen failure would be 1)", code)
			}
		})
	}
}

func TestTopServeListenFailureExitsOne(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	path := topServeTokenFile(t, 0o600, topServeTestToken)
	if code := runTopServe([]string{"--listen", occupied.Addr().String(), "--token-file", path}, "test"); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
}

func TestTopServeFlagErrors(t *testing.T) {
	path := topServeTokenFile(t, 0o600, topServeTestToken)
	for name, args := range map[string][]string{
		"cert without key":              {"--token-file", path, "--tls-cert", "cert.pem"},
		"key without cert":              {"--token-file", path, "--tls-key", "key.pem"},
		"positional":                    {"--token-file", path, "extra"},
		"short interval":                {"--token-file", path, "--interval", "1ms"},
		"retain without write":          {"--token-file", path, "--retain", "3d"},
		"record interval without write": {"--token-file", path, "--record-interval", "30s"},
		"record top without write":      {"--token-file", path, "--record-top", "5"},
		"record interval too short":     {"--token-file", path, "-w", filepath.Join(t.TempDir(), "h.db"), "--interval", "5s", "--record-interval", "1s"},
		"record top out of range":       {"--token-file", path, "-w", filepath.Join(t.TempDir(), "h.db"), "--record-top", "101"},
		"bad retain":                    {"--token-file", path, "-w", filepath.Join(t.TempDir(), "h.db"), "--retain", "soon"},
		"unreadable cert":               {"--token-file", path, "--tls-cert", "/nonexistent/c.pem", "--tls-key", "/nonexistent/k.pem"},
	} {
		if code := runTopServe(args, "test"); code != 2 {
			t.Errorf("%s: exit code = %d, want 2", name, code)
		}
	}
}

func TestTopServeFlagSetHasNoTokenValueFlag(t *testing.T) {
	set, _ := newTopServeFlagSet()
	allowed := map[string]bool{"listen": true, "token-file": true, "name": true, "interval": true, "tls-cert": true, "tls-key": true, "write": true, "w": true,
		"record-interval": true, "record-top": true, "retain": true}
	set.VisitAll(func(option *flag.Flag) {
		if !allowed[option.Name] {
			t.Errorf("unexpected flag --%s", option.Name)
		}
	})
	if set.Lookup("token") != nil {
		t.Error("a flag takes the token value")
	}
}

func TestTopServeAuthentication(t *testing.T) {
	server, hub := topServeTestServer(t)
	hub.Publish(topServeTestFrame(1))
	for name, header := range map[string]string{"missing": "", "wrong": "Bearer other-token-0123456789"} {
		response := topServeRequest(t, http.MethodGet, server.URL+topServeSamplePath, header)
		body, _ := io.ReadAll(response.Body)
		if response.StatusCode != http.StatusUnauthorized || response.Header.Get("WWW-Authenticate") != "Bearer" || len(body) != 0 {
			t.Errorf("%s: status %d, header %q, body %q", name, response.StatusCode, response.Header.Get("WWW-Authenticate"), body)
		}
	}
	response := topServeRequest(t, http.MethodGet, server.URL+topServeSamplePath+"?token="+topServeTestToken, "")
	if response.StatusCode != http.StatusUnauthorized {
		t.Errorf("token in the query: status %d, want 401", response.StatusCode)
	}
}

func TestTopServeMethodAndPath(t *testing.T) {
	server, hub := topServeTestServer(t)
	hub.Publish(topServeTestFrame(1))
	header := "Bearer " + topServeTestToken
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		for _, path := range []string{topServeSamplePath, topServeStreamPath} {
			response := topServeRequest(t, method, server.URL+path, header)
			if response.StatusCode != http.StatusMethodNotAllowed || response.Header.Get("Allow") != "GET" {
				t.Errorf("%s %s: status %d, Allow %q", method, path, response.StatusCode, response.Header.Get("Allow"))
			}
		}
	}
	for _, path := range []string{"/v1/other", "/"} {
		if status := topServeGet(t, server, path).StatusCode; status != http.StatusNotFound {
			t.Errorf("GET %s: status %d, want 404", path, status)
		}
	}
}

func TestTopServeNotReadyBeforeFirstSample(t *testing.T) {
	server, hub := topServeTestServer(t)
	response := topServeGet(t, server, topServeSamplePath)
	if response.StatusCode != http.StatusServiceUnavailable || response.Header.Get("Retry-After") != "1" {
		t.Fatalf("status %d, Retry-After %q", response.StatusCode, response.Header.Get("Retry-After"))
	}
	hub.Publish(topServeTestFrame(1))
	response = topServeGet(t, server, topServeSamplePath)
	if response.StatusCode != http.StatusOK || response.Header.Get("Cache-Control") != "no-store" || response.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("status %d, headers %v", response.StatusCode, response.Header)
	}
}

func topServeDecode(t *testing.T, response *http.Response) (topServeSample, map[string]json.RawMessage) {
	t.Helper()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	var sample topServeSample
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &sample); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	return sample, fields
}

func TestTopServeProcessesFollowTopAndSort(t *testing.T) {
	server, hub := topServeTestServer(t)
	hub.Publish(topServeTestFrame(1))
	for _, path := range []string{topServeSamplePath, topServeSamplePath + "?top=0", topServeSamplePath + "?sort=mem"} {
		sample, fields := topServeDecode(t, topServeGet(t, server, path))
		if _, present := fields["processes"]; present || sample.Name != "web-1" || sample.SchemaVersion != topServeSchemaVersion {
			t.Errorf("%s: processes present %v, name %q", path, present, sample.Name)
		}
	}
	sample, _ := topServeDecode(t, topServeGet(t, server, topServeSamplePath+"?top=3"))
	if sample.Processes == nil || len(*sample.Processes) != 3 || (*sample.Processes)[0].PID != 1 {
		t.Errorf("top=3: %+v", sample.Processes)
	}
	sample, _ = topServeDecode(t, topServeGet(t, server, topServeSamplePath+"?top=100&sort=mem"))
	if sample.Processes == nil || len(*sample.Processes) != 5 || (*sample.Processes)[0].PID != 101 {
		t.Errorf("top=100 sort=mem: %+v", sample.Processes)
	}
}

func TestTopServeBadQuery(t *testing.T) {
	server, hub := topServeTestServer(t)
	hub.Publish(topServeTestFrame(1))
	for _, query := range []string{"top=-1", "top=101", "top=x", "top=", "sort=bad", "unknown=1", "top=1&top=2"} {
		for _, path := range []string{topServeSamplePath, topServeStreamPath} {
			if status := topServeGet(t, server, path+"?"+query).StatusCode; status != http.StatusBadRequest {
				t.Errorf("%s?%s: status %d, want 400", path, query, status)
			}
		}
	}
}

func topServeOpenStream(t *testing.T, server *httptest.Server, path string) (*http.Response, *bufio.Reader) {
	t.Helper()
	response := topServeGet(t, server, path)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("stream status %d", response.StatusCode)
	}
	return response, bufio.NewReader(response.Body)
}

func topServeReadEvent(t *testing.T, reader *bufio.Reader) topServeSample {
	t.Helper()
	event, _ := reader.ReadString('\n')
	data, _ := reader.ReadString('\n')
	blank, err := reader.ReadString('\n')
	if err != nil || event != "event: sample\n" || !strings.HasPrefix(data, "data: ") || blank != "\n" {
		t.Fatalf("bad event %q %q %q: %v", event, data, blank, err)
	}
	var sample topServeSample
	if err := json.Unmarshal([]byte(strings.TrimPrefix(data, "data: ")), &sample); err != nil {
		t.Fatal(err)
	}
	return sample
}

func topServeWaitSubscribers(t *testing.T, hub *topServeHub, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		hub.mutex.RLock()
		count := len(hub.subs)
		hub.mutex.RUnlock()
		if count == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("subscribers never reached %d", want)
}

func TestTopServeStreamDeliversSamplesInOrder(t *testing.T) {
	server, hub := topServeTestServer(t)
	response, reader := topServeOpenStream(t, server, topServeStreamPath+"?top=2")
	if response.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("content type %q", response.Header.Get("Content-Type"))
	}
	topServeWaitSubscribers(t, hub, 1)
	for index := 1; index <= 3; index++ {
		hub.Publish(topServeTestFrame(index))
		sample := topServeReadEvent(t, reader)
		if sample.Load1 != float64(index) || sample.Processes == nil || len(*sample.Processes) != 2 {
			t.Fatalf("sample %d: load %v processes %+v", index, sample.Load1, sample.Processes)
		}
	}
}

func TestTopServeStreamEndsWhenHubCloses(t *testing.T) {
	server, hub := topServeTestServer(t)
	_, reader := topServeOpenStream(t, server, topServeStreamPath)
	topServeWaitSubscribers(t, hub, 1)
	hub.Close()
	if _, err := io.ReadAll(reader); err != nil {
		t.Fatalf("the stream must end cleanly: %v", err)
	}
	topServeWaitSubscribers(t, hub, 0)
}

func topServeTestRecording(t *testing.T, path string, interval, sampling, retain time.Duration, top int) *topServeRecording {
	t.Helper()
	recording := &topServeRecording{path: path, version: "test", details: hostDetails{Hostname: "fixture", Cores: 1},
		interval: interval, slack: topServeRecordSlack(sampling), retain: retain, rotate: min(topServeRotate, retain), top: top}
	if err := recording.openRun(time.Now()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { recording.recorder.Close("finished") })
	return recording
}

// topServeTestSnapshot은 CPU가 큰 순서로 process를 둔다. memory는 반대 순서라 두 순위의 위쪽이 겹치지 않는다.
func topServeTestSnapshot(at time.Time, processes int) resourceSnapshot {
	snapshot := resourceSnapshot{TakenAt: at, ProcessesValid: true, ProcessesAt: at}
	for index := 0; index < processes; index++ {
		snapshot.Processes = append(snapshot.Processes, topProcess{PID: index + 1, Command: fmt.Sprintf("p%d", index),
			CPU: float64(processes - index), Memory: uint64(index+1) << 20, MemoryValid: true})
	}
	return snapshot
}

func topServeTestQuery(t *testing.T, path, query string, target ...any) {
	t.Helper()
	db, err := openHistoryDB(path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.QueryRow(query).Scan(target...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func TestTopServeSamplerRecordsWithWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.db")
	sampling := 50 * time.Millisecond
	recording := topServeTestRecording(t, path, 2*sampling, sampling, time.Hour, 5)
	hub := newTopServeHub()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runTopServeSampler(ctx, hub, "web-1", recording.details, sampling, recording) }()
	samples := 0
	for deadline := time.Now().Add(10 * time.Second); samples == 0 && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
		topServeTestQuery(t, path, "SELECT COUNT(*) FROM top_samples", &samples)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := recording.recorder.Close("finished"); err != nil {
		t.Fatal(err)
	}
	var status string
	topServeTestQuery(t, path, "SELECT status FROM runs", &status)
	if hub.Latest() == nil || samples == 0 || status != "finished" {
		t.Fatalf("latest = %v, samples = %d, status = %q", hub.Latest(), samples, status)
	}
}

func TestTopServeRecordingKeepsOneSampleForEachInterval(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.db")
	recording := topServeTestRecording(t, path, 10*time.Second, time.Second, 7*24*time.Hour, 3)
	base := time.Now()
	for second := 0; second <= 25; second++ {
		if err := recording.observe(topServeTestSnapshot(base.Add(time.Duration(second)*time.Second), 50)); err != nil {
			t.Fatal(err)
		}
	}
	if err := recording.recorder.Close("finished"); err != nil {
		t.Fatal(err)
	}
	var samples, processes, runs int
	var window, interval float64
	var source, kept string
	var limit int
	topServeTestQuery(t, path, "SELECT COUNT(*), MIN(json_extract(payload, '$.window_s')) FROM top_samples", &samples, &window)
	topServeTestQuery(t, path, "SELECT COUNT(*), group_concat(pid, ',') FROM (SELECT pid FROM top_process_samples WHERE sample_id = (SELECT MIN(id) FROM top_samples) ORDER BY pid)", &processes, &kept)
	topServeTestQuery(t, path, "SELECT COUNT(*), json_extract(payload, '$.source'), json_extract(payload, '$.process_limit'), json_extract(payload, '$.interval_s') FROM runs", &runs, &source, &limit, &interval)
	if samples != 2 || window != 10 {
		t.Errorf("samples = %d, window = %v, want 2 samples of 10 s", samples, window)
	}
	if processes != 6 || kept != "1,2,3,48,49,50" {
		t.Errorf("first sample kept %d processes: %s", processes, kept)
	}
	if runs != 1 || source != historySourceServe || limit != 3 || interval != 10 {
		t.Errorf("runs = %d, source = %q, process_limit = %d, interval_s = %v", runs, source, limit, interval)
	}
}

func TestTopServeRecordingWaitsForTheWholeInterval(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.db")
	recording := topServeTestRecording(t, path, 15*time.Second, 10*time.Second, time.Hour, 3)
	base := time.Now()
	for _, second := range []int{0, 10, 20, 30, 40} {
		if err := recording.observe(topServeTestSnapshot(base.Add(time.Duration(second)*time.Second), 5)); err != nil {
			t.Fatal(err)
		}
	}
	if err := recording.recorder.Close("finished"); err != nil {
		t.Fatal(err)
	}
	var samples int
	var window float64
	topServeTestQuery(t, path, "SELECT COUNT(*), MIN(json_extract(payload, '$.window_s')) FROM top_samples", &samples, &window)
	if samples != 2 || window != 20 {
		t.Fatalf("samples = %d, shortest window = %v, want 2 samples of 20 s", samples, window)
	}
}

func TestTopServeRecordingWithoutProcesses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.db")
	recording := topServeTestRecording(t, path, 10*time.Second, time.Second, time.Hour, 0)
	base := time.Now()
	for _, second := range []int{0, 10} {
		if err := recording.observe(topServeTestSnapshot(base.Add(time.Duration(second)*time.Second), 5)); err != nil {
			t.Fatal(err)
		}
	}
	if err := recording.recorder.Close("finished"); err != nil {
		t.Fatal(err)
	}
	var samples, processes int
	var valid bool
	var limitType string
	topServeTestQuery(t, path, "SELECT json_type(payload, '$.process_limit') FROM runs", &limitType)
	if limitType != "integer" {
		t.Errorf("process_limit type = %q, want the 0 written", limitType)
	}
	topServeTestQuery(t, path, "SELECT COUNT(*), MAX(json_extract(payload, '$.processes_valid')) FROM top_samples", &samples, &valid)
	topServeTestQuery(t, path, "SELECT COUNT(*) FROM top_process_samples", &processes)
	if samples != 1 || processes != 0 || valid {
		t.Fatalf("samples = %d, process rows = %d, processes_valid = %v", samples, processes, valid)
	}
}

func TestTopServeRecordingRotatesAndPrunesOnlyServeRuns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.db")
	other := topHistoryFixture(t, path)
	if err := other.Close("finished"); err != nil {
		t.Fatal(err)
	}
	recording := topServeTestRecording(t, path, 10*time.Second, time.Second, 7*24*time.Hour, 3)
	base := time.Now()
	runs := func() (total, serve int) {
		t.Helper()
		topServeTestQuery(t, path, "SELECT COUNT(*), COUNT(json_extract(payload, '$.source')) FROM runs", &total, &serve)
		return total, serve
	}
	day := 24 * time.Hour
	for _, at := range []time.Duration{0, 10 * time.Second, day + 10*time.Second, day + 20*time.Second} {
		if err := recording.observe(topServeTestSnapshot(base.Add(at), 5)); err != nil {
			t.Fatal(err)
		}
	}
	if total, serve := runs(); total != 3 || serve != 2 {
		t.Fatalf("after one day: %d runs, %d from serve, want 3 and 2", total, serve)
	}
	if err := recording.observe(topServeTestSnapshot(base.Add(9*day), 5)); err != nil {
		t.Fatal(err)
	}
	if err := recording.recorder.Close("finished"); err != nil {
		t.Fatal(err)
	}
	var samples int
	topServeTestQuery(t, path, "SELECT COUNT(*) FROM top_samples", &samples)
	if total, serve := runs(); total != 2 || serve != 1 || samples != 1 {
		t.Fatalf("after nine days: %d runs, %d from serve, %d samples, want the edc top run and one serve run with one sample", total, serve, samples)
	}
}

func TestTopServeRecordEvery(t *testing.T) {
	for _, test := range []struct {
		sampling, record time.Duration
		explicit         bool
		want             time.Duration
		ok               bool
	}{
		{time.Second, 10 * time.Second, false, 10 * time.Second, true},
		{30 * time.Second, 10 * time.Second, false, 30 * time.Second, true},
		{30 * time.Second, 10 * time.Second, true, 30 * time.Second, false},
		{time.Second, time.Second, true, time.Second, true},
	} {
		if got, ok := topServeRecordEvery(test.sampling, test.record, test.explicit); got != test.want || ok != test.ok {
			t.Errorf("%+v: got %v %v", test, got, ok)
		}
	}
}

func TestTopServeSlowSubscriberDoesNotBlock(t *testing.T) {
	server, hub := topServeTestServer(t)
	_, slow := topServeOpenStream(t, server, topServeStreamPath)
	_ = slow
	_, fast := topServeOpenStream(t, server, topServeStreamPath)
	topServeWaitSubscribers(t, hub, 2)
	finished := make(chan struct{})
	received := make(chan float64, 200)
	go func() {
		for {
			data, err := fast.ReadString('\n')
			if err != nil {
				return
			}
			if strings.HasPrefix(data, "data: ") {
				var sample topServeSample
				if json.Unmarshal([]byte(strings.TrimPrefix(data, "data: ")), &sample) == nil {
					received <- sample.Load1
				}
			}
		}
	}()
	go func() {
		for index := 1; index <= 100; index++ {
			hub.Publish(topServeTestFrame(index))
		}
		close(finished)
	}()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("the sampler blocked on a subscriber that does not read")
	}
	hub.Publish(topServeTestFrame(1000))
	deadline := time.After(5 * time.Second)
	for {
		select {
		case load := <-received:
			if load == 1000 {
				return
			}
		case <-deadline:
			t.Fatal("the reading subscriber never got the last sample")
		}
	}
}

func TestTopServeSubscriberLimit(t *testing.T) {
	server, hub := topServeTestServer(t)
	for index := 0; index < topServeMaxSubscribers; index++ {
		topServeOpenStream(t, server, topServeStreamPath)
	}
	topServeWaitSubscribers(t, hub, topServeMaxSubscribers)
	if status := topServeGet(t, server, topServeStreamPath).StatusCode; status != http.StatusServiceUnavailable {
		t.Fatalf("65th subscriber: status %d, want 503", status)
	}
	if status := topServeGet(t, server, topServeSamplePath).StatusCode; status != http.StatusServiceUnavailable {
		t.Fatalf("sample before the first frame: status %d", status)
	}
}

func TestTopServeServerLimits(t *testing.T) {
	server := newTopServeServer(http.NotFoundHandler())
	if server.ReadHeaderTimeout != 5*time.Second || server.ReadTimeout != 10*time.Second || server.MaxHeaderBytes != 16<<10 || server.WriteTimeout != 0 {
		t.Fatalf("limits %v %v %v %v", server.ReadHeaderTimeout, server.ReadTimeout, server.MaxHeaderBytes, server.WriteTimeout)
	}
}

func topServeTestCertificate(t *testing.T) (certFile, keyFile string, pool *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "edc-test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, BasicConstraintsValid: true, IsCA: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certFile, keyFile = filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	certificate, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool = x509.NewCertPool()
	pool.AddCert(certificate)
	return certFile, keyFile, pool
}

func TestTopServeTLSListenerAnswersOverHTTPS(t *testing.T) {
	certFile, keyFile, pool := topServeTestCertificate(t)
	config, err := topServeTLSConfig(certFile, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	hub := newTopServeHub()
	hub.Publish(topServeTestFrame(1))
	server := newTopServeServer(newTopServeHandler(topServeTestToken, hub, nil))
	go server.Serve(tls.NewListener(listener, config))
	t.Cleanup(func() { hub.Close(); server.Close() })
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	request, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("https://%s%s", listener.Addr(), topServeSamplePath), nil)
	request.Header.Set("Authorization", "Bearer "+topServeTestToken)
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	sample, _ := topServeDecode(t, response)
	if response.StatusCode != http.StatusOK || sample.Name != "web-1" {
		t.Fatalf("status %d, name %q", response.StatusCode, sample.Name)
	}
}

// topServeTestOldDatabase는 step 조회용 index가 없는 이전 DB다.
func topServeTestOldDatabase(t *testing.T, path string) {
	t.Helper()
	db, err := openHistoryDB(path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, statement := range []string{
		"DROP INDEX top_time_metrics",
		"INSERT INTO runs(id, command, hostname, started_ns, status, payload) VALUES ('old', 'top', 'fixture', 1, 'finished', '{}')",
		"INSERT INTO top_samples(run_id, time_ns, payload) VALUES ('old', 1, '{}')",
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
}

func topServeTestWait(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !done(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
	}
}

const topServeTestIndexCount = "SELECT COUNT(*) FROM sqlite_schema WHERE type='index' AND name='top_time_metrics'"

func TestTopServeAddsTheStepIndexAfterOpeningAnOldDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.db")
	topServeTestOldDatabase(t, path)
	recording := topServeTestRecording(t, path, time.Second, time.Second, time.Hour, 0)
	var indexes int
	if topServeTestQuery(t, path, topServeTestIndexCount, &indexes); indexes != 0 {
		t.Fatal("opening the database must not build the index")
	}
	recording.recorder.addStepIndex()
	topServeTestWait(t, "the index was not built", func() bool {
		topServeTestQuery(t, path, topServeTestIndexCount, &indexes)
		return indexes == 1
	})
}

// index를 만드는 동안 queue 칸 수보다 많은 sample이 와도 기록은 실패하지 않고 모두 남는다.
func TestTopServeKeepsSamplesThatArriveWhileTheIndexIsBuilt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.db")
	topServeTestOldDatabase(t, path)
	recording := topServeTestRecording(t, path, time.Second, time.Second, time.Hour, 0)
	recorder := recording.recorder
	// 연결이 하나라, 여기서 잡고 있으면 index 만들기가 끝나지 않는다.
	conn, err := recorder.db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	recorder.addStepIndex()
	topServeTestWait(t, "the index build did not start", func() bool { return recorder.db.Stats().WaitCount >= 1 })
	const samples = 3 * historyQueueSize
	start := time.Now()
	for index := range samples {
		topServeTestWait(t, "the queue was not read", func() bool { return len(recorder.queue) < historyQueueSize/2 })
		if err := recorder.Record(historyTopSample{topSample: topSample{Time: start.Add(time.Duration(index) * time.Second)}, WindowS: 1}); err != nil {
			t.Fatalf("sample %d: %v", index, err)
		}
	}
	conn.Close()
	if err := recorder.Close("finished"); err != nil {
		t.Fatal(err)
	}
	var count int
	if topServeTestQuery(t, path, "SELECT COUNT(*) FROM top_samples WHERE run_id != 'old'", &count); count != samples {
		t.Fatalf("samples = %d, want %d", count, samples)
	}
}

// 모은 sample이 상한에 닿으면 index를 그만두고 기록을 잇는다. index는 다음에 맡길 때 만든다.
func TestTopServeStopsBuildingTheIndexAtTheMemoryLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.db")
	topServeTestOldDatabase(t, path)
	// recorder의 goroutine이 os.Stderr를 읽으므로 recorder를 열기 전에 바꾸고, 닫은 뒤에 되돌린다.
	notices, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	previous := os.Stderr
	os.Stderr = notices
	t.Cleanup(func() { os.Stderr = previous; notices.Close() })
	recorder := topServeTestRecording(t, path, time.Second, time.Second, time.Hour, 0).recorder
	conn, err := recorder.db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	recorder.addStepIndex()
	topServeTestWait(t, "the index build did not start", func() bool { return recorder.db.Stats().WaitCount >= 1 })
	const samples = 4
	filter := strings.Repeat("x", historyIndexBacklogLimit/samples)
	start := time.Now()
	record := func(index int, filter string) {
		t.Helper()
		if err := recorder.Record(historyTopSample{topSample: topSample{Time: start.Add(time.Duration(index) * time.Second)}, WindowS: 1, ProcessFilter: filter}); err != nil {
			t.Fatalf("sample %d: %v", index, err)
		}
	}
	for index := range samples {
		record(index, filter)
	}
	// index와 sample이 차례로 연결을 기다리므로, 두 번째 대기는 만들기를 그만두고 sample을 쓰려는 것이다.
	topServeTestWait(t, "the index build did not stop at the limit", func() bool { return recorder.db.Stats().WaitCount >= 2 })
	conn.Close()
	record(samples, "")
	var indexes, count int
	topServeTestWait(t, "the samples were not written", func() bool {
		topServeTestQuery(t, path, "SELECT COUNT(*) FROM top_samples WHERE run_id != 'old'", &count)
		return count == samples+1
	})
	if topServeTestQuery(t, path, topServeTestIndexCount, &indexes); indexes != 0 {
		t.Fatal("the index was built past the limit")
	}
	recorder.addStepIndex()
	topServeTestWait(t, "the index was not built on the next try", func() bool {
		topServeTestQuery(t, path, topServeTestIndexCount, &indexes)
		return indexes == 1
	})
	if err := recorder.Close("finished"); err != nil {
		t.Fatal(err)
	}
	written, err := os.ReadFile(notices.Name())
	if err != nil {
		t.Fatal(err)
	}
	// 그만둔 한 번만 알린다. 다음에 끝까지 만든 index는 알리지 않는다.
	if want := T("history.error.step_index", context.Canceled) + "\n"; string(written) != want {
		t.Fatalf("stderr = %q, want %q", written, want)
	}
}

// 닫을 때는 index를 끝까지 기다리지 않는다. 받은 sample은 남기고, index는 다음에 여는 serve가 만든다.
func TestTopServeStopsBuildingTheIndexOnClose(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.db")
	topServeTestOldDatabase(t, path)
	recorder := topServeTestRecording(t, path, time.Second, time.Second, time.Hour, 0).recorder
	conn, err := recorder.db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	recorder.addStepIndex()
	// index 만들기가 연결을 기다리기 전에 닫으면 기다리지 않고 취소되어, 아래의 두 번째 대기가 생기지 않는다.
	topServeTestWait(t, "the index build did not start", func() bool { return recorder.db.Stats().WaitCount >= 1 })
	if err := recorder.Record(historyTopSample{topSample: topSample{Time: time.Now()}, WindowS: 1}); err != nil {
		t.Fatal(err)
	}
	closed := make(chan error, 1)
	go func() { closed <- recorder.Close("finished") }()
	// 만들기를 그만둔 recorder는 받은 sample을 쓰려고 연결을 기다린다. index와 sample이 차례로 기다리므로 두 번째 대기다.
	topServeTestWait(t, "the index build did not stop", func() bool { return recorder.db.Stats().WaitCount >= 2 })
	conn.Close()
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
	var indexes, count int
	var status string
	topServeTestQuery(t, path, topServeTestIndexCount, &indexes)
	topServeTestQuery(t, path, "SELECT COUNT(*) FROM top_samples WHERE run_id != 'old'", &count)
	topServeTestQuery(t, path, "SELECT status FROM runs WHERE id != 'old'", &status)
	if indexes != 0 || count != 1 || status != "finished" {
		t.Fatalf("indexes = %d, samples = %d, status = %q", indexes, count, status)
	}
}
