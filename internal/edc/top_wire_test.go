package edc

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTopWireSampleRoundTrip(t *testing.T) {
	var sample topServeSample
	sample.SchemaVersion = topServeSchemaVersion
	sample.Name = "web-1"
	data, err := json.Marshal(sample)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"schema_version", "name", "time"} {
		if _, ok := fields[key]; !ok {
			t.Fatalf("%s missing at top level: %s", key, data)
		}
	}
	var back topServeSample
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if back.SchemaVersion != 1 || back.Name != "web-1" {
		t.Fatalf("round trip lost fields: %+v", back)
	}
}

func TestTopWireReadToken(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string, mode os.FileMode) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	good := "0123456789abcdef"
	if token, err := readTopServeToken(write("good", good, 0o600)); err != nil || token != good {
		t.Fatalf("good: %q %v", token, err)
	}
	if token, err := readTopServeToken(write("newline", good+"\n", 0o600)); err != nil || token != good {
		t.Fatalf("trailing newline: %q %v", token, err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(filepath.Join(dir, "good"), link); err != nil {
		t.Fatal(err)
	}
	bad := map[string]string{
		"missing": filepath.Join(dir, "missing"),
		"mode":    write("wide", good, 0o644),
		"symlink": link,
		"empty":   write("empty", "", 0o600),
		"short":   write("short", strings.Repeat("a", 15), 0o600),
		"long":    write("long", strings.Repeat("a", topServeTokenMaxRead+1), 0o600),
		"space":   write("space", "0123456789 abcdef", 0o600),
		"control": write("control", "0123456789\x01abcdef", 0o600),
	}
	for name, path := range bad {
		token, err := readTopServeToken(path)
		if err == nil || token != "" {
			t.Errorf("%s: want an error, got %q %v", name, token, err)
		} else if !strings.Contains(err.Error(), path) {
			t.Errorf("%s: error lacks the path: %v", name, err)
		}
	}
}

func TestTopWireAuthorized(t *testing.T) {
	token := "0123456789abcdef"
	if !topServeAuthorized("Bearer "+token, token) {
		t.Error("right token rejected")
	}
	for name, header := range map[string]string{
		"wrong":     "Bearer 0123456789abcdeX",
		"prefix":    "Bearer 0123456789abcde",
		"lowercase": "bearer " + token,
		"no scheme": token,
		"empty":     "",
	} {
		if topServeAuthorized(header, token) {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestTopWireRunTopUsage(t *testing.T) {
	for _, args := range [][]string{
		{"--group", "web", "--process", "nginx"},
		{"--group", "web", "-w", "x.db"},
		{"--group", "web", "--write", "x.db"},
		{"--group", "web", "--auto-record"},
		{"--group", "web", "--retain", "7d"},
		{"--group", "web", "--split", "cpu"},
		{"--group", "web", "--view", "cpu"},
		{"--group", "web", "--panels", "cpu"},
		{"--group", "web", "--columns", "cpu"},
		{"--group", "web", "--interface", "all"},
		{"--group", "web", "-d"},
		{"--group", "web", "--detail"},
		{"--group", "web", "--ebpf"},
		{"--group", "web", "--full"},
		{"--group", "web", "--port", "0"},
		{"--group", "web", "--port", "65536"},
		{"--ca", "ca.pem"},
		{"--inventory", "inv.yaml"},
		{"--token-file", "t"},
		{"--port", "9797"},
	} {
		if code := runTop(args, "test"); code != 2 {
			t.Errorf("runTop(%v) = %d, want 2", args, code)
		}
	}
}
