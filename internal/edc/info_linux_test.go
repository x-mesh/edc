//go:build linux

package edc

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestInfoMemoryFromLinuxRequiresAvailabilityAndKeepsCounterMeaning(t *testing.T) {
	values := map[string]uint64{"MemTotal": 1000, "MemAvailable": 400, "Cached": 200, "Buffers": 20, "Zswap": 0}
	memory, err := infoMemoryFromLinux(values)
	if err != nil || memory.Total-memory.Available != 600 || len(memory.Details) != 3 || memory.Details[0].Bytes != 200 || memory.Details[2].Bytes != 0 {
		t.Fatalf("memory = %+v, %v", memory, err)
	}
	for _, invalid := range []map[string]uint64{{"MemTotal": 1000}, {"MemAvailable": 400}, {"MemTotal": 1000, "MemAvailable": 1001}} {
		if _, err := infoMemoryFromLinux(invalid); err == nil {
			t.Fatalf("invalid memory counters accepted: %+v", invalid)
		}
	}
	if memory, err := infoMemoryFromLinux(map[string]uint64{"MemTotal": 1000, "MemAvailable": 0}); err != nil || memory.Available != 0 {
		t.Fatalf("zero available is valid: %+v, %v", memory, err)
	}
}

// 20.20.0.10의 값이다. NUMA 노드가 둘이고, overcommit은 heuristic이라 Committed가 limit을 넘어도 할당은 막히지 않는다.
func TestLinuxMemoryKernelLines(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"proc/sys/vm/overcommit_memory":              "0",
		"proc/sys/vm/swappiness":                     "10",
		"sys/kernel/mm/transparent_hugepage/enabled": "[always] madvise never",
		"sys/devices/system/node/node0/meminfo":      "Node 0 MemTotal:       4194304 kB\nNode 0 MemFree:        1048576 kB\n",
		"sys/devices/system/node/node1/meminfo":      "Node 1 MemTotal:       4194304 kB\nNode 1 MemFree:        3145728 kB\n",
		"sys/devices/system/node/node10/meminfo":     "Node 10 MemTotal:      1048576 kB\nNode 10 MemFree:       0 kB\n",
	}
	for name, content := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const gib = 1 << 30
	values := map[string]uint64{
		"AnonPages": 300 * gib, "Shmem": gib / 2, "SUnreclaim": gib / 2, "PageTables": gib, "KernelStack": gib / 4,
		"Dirty": 0, "Writeback": 0, "CommitLimit": 250 * gib, "Committed_AS": 400 * gib, "AnonHugePages": 280 * gib,
		"HugePages_Total": 1024 * 1024, "HugePages_Free": 512 * 1024, "Hugepagesize": 2 << 20, "HardwareCorrupted": 4 << 20,
	}
	read := func(path string) string { data, _ := os.ReadFile(path); return strings.TrimSpace(string(data)) }
	got := linuxMemoryKernelLines(values, root, read)
	want := [][]infoMemoryValue{
		{{"Anonymous", "300.00 GB"}, {"Shared (tmpfs/shm)", "512.0 MB"}},
		{{"Unreclaimable slab", "512.0 MB"}, {"Page tables", "1.0 GB"}, {"Kernel stacks", "256.0 MB"}},
		{{"Dirty", "0 B"}, {"Writeback", "0 B"}},
		{{"Committed", "400.00 GB of 250.00 GB limit (160%)"}, {"Overcommit", "heuristic"}},
		{{"THP", "always"}, {"THP in use", "280.00 GB"}, {"Huge pages", "512 free of 1024 × 2 MB"}},
		{{"Swappiness", "10"}},
		{{"Node 0", "3.00 GB / 4.00 GB"}, {"Node 1", "1.00 GB / 4.00 GB"}, {"Node 10", "1.00 GB / 1.00 GB"}},
		{{"Hardware corrupted", "4.0 MB"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("lines =\n%v\nwant\n%v", got, want)
	}
	if lines := linuxMemoryKernelLines(map[string]uint64{}, t.TempDir(), read); len(lines) != 3 {
		t.Fatalf("missing files should leave only the meminfo lines: %v", lines)
	}
}
