package edc

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCheckTailscaleJudgesTheStatus(t *testing.T) {
	now := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	soon, later := now.Add(48*time.Hour), now.Add(30*24*time.Hour)
	for _, test := range []struct {
		name   string
		status *checkTailscale
		want   Status
		text   string
	}{
		{"absent", nil, StatusPass, ""},
		{"running", &checkTailscale{BackendState: "Running", IPs: []string{"100.64.0.1"}, KeyExpiry: &later}, StatusPass, "tailscale Running 100.64.0.1"},
		{"stopped", &checkTailscale{BackendState: "Stopped"}, StatusPass, "tailscale Stopped"},
		{"starting", &checkTailscale{BackendState: "Starting", Health: []string{"not connected"}}, StatusPass, "tailscale Starting"},
		{"unreachable", &checkTailscale{Err: context.DeadlineExceeded}, StatusPass, "tailscale did not answer"},
		{"unreadable", &checkTailscale{Source: "127.0.0.1:41112", Err: &os.PathError{Op: "open", Path: "/Library/Tailscale/sameuserproof-41112", Err: os.ErrPermission}}, StatusPass, "cannot read /Library/Tailscale/sameuserproof-41112"},
		{"no state", &checkTailscale{}, StatusPass, "1 nameservers"},
		{"update available", &checkTailscale{BackendState: "Running", Health: []string{"An update from version 1.88.0 to 1.90.0 is available."}}, StatusPass, "tailscale Running"},
		{"needs login", &checkTailscale{BackendState: "NeedsLogin", Health: []string{"You are logged out."}}, StatusWarn, "tailscale is NeedsLogin"},
		{"needs machine auth", &checkTailscale{BackendState: "NeedsMachineAuth"}, StatusWarn, "NeedsMachineAuth"},
		{"key expiring", &checkTailscale{BackendState: "Running", KeyExpiry: &soon}, StatusWarn, "node key expires at"},
		{"key expired", &checkTailscale{BackendState: "Running", Expired: true, KeyExpiry: &soon}, StatusWarn, "node key has expired"},
		{"health", &checkTailscale{BackendState: "Running", Health: []string{"a", "b\nc", "An update from version 1 to 2 is available.", "Some peers are advertising routes but --accept-routes is false", "d", "e"}}, StatusWarn, "4 health problems: a; b c +2"},
		{"exit node online", &checkTailscale{BackendState: "Running", ExitNode: true, ExitOnline: true}, StatusPass, "tailscale Running"},
		{"exit node offline", &checkTailscale{BackendState: "Running", ExitNode: true}, StatusWarn, "exit node is offline"},
	} {
		facts := checkNetworkTestFacts(checkNetwork{Tailscale: test.status})
		facts.Now = now
		result := checkNetworkResult(facts, checkTestPolicy)
		if result.Status != test.want || !strings.Contains(result.Summary, test.text) {
			t.Errorf("%s = %+v, want %s with %q", test.name, result, test.want, test.text)
		}
		if judged := test.want != StatusPass; judged != (result.Next == "tailscale status") {
			t.Errorf("%s next = %q", test.name, result.Next)
		}
		if (test.status == nil || test.name == "no state") && strings.Contains(result.Summary, "tailscale") {
			t.Errorf("%s = %+v", test.name, result)
		}
	}
}

func TestCheckTailscaleKeepsTheNextOfAnEarlierProblem(t *testing.T) {
	facts := checkNetworkTestFacts(checkNetwork{Link: checkNetworkLink{State: "down"}, Tailscale: &checkTailscale{BackendState: "NeedsLogin"}})
	result := checkNetworkResult(facts, checkTestPolicy)
	if result.Status != StatusFail || result.Next != "edc net interfaces" || !strings.Contains(result.Summary, "NeedsLogin") {
		t.Fatalf("result = %+v", result)
	}
	// 다른 문제로 warn인 결과에는 Tailscale 상태를 붙이지 않는다.
	facts = checkNetworkTestFacts(checkNetwork{GatewayNeighbor: "FAILED", Tailscale: &checkTailscale{BackendState: "Running"}})
	if result := checkNetworkResult(facts, checkTestPolicy); result.Status != StatusWarn || strings.Contains(result.Summary, "tailscale") {
		t.Fatalf("other warn = %+v", result)
	}
}

func TestParseTailscaleStatusReadsOnlyKnownFields(t *testing.T) {
	data := []byte(`{"Version":"1.90.0","BackendState":"Running","TailscaleIPs":["100.64.0.1","fd7a::1"],"Health":["warn"],"Self":{"Expired":false,"KeyExpiry":"2027-01-01T00:00:00Z","Unknown":1},"ExitNodeStatus":{"ID":"n1","Online":false},"Peer":{"k":{}}}`)
	var status checkTailscale
	if err := parseTailscaleStatus(data, &status); err != nil {
		t.Fatal(err)
	}
	if status.BackendState != "Running" || len(status.IPs) != 2 || len(status.Health) != 1 || status.KeyExpiry == nil || !status.ExitNode || status.ExitOnline {
		t.Fatalf("status = %+v", status)
	}
	status = checkTailscale{}
	if err := parseTailscaleStatus([]byte(`{"BackendState":"Stopped"}`), &status); err != nil || status.ExitNode || status.KeyExpiry != nil {
		t.Fatalf("minimal = %+v, %v", status, err)
	}
	if err := parseTailscaleStatus([]byte("{"), &status); err == nil {
		t.Fatal("broken JSON parsed")
	}
}

