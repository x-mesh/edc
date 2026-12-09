package edc

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTopServeGroupRoundTrip(t *testing.T) {
	hub := newTopServeHub()
	server := httptest.NewServer(newTopServeHandler(topServeTestToken, hub, nil))
	t.Cleanup(func() {
		hub.Close()
		server.Close()
	})
	hub.Publish(topServeTestFrame(7))
	inventory := filepath.Join(t.TempDir(), "inventory.yaml")
	writeRemoteFixture(t, inventory, "hosts: [{name: web-1}]\ngroups: {web: [web-1]}\n")

	run := func(tokenPath string) (int, topGroupResult) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := runTopGroup(topGroupOptions{
			group: "web", inventoryPath: inventory, tokenFile: tokenPath, port: topServeDefaultPort,
			interval: time.Second, count: 1, json: true, jsonPath: "-", top: 0, rank: topViewCPU,
			endpoint: func(remoteHost, bool, int) string { return server.URL },
			stdout:   &stdout, stderr: &stderr,
		})
		lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
		if len(lines) != 1 {
			t.Fatalf("stdout = %q, stderr = %q", stdout.String(), stderr.String())
		}
		var result topGroupResult
		if err := json.Unmarshal([]byte(lines[0]), &result); err != nil {
			t.Fatalf("%v: %q", err, lines[0])
		}
		return code, result
	}

	code, result := run(topServeTokenFile(t, 0o600, topServeTestToken))
	if code != 0 || result.State != topGroupStateOK || result.Sample == nil {
		t.Fatalf("code = %d, result = %+v", code, result)
	}
	if result.Sample.Name != "web-1" || result.Sample.SchemaVersion != topServeSchemaVersion || result.Sample.Load1 != 7 {
		t.Fatalf("sample = %+v", result.Sample)
	}

	code, result = run(topServeTokenFile(t, 0o600, "another-token-0123456789"))
	if code != 1 || result.State != topGroupStateAuth || result.Sample != nil {
		t.Fatalf("code = %d, result = %+v", code, result)
	}
}

type topGroupBrokenWriter struct{}

func (topGroupBrokenWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func TestTopGroupWriteFailureExitsOne(t *testing.T) {
	hub := newTopServeHub()
	server := httptest.NewServer(newTopServeHandler(topServeTestToken, hub, nil))
	t.Cleanup(func() {
		hub.Close()
		server.Close()
	})
	hub.Publish(topServeTestFrame(7))
	inventory := filepath.Join(t.TempDir(), "inventory.yaml")
	writeRemoteFixture(t, inventory, "hosts: [{name: web-1}]\ngroups: {web: [web-1]}\n")
	for _, jsonPath := range []string{"-", ""} {
		var stderr bytes.Buffer
		code := runTopGroup(topGroupOptions{
			group: "web", inventoryPath: inventory, tokenFile: topServeTokenFile(t, 0o600, topServeTestToken), port: topServeDefaultPort,
			interval: time.Second, count: 1, json: jsonPath != "", jsonPath: jsonPath, rank: topViewCPU,
			endpoint: func(remoteHost, bool, int) string { return server.URL },
			stdout:   topGroupBrokenWriter{}, stderr: &stderr,
		})
		if code != 1 || !strings.Contains(stderr.String(), "disk full") {
			t.Errorf("json %q: code = %d, stderr = %q", jsonPath, code, stderr.String())
		}
	}
}
