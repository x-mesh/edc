package edc

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	tea "charm.land/bubbletea/v2"
)

const topGroupTestToken = "0123456789abcdef-token"

type topGroupFixture struct {
	options topGroupOptions
	stdout  *bytes.Buffer
	stderr  *bytes.Buffer
	hits    *atomic.Int32
}

// newTopGroupFixture는 호스트 이름마다 핸들러 하나로 httptest 서버를 세우고, 그 서버를 가리키는 옵션을 만든다.
func newTopGroupFixture(t *testing.T, handlers map[string]http.Handler, order ...string) topGroupFixture {
	t.Helper()
	dir := t.TempDir()
	hits := new(atomic.Int32)
	addresses := map[string]string{}
	for name, handler := range handlers {
		inner := handler
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			inner.ServeHTTP(w, r)
		}))
		t.Cleanup(server.Close)
		addresses[name] = server.URL
	}
	return newTopGroupFixtureWith(t, dir, addresses, hits, order)
}

func newTopGroupFixtureWith(t *testing.T, dir string, addresses map[string]string, hits *atomic.Int32, order []string) topGroupFixture {
	t.Helper()
	if len(order) == 0 {
		for name := range addresses {
			order = append(order, name)
		}
	}
	var inventory strings.Builder
	inventory.WriteString("hosts:\n")
	for _, name := range order {
		fmt.Fprintf(&inventory, "  - name: %s\n    target: root@%s\n", name, name)
	}
	inventory.WriteString("groups:\n  fleet: [" + strings.Join(order, ", ") + "]\n")
	inventoryPath := filepath.Join(dir, "inventory.yaml")
	tokenPath := filepath.Join(dir, "token")
	if err := os.WriteFile(inventoryPath, []byte(inventory.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tokenPath, []byte(topGroupTestToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr := new(bytes.Buffer), new(bytes.Buffer)
	return topGroupFixture{
		options: topGroupOptions{
			group: "fleet", inventoryPath: inventoryPath, tokenFile: tokenPath, port: topServeDefaultPort,
			interval: time.Second, count: 1, rank: topViewCPU, stdout: stdout, stderr: stderr,
			endpoint: func(host remoteHost, secure bool, port int) string { return addresses[host.Name] },
		},
		stdout: stdout, stderr: stderr, hits: hits,
	}
}

func topGroupSampleBody(name string, mutate func(map[string]interface{})) []byte {
	sample := topServeSample{SchemaVersion: topServeSchemaVersion, Name: name}
	sample.Hostname, sample.Cores, sample.Time = name, 4, time.Unix(1700000000, 0).UTC()
	sample.CPUUser, sample.CPUSystem, sample.MemoryPct, sample.Load1 = 10, 5, 42.5, 0.75
	sample.DiskRead, sample.DiskWrite, sample.NetIn, sample.NetOut = 1<<20, 2<<20, 3<<20, 4<<20
	data, _ := json.Marshal(sample)
	if mutate == nil {
		return data
	}
	var fields map[string]interface{}
	json.Unmarshal(data, &fields)
	mutate(fields)
	data, _ = json.Marshal(fields)
	return data
}

func topGroupServe(status int, body []byte) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		w.Write(body)
	})
}

func topGroupJSONLines(t *testing.T, output string) []topGroupResult {
	t.Helper()
	var results []topGroupResult
	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		var result topGroupResult
		if err := json.Unmarshal([]byte(line), &result); err != nil {
			t.Fatalf("line %q: %v", line, err)
		}
		results = append(results, result)
	}
	return results
}