func TestFindTailscaleEndpoint(t *testing.T) {
	root := t.TempDir()
	if _, ok, _ := findTailscaleEndpoint("linux", root); ok {
		t.Fatal("found tailscale on an empty root")
	}
	if _, ok, _ := findTailscaleEndpoint("darwin", root); ok {
		t.Fatal("found tailscale on an empty darwin root")
	}
	linux := filepath.Join(root, "var/run/tailscale/tailscaled.sock")
	if err := os.MkdirAll(filepath.Dir(linux), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(linux, nil, 0o666); err != nil {
		t.Fatal(err)
	}
	if endpoint, ok, err := findTailscaleEndpoint("linux", root); !ok || err != nil || endpoint.network != "unix" || endpoint.address != linux {
		t.Fatalf("linux = %+v %v %v", endpoint, ok, err)
	}
	shared := filepath.Join(root, "Library/Tailscale")
	if err := os.MkdirAll(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("41112", filepath.Join(shared, "ipnport")); err != nil {
		t.Fatal(err)
	}
	if endpoint, ok, err := findTailscaleEndpoint("darwin", root); !ok || err == nil || endpoint.address != "127.0.0.1:41112" {
		t.Fatalf("darwin without token = %+v %v %v", endpoint, ok, err)
	}
	if err := os.WriteFile(filepath.Join(shared, "sameuserproof-41112"), []byte("secret\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if endpoint, ok, err := findTailscaleEndpoint("darwin", root); !ok || err != nil || endpoint.network != "tcp" || endpoint.token != "secret" {
		t.Fatalf("darwin = %+v %v %v", endpoint, ok, err)
	}
	if err := os.Remove(filepath.Join(shared, "ipnport")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../x", filepath.Join(shared, "ipnport")); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := findTailscaleEndpoint("darwin", root); !ok || err == nil {
		t.Fatalf("bad port = %v %v", ok, err)
	}
}

// serveTailscaleTest는 짧은 경로의 Unix socket에 가짜 LocalAPI를 띄운다. macOS의 socket 경로는 104바이트까지다.
func serveTailscaleTest(t *testing.T, handler http.HandlerFunc) tailscaleEndpoint {
	t.Helper()
	directory, err := os.MkdirTemp("", "edcts")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(directory) })
	socket := filepath.Join(directory, "s")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler}
	go server.Serve(listener)
	t.Cleanup(func() { server.Close() })
	return tailscaleEndpoint{network: "unix", address: socket}
}

func TestRequestTailscaleStatusSendsTheLocalAPIRequest(t *testing.T) {
	var got *http.Request
	endpoint := serveTailscaleTest(t, func(w http.ResponseWriter, r *http.Request) {
		got = r
		json.NewEncoder(w).Encode(map[string]any{"BackendState": "Running"})
	})
	endpoint.token = "secret"
	data, err := requestTailscaleLocalAPI(context.Background(), endpoint, "/localapi/v0/status?peers=false")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "Running") {
		t.Fatalf("data = %s", data)
	}
	_, password, ok := got.BasicAuth()
	if got.Host != tailscaleLocalAPIHost || got.URL.Path != "/localapi/v0/status" || got.URL.RawQuery != "peers=false" || got.Header.Get("Origin") != "" || got.Referer() != "" || !ok || password != "secret" {
		t.Fatalf("request = %s %s %v %q", got.Host, got.URL, got.Header, password)
	}
}

func TestRequestTailscaleStatusFails(t *testing.T) {
	forbidden := serveTailscaleTest(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "invalid localapi request", http.StatusForbidden)
	})
	if _, err := requestTailscaleLocalAPI(context.Background(), forbidden, "/localapi/v0/status?peers=false"); err == nil || !strings.Contains(err.Error(), "403") || !strings.Contains(err.Error(), "invalid localapi request") {
		t.Fatalf("forbidden = %v", err)
	}
	release := make(chan struct{})
	slow := serveTailscaleTest(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	defer close(release)
	start := time.Now()
	if _, err := requestTailscaleLocalAPI(context.Background(), slow, "/localapi/v0/status?peers=false"); err == nil {
		t.Fatal("slow request succeeded")
	}
	if elapsed := time.Since(start); elapsed > checkTailscaleTimeout+500*time.Millisecond {
		t.Fatalf("slow request took %s", elapsed)
	}
	_, err := requestTailscaleLocalAPI(context.Background(), tailscaleEndpoint{network: "unix", address: filepath.Join(t.TempDir(), "none")}, "/localapi/v0/status?peers=false")
	if err == nil || strings.Contains(err.Error(), "localapi") {
		t.Fatalf("missing socket = %v", err)
	}
	summary := checkTailscaleSummary(&checkTailscale{Err: err})
	if !strings.HasPrefix(summary, " · tailscale did not answer: dial unix ") {
		t.Fatalf("summary = %q", summary)
	}
}
