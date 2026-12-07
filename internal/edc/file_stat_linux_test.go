//go:build linux

package edc

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFileStatLinuxSparseFileAndMount(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sparse.img")
	handle, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := handle.Truncate(1 << 20); err != nil {
		t.Fatal(err)
	}
	handle.Close()
	result, terminal := fileStatTestRun(t, path)
	if result.Metrics["stat_size"] != float64(1<<20) {
		t.Fatalf("size: %+v", result.Metrics)
	}
	allocated, _ := result.Metrics["stat_allocated_bytes"].(float64)
	if allocated >= 1<<20-4096 && !strings.Contains(terminal, "allocated less than size") {
		t.Skipf("the filesystem allocated %v bytes for a hole", allocated)
	}
	if !strings.Contains(terminal, "allocated less than size: sparse, or compressed by the filesystem") {
		t.Fatalf("terminal:\n%s", terminal)
	}
	if result.Status != StatusPass {
		t.Fatalf("a sparse file is not a warning: %v", result.Warnings)
	}
	point, _ := result.Metrics["stat_mount_point"].(string)
	fsType, _ := result.Metrics["stat_fs_type"].(string)
	if point == "" || fsType == "" || !strings.HasPrefix(path, strings.TrimSuffix(point, "/")) {
		t.Fatalf("mount %q type %q for %s", point, fsType, path)
	}
}

func TestFileStatLinuxStatxAnswersForASymlinkItself(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink("nowhere", filepath.Join(dir, "dangling")); err != nil {
		t.Fatal(err)
	}
	fileTestInspectors(t, fileStatInspector)
	_, report := fileTestJSON(t, nil, filepath.Join(dir, "dangling"))
	result := fileTestOne(t, report)
	if result.Metrics["stat_size"] != float64(len("nowhere")) || result.Metrics["stat_ctime"] == nil {
		t.Fatalf("metrics: %+v", result.Metrics)
	}
}