func TestTopGroupJSONThreeHostsOK(t *testing.T) {
	var mutex sync.Mutex
	var seen []string
	handler := func(name string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mutex.Lock()
			seen = append(seen, r.Header.Get("Authorization")+" "+r.URL.String())
			mutex.Unlock()
			w.Write(topGroupSampleBody(name, nil))
		})
	}
	fixture := newTopGroupFixture(t, map[string]http.Handler{"a": handler("a"), "b": handler("b"), "c": handler("c")}, "a", "b", "c")
	fixture.options.json, fixture.options.jsonPath = true, "-"
	if code := runTopGroup(fixture.options); code != 0 {
		t.Fatalf("exit %d: %s", code, fixture.stderr)
	}
	results := topGroupJSONLines(t, fixture.stdout.String())
	if len(results) != 3 {
		t.Fatalf("lines: %q", fixture.stdout)
	}
	for index, name := range []string{"a", "b", "c"} {
		result := results[index]
		if result.Host != name || result.State != "ok" || result.Detail != "" || result.Sample == nil || result.Sample.Name != name || result.Sample.CPUUser != 10 {
			t.Fatalf("%s: %+v", name, result)
		}
	}
	for _, line := range seen {
		if !strings.HasPrefix(line, "Bearer "+topGroupTestToken+" /v1/sample") || strings.Contains(strings.SplitN(line, " ", 3)[2], topGroupTestToken) {
			t.Fatalf("request %q", line)
		}
	}
}

func TestTopGroupStatesAndExitCode(t *testing.T) {
	down := httptest.NewServer(http.NotFoundHandler())
	downURL := down.URL
	down.Close()
	oversize := append(append([]byte(`{"schema_version":1,"pad":"`), bytes.Repeat([]byte("x"), topServeBodyLimit)...), '"', '}')
	handlers := map[string]http.Handler{
		"auth":     topGroupServe(401, nil),
		"booting":  topGroupServe(503, nil),
		"schema":   topGroupServe(200, topGroupSampleBody("s", func(f map[string]interface{}) { f["schema_version"] = 2 })),
		"text":     topGroupServe(200, []byte("not json")),
		"big":      topGroupServe(200, oversize),
		"teapot":   topGroupServe(418, nil),
		"redirect": http.RedirectHandler("http://127.0.0.1:1/", http.StatusFound),
	}
	fixture := newTopGroupFixture(t, handlers, "down", "auth", "booting", "schema", "text", "big", "teapot", "redirect")
	base := fixture.options.endpoint
	fixture.options.endpoint = func(host remoteHost, secure bool, port int) string {
		if host.Name == "down" {
			return downURL
		}
		return base(host, secure, port)
	}
	fixture.options.json, fixture.options.jsonPath = true, "-"
	if code := runTopGroup(fixture.options); code != 1 {
		t.Fatalf("exit %d", code)
	}
	want := map[string]string{"down": "unreachable", "auth": "unauthorized", "booting": "not_ready", "schema": "schema_mismatch", "text": "invalid", "big": "invalid", "teapot": "invalid", "redirect": "invalid"}
	for _, result := range topGroupJSONLines(t, fixture.stdout.String()) {
		if result.State != want[result.Host] || result.Sample != nil {
			t.Errorf("%s: %+v", result.Host, result)
		}
		if result.Host == "big" && !strings.Contains(result.Detail, fmt.Sprint(topServeBodyLimit)) {
			t.Errorf("big detail %q", result.Detail)
		}
		if (result.Host == "down" || result.Host == "teapot") && result.Detail == "" {
			t.Errorf("%s has no detail", result.Host)
		}
	}
}

func TestTopGroupPassesTopAndSort(t *testing.T) {
	var query atomic.Value
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query.Store(r.URL.RawQuery)
		w.Write(topGroupSampleBody("a", nil))
	})
	fixture := newTopGroupFixture(t, map[string]http.Handler{"a": handler}, "a")
	fixture.options.top, fixture.options.rank = 5, topViewMemory
	if code := runTopGroup(fixture.options); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if query.Load() != "sort=mem&top=5" {
		t.Fatalf("query %v", query.Load())
	}
}

