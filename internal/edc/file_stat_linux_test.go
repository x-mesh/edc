//go:build linux

package edc

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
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

func TestFileStatLinuxFallsBackToLstatWhenStatxIsBlocked(t *testing.T) {
	saved := fileStatxCall
	fileStatxCall = func(string) (unix.Statx_t, error) { return unix.Statx_t{}, unix.ENOSYS }
	t.Cleanup(func() { fileStatxCall = saved })
	result, _ := fileStatTestRun(t, "/dev/null")
	if result.Metrics["stat_major"] != float64(1) || result.Metrics["stat_minor"] != float64(3) {
		t.Fatalf("device numbers from the Lstat fallback: %+v", result.Metrics)
	}
	for _, key := range []string{"stat_uid", "stat_links", "stat_ctime", "stat_atime"} {
		if result.Metrics[key] == nil {
			t.Errorf("no %s: %+v", key, result.Metrics)
		}
	}
	if result.Metrics["stat_birth"] != nil {
		t.Errorf("the fallback has no birth time")
	}
}
