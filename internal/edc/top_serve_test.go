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
	server := httptest.NewServer(newTopServeHandler(topServeTestToken, hub))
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
		"cert without key": {"--token-file", path, "--tls-cert", "cert.pem"},
		"key without cert": {"--token-file", path, "--tls-key", "key.pem"},
		"positional":       {"--token-file", path, "extra"},
		"short interval":   {"--token-file", path, "--interval", "1ms"},
		"unreadable cert":  {"--token-file", path, "--tls-cert", "/nonexistent/c.pem", "--tls-key", "/nonexistent/k.pem"},
	} {
		if code := runTopServe(args, "test"); code != 2 {
			t.Errorf("%s: exit code = %d, want 2", name, code)
		}
	}
}

func TestTopServeFlagSetHasNoTokenValueFlag(t *testing.T) {
	set, _ := newTopServeFlagSet()
	allowed := map[string]bool{"listen": true, "token-file": true, "name": true, "interval": true, "tls-cert": true, "tls-key": true, "write": true, "w": true}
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

func TestTopServeSamplerRecordsWithWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.db")
	details := hostDetails{Hostname: "fixture", Cores: 1}
	interval := 50 * time.Millisecond
	recorder, err := newTopRecorder(path, "test", details, interval, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	hub := newTopServeHub()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runTopServeSampler(ctx, hub, "web-1", details, interval, recorder) }()
	for deadline := time.Now().Add(10 * time.Second); hub.Latest() == nil && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := recorder.Close("finished"); err != nil {
		t.Fatal(err)
	}
	if hub.Latest() == nil {
		t.Fatal("the sampler published no sample")
	}
	db, err := openHistoryDB(path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var samples int
	var status string
	if err := db.QueryRow("SELECT COUNT(*) FROM top_samples").Scan(&samples); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT status FROM runs").Scan(&status); err != nil {
		t.Fatal(err)
	}
	if samples == 0 || status != "finished" {
		t.Fatalf("samples = %d, status = %q", samples, status)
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
	server := newTopServeServer(newTopServeHandler(topServeTestToken, hub))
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