func TestTopGroupUsageErrorsSendNothing(t *testing.T) {
	fixture := newTopGroupFixture(t, map[string]http.Handler{"a": topGroupServe(200, topGroupSampleBody("a", nil))}, "a")
	unknown := fixture.options
	unknown.group = "nobody"
	if code := runTopGroup(unknown); code != 2 {
		t.Fatalf("unknown group: %d", code)
	}
	missing := fixture.options
	missing.tokenFile = filepath.Join(t.TempDir(), "absent")
	if code := runTopGroup(missing); code != 2 {
		t.Fatalf("missing token: %d", code)
	}
	if fixture.hits.Load() != 0 {
		t.Fatalf("%d requests were sent", fixture.hits.Load())
	}
}

func TestTopGroupEndpoint(t *testing.T) {
	cases := []struct {
		host   remoteHost
		secure bool
		want   string
	}{
		{remoteHost{Name: "jw", Target: "root@jw-server"}, false, "http://jw-server:9797"},
		{remoteHost{Name: "bare", Target: "bare"}, false, "http://bare:9797"},
		{remoteHost{Name: "named"}, false, "http://named:9797"},
		{remoteHost{Name: "tls", Target: "a@b@host.example"}, true, "https://host.example:9797"},
	}
	for _, test := range cases {
		if got := topGroupEndpoint(test.host, test.secure, topServeDefaultPort); got != test.want {
			t.Errorf("%+v: got %q want %q", test.host, got, test.want)
		}
	}
}

func writeTopGroupCA(t *testing.T, server *httptest.Server) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ca.pem")
	data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// writeTopGroupOtherCA는 httptest 서버가 쓰는 인증서와 다른 자체 서명 인증서를 PEM 파일로 쓴다.
func writeTopGroupOtherCA(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "other"}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "other.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestTopGroupHTTPSWithCA(t *testing.T) {
	server := httptest.NewTLSServer(topGroupServe(200, topGroupSampleBody("a", nil)))
	t.Cleanup(server.Close)
	fixture := newTopGroupFixtureWith(t, t.TempDir(), map[string]string{"a": server.URL}, new(atomic.Int32), []string{"a"})
	fixture.options.json, fixture.options.jsonPath = true, "-"

	trusted := fixture.options
	trusted.caFile = writeTopGroupCA(t, server)
	if code := runTopGroup(trusted); code != 0 {
		t.Fatalf("trusted: %d %s %s", code, fixture.stdout, fixture.stderr)
	}
	if result := topGroupJSONLines(t, fixture.stdout.String())[0]; result.State != "ok" {
		t.Fatalf("trusted: %+v", result)
	}
	for name, caFile := range map[string]string{"system roots": "", "other CA": writeTopGroupOtherCA(t)} {
		fixture.stdout.Reset()
		untrusted := fixture.options
		untrusted.caFile = caFile
		if code := runTopGroup(untrusted); code != 1 {
			t.Fatalf("%s: exit %d", name, code)
		}
		if result := topGroupJSONLines(t, fixture.stdout.String())[0]; result.State != "unreachable" || result.Detail == "" {
			t.Fatalf("%s: %+v", name, result)
		}
	}
}

func TestTopGroupCAFileErrors(t *testing.T) {
	fixture := newTopGroupFixture(t, map[string]http.Handler{"a": topGroupServe(200, topGroupSampleBody("a", nil))}, "a")
	empty := filepath.Join(t.TempDir(), "empty.pem")
	os.WriteFile(empty, nil, 0o600)
	for name, path := range map[string]string{"empty": empty, "absent": filepath.Join(t.TempDir(), "absent.pem")} {
		options := fixture.options
		options.caFile = path
		if code := runTopGroup(options); code != 2 {
			t.Errorf("%s: exit %d", name, code)
		}
	}
	if fixture.hits.Load() != 0 {
		t.Fatalf("%d requests were sent", fixture.hits.Load())
	}
}

func TestTopGroupTableShowsDashForNullMetric(t *testing.T) {
	null := func(f map[string]interface{}) { f["memory_pct"] = nil; delete(f, "disk_read_bytes_per_s") }
	space := func(f map[string]interface{}) {
		f["disk_space"] = map[string]interface{}{"mount": "/var", "free_pct": 12.4, "free_bytes": 2 << 30, "time": "2026-12-16T00:00:00Z"}
	}
	fixture := newTopGroupFixture(t, map[string]http.Handler{
		"a": topGroupServe(200, topGroupSampleBody("a", null)),
		"b": topGroupServe(200, topGroupSampleBody("b", space)),
		"c": topGroupServe(401, nil),
	}, "a", "b", "c")
	if code := runTopGroup(fixture.options); code != 1 {
		t.Fatalf("exit %d", code)
	}
	lines := strings.Split(strings.TrimSpace(fixture.stdout.String()), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[0], "HOST") || !strings.Contains(lines[0], "DISK R/W") || !strings.Contains(lines[0], "DISK FREE") || !strings.Contains(lines[0], "NET IN/OUT") {
		t.Fatalf("table:\n%s", fixture.stdout)
	}
	fields := strings.Fields(lines[1])
	if fields[0] != "a" || fields[1] != "ok" || fields[2] != "15.0" || fields[3] != "-" || fields[4] != "0.75" || fields[5] != "-" || fields[6] != "-" || fields[7] != "-" || fields[8] != "3.00M/4.00M" {
		t.Fatalf("row a: %q", lines[1])
	}
	if fields := strings.Fields(lines[2]); fields[3] != "42.5" || fields[5] != "1.00M/2.00M" || fields[6] != "2.0GB/12%" || fields[7] != "/var" || fields[8] != "3.00M/4.00M" {
		t.Fatalf("row b: %q", lines[2])
	}
	if fields := strings.Fields(lines[3]); fields[0] != "c" || fields[1] != "unauthorized" || fields[2] != "-" || fields[6] != "-" || fields[7] != "-" || fields[8] != "-" {
		t.Fatalf("row c: %q", lines[3])
	}

	fixture.stdout.Reset()
	fixture.options.noHeader, fixture.options.count, fixture.options.interval = true, 2, time.Millisecond
	runTopGroup(fixture.options)
	if text := fixture.stdout.String(); strings.Contains(text, "HOST") || strings.Count(text, "\n") != 6 {
		t.Fatalf("no header, two rounds:\n%s", text)
	}
}

func TestTopGroupReadStream(t *testing.T) {
	stream := ": keep alive\n\nevent: sample\ndata: {\"a\":\ndata: 1}\n\nevent: other\ndata: skipped\n\ndata: no event\n\nevent: sample\ndata: {\"b\":2}\n\n"
	var got []string
	err := readTopGroupStream(iotest.OneByteReader(strings.NewReader(stream)), func(data []byte) { got = append(got, string(data)) })
	if err != nil || len(got) != 2 || got[0] != "{\"a\":\n1}" || got[1] != "{\"b\":2}" {
		t.Fatalf("got %q err %v", got, err)
	}
	long := "event: sample\ndata: " + strings.Repeat("x", topGroupLineLimit) + "\n\n"
	got = nil
	if err := readTopGroupStream(strings.NewReader(long), func(data []byte) { got = append(got, string(data)) }); err == nil || len(got) != 0 {
		t.Fatalf("over-long line: %v %q", err, got)
	}
	endless := "event: sample\n" + strings.Repeat("data: "+strings.Repeat("x", 1<<10)+"\n", topGroupLineLimit>>10+1)
	if err := readTopGroupStream(strings.NewReader(endless), func(data []byte) { got = append(got, string(data)) }); err == nil || len(got) != 0 {
		t.Fatalf("over-long event: %v %q", err, got)
	}
}

func TestTopGroupRetryDelay(t *testing.T) {
	var delay time.Duration
	var got []time.Duration
	for range 8 {
		delay = topGroupRetryDelay(delay, false)
		got = append(got, delay)
	}
	want := []time.Duration{1, 2, 4, 8, 16, 30, 30, 30}
	for index := range want {
		if got[index] != want[index]*time.Second {
			t.Fatalf("delays %v", got)
		}
	}
	if topGroupRetryDelay(30*time.Second, true) != time.Second {
		t.Fatal("a received sample did not reset the delay")
	}
}

func TestTopGroupFollowReconnectsAfterEnd(t *testing.T) {
	var opened atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != topServeStreamPath || r.Header.Get("Authorization") != "Bearer "+topGroupTestToken {
			http.Error(w, "no", http.StatusNotFound)
			return
		}
		opened.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "event: sample\ndata: %s\n\n", topGroupSampleBody("a", nil))
	}))
	t.Cleanup(server.Close)
	client, err := newTopGroupClient("", topGroupTestToken)
	if err != nil {
		t.Fatal(err)
	}
	messages := make(chan tea.Msg, 16)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go client.follow(ctx, 0, topGroupTarget{name: "a", endpoint: server.URL}, time.Minute, func(message tea.Msg) { messages <- message })
	var states []string
	deadline := time.After(5 * time.Second)
	for len(states) < 3 {
		select {
		case message := <-messages:
			states = append(states, message.(topGroupResultMsg).result.State)
		case <-deadline:
			t.Fatalf("states so far: %v", states)
		}
	}
	if strings.Join(states, ",") != "ok,unreachable,ok" || opened.Load() < 2 {
		t.Fatalf("states %v opened %d", states, opened.Load())
	}
}

func TestTopGroupDecodeRejectsWrongShapes(t *testing.T) {
	for name, body := range map[string]string{"array": "[]", "string": "\"x\"", "empty": "", "wrong type": `{"schema_version":1,"cores":"many"}`, "version only": `{"schema_version":1}`} {
		if result := topGroupDecode("a", []byte(body)); result.State != "invalid" {
			t.Errorf("%s: %+v", name, result)
		}
	}
	if result := topGroupDecode("a", []byte(`{"cores":4}`)); result.State != "schema_mismatch" {
		t.Errorf("missing version: %+v", result)
	}
	if err := errors.New("x"); topGroupDownDetail(err) != "x" {
		t.Error("plain error detail changed")
	}
}

func TestTopGroupStreamIdleClosesHalfOpenStream(t *testing.T) {
	var opened atomic.Int32
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		opened.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "event: sample\ndata: %s\n\n", topGroupSampleBody("a", nil))
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })
	client, err := newTopGroupClient("", topGroupTestToken)
	if err != nil {
		t.Fatal(err)
	}
	target := topGroupTarget{name: "a", endpoint: server.URL}
	messages := make(chan tea.Msg, 16)
	send := func(message tea.Msg) { messages <- message }

	started := time.Now()
	if !client.streamOnce(context.Background(), 0, target, 200*time.Millisecond, send) {
		t.Fatal("the sample before the stall was not counted")
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("streamOnce took %v", elapsed)
	}
	first, second := (<-messages).(topGroupResultMsg), (<-messages).(topGroupResultMsg)
	if first.result.State != "ok" || second.result.State != "unreachable" || second.result.Detail != T("topgroup.detail.idle", 200*time.Millisecond) || len(messages) != 0 {
		t.Fatalf("results %+v %+v", first.result, second.result)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go client.follow(ctx, 0, target, 200*time.Millisecond, send)
	deadline := time.Now().Add(10 * time.Second)
	for opened.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if opened.Load() < 3 {
		t.Fatalf("follow opened %d requests, want a second one", opened.Load())
	}
}

// 대화형 화면은 stream에 process 목록을 요청한다. serve가 받는 쿼리여야 한다.
func TestTopGroupStreamSendsQuery(t *testing.T) {
	queries := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case queries <- r.URL.RawQuery:
		default:
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	client := topGroupClient{http: server.Client(), token: topGroupTestToken, streamQuery: fmt.Sprintf("?top=%d&sort=cpu", topGroupDetailTop)}
	client.streamOnce(context.Background(), 0, topGroupTarget{name: "a", endpoint: server.URL}, time.Second, func(tea.Msg) {})
	query := <-queries
	if parsed, ok := parseTopServeQuery(query); !ok || parsed.top != topGroupDetailTop || parsed.sortKey != "cpu" {
		t.Fatalf("query %q: %+v %v", query, parsed, ok)
	}
}
