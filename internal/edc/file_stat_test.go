package edc

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestFileSizeTextUsesBinaryUnits(t *testing.T) {
	fileTestEnglish(t)
	for bytes, want := range map[int64]string{0: "0 B", 512: "512 B", 1023: "1023 B", 1024: "1.0 KiB", 2048: "2.0 KiB", 31 << 20: "31.0 MiB", 3 << 30: "3.0 GiB"} {
		if got := fileSizeText(bytes); got != want {
			t.Fatalf("%d: %q want %q", bytes, got, want)
		}
	}
	if got := fileStatSizeText(2048); got != "2048 bytes (2.0 KiB)" {
		t.Fatalf("stat: %q", got)
	}
	if got := fileStatSizeText(5); got != "5 bytes" {
		t.Fatalf("stat: %q", got)
	}
}

func TestFileStatModeText(t *testing.T) {
	cases := []struct {
		mode fs.FileMode
		text string
		oct  string
	}{
		{0o644, "rw-r--r--", "0644"},
		{0o755 | fs.ModeSetuid, "rwsr-xr-x", "4755"},
		{0o644 | fs.ModeSetuid, "rwSr--r--", "4644"},
		{0o755 | fs.ModeSetgid, "rwxr-sr-x", "2755"},
		{0o745 | fs.ModeSetgid, "rwxr-Sr-x", "2745"},
		{0o777 | fs.ModeSticky, "rwxrwxrwt", "1777"},
		{0o776 | fs.ModeSticky, "rwxrwxrwT", "1776"},
		{0o4000 | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky, "--S--S--T", "7000"},
		{0, "---------", "0000"},
	}
	for _, item := range cases {
		mode := item.mode &^ 0o4000
		if got := fileStatModeText(mode); got != item.text {
			t.Errorf("text of %v: %q, want %q", item.mode, got, item.text)
		}
		if got := fileStatModeOctal(mode); got != item.oct {
			t.Errorf("octal of %v: %q, want %q", item.mode, got, item.oct)
		}
	}
}

func TestFileStatAllocatedLessThanSize(t *testing.T) {
	cases := []struct {
		size, allocated int64
		less            bool
	}{
		{1 << 20, 0, true},
		{1 << 20, 1<<20 - 4096, true},
		{1 << 20, 1<<20 - 4095, false},
		{100, 4096, false},
		{100, 0, false},
		{0, 0, false},
		{1 << 20, 1 << 20, false},
	}
	for _, item := range cases {
		if got := fileStatAllocatedLess(item.size, item.allocated); got != item.less {
			t.Errorf("size %d allocated %d: %v, want %v", item.size, item.allocated, got, item.less)
		}
	}
}

func TestFileStatMountChoice(t *testing.T) {
	mounts := parseMountInfo(strings.Join([]string{
		"22 1 8:1 / / rw - ext4 /dev/sda1 rw",
		"23 22 8:2 / /data rw - xfs /dev/sda2 rw",
		"24 23 8:3 / /data/my\\040disk rw - btrfs /dev/sda3 rw",
		"25 22 0:30 / /data/ro rw - tmpfs tmpfs rw",
		"26 22 0:31 / /over rw - ext4 /dev/sdb1 rw",
		"27 22 0:32 / /over rw - overlay overlay rw",
	}, "\n"))
	cases := []struct{ path, point, fsType string }{
		{"/etc/passwd", "/", "ext4"},
		{"/data", "/data", "xfs"},
		{"/data/file", "/data", "xfs"},
		{"/database/file", "/", "ext4"},
		{"/data/my disk/x/y", "/data/my disk", "btrfs"},
		{"/data/ro", "/data/ro", "tmpfs"},
		{"/over/file", "/over", "overlay"},
	}
	for _, item := range cases {
		point, fsType, ok := fileStatMountFor(mounts, item.path)
		if !ok || point != item.point || fsType != item.fsType {
			t.Errorf("%s: %q %q %v, want %q %q", item.path, point, fsType, ok, item.point, item.fsType)
		}
	}
	if _, _, ok := fileStatMountFor(nil, "/x"); ok {
		t.Error("no mounts must give no answer")
	}
}

func fileStatTestRun(t *testing.T, path string) (Result, string) {
	t.Helper()
	fileTestInspectors(t, fileStatInspector)
	code, report := fileTestJSON(t, nil, path)
	if code != 0 {
		t.Fatalf("exit %d: %+v", code, report)
	}
	result := fileTestOne(t, report)
	_, terminal := fileTestTerminal(t, nil, path)
	return result, terminal
}

func TestFileStatRegularFileMetrics(t *testing.T) {
	path := fileTestWrite(t, t.TempDir(), "a.txt", []byte("hello\n"))
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	result, terminal := fileStatTestRun(t, path)
	if result.Metrics["stat_mode"] != "0640" || result.Metrics["stat_mode_text"] != "rw-r-----" || result.Metrics["stat_size"] != float64(6) {
		t.Fatalf("metrics: %+v", result.Metrics)
	}
	if _, err := time.Parse(time.RFC3339, result.Metrics["stat_mtime"].(string)); err != nil {
		t.Fatalf("mtime: %v", err)
	}
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		for _, key := range []string{"stat_uid", "stat_gid", "stat_links", "stat_allocated_bytes", "stat_ctime", "stat_atime", "stat_mount_point", "stat_fs_type"} {
			if result.Metrics[key] == nil {
				t.Errorf("no %s: %+v", key, result.Metrics)
			}
		}
		if result.Metrics["stat_links"] != float64(1) {
			t.Errorf("links: %v", result.Metrics["stat_links"])
		}
	}
	if _, ok := result.Metrics["stat_target"]; ok {
		t.Errorf("a regular file has no target: %+v", result.Metrics)
	}
	if !strings.Contains(terminal, "rw-r-----") || !strings.Contains(terminal, "0640") {
		t.Fatalf("terminal:\n%s", terminal)
	}
	if result.Status != StatusPass {
		t.Fatalf("status %s: %v", result.Status, result.Warnings)
	}
}

func TestFileStatSymlinkReportsTheLinkAndItsTarget(t *testing.T) {
	dir := t.TempDir()
	target := fileTestWrite(t, dir, "target.bin", make([]byte, 100))
	link := filepath.Join(dir, "link")
	if err := os.Symlink(filepath.Base(target), link); err != nil {
		t.Fatal(err)
	}
	result, _ := fileStatTestRun(t, link)
	if result.Metrics["stat_size"] != float64(len("target.bin")) {
		t.Errorf("the link itself is measured: %v", result.Metrics["stat_size"])
	}
	resolved, ok := result.Metrics["stat_target"].(map[string]interface{})
	if !ok || resolved["size"] != float64(100) || resolved["mode"] == nil {
		t.Fatalf("target: %#v", result.Metrics["stat_target"])
	}
}

func TestFileStatDeviceFileGivesNumbersAndIsNotOpened(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("needs /dev/null")
	}
	result, _ := fileStatTestRun(t, "/dev/null")
	if result.Metrics["stat_major"] == nil || result.Metrics["stat_minor"] == nil {
		t.Fatalf("metrics: %+v", result.Metrics)
	}
}

func TestFileStatSparseIsANoteNotAWarning(t *testing.T) {
	fileTestEnglish(t)
	output := fileStatBuild(fileStatData{Kind: "regular", Mode: 0o644, Size: 1 << 20, Allocated: 0, HasAllocated: true})
	if len(output.Warnings) != 0 || output.Fail != "" {
		t.Fatalf("output: %+v", output)
	}
	var found bool
	for _, line := range output.Sections[0].Lines {
		if strings.Contains(line.Value, "allocated less than size: sparse, or compressed by the filesystem") {
			found = true
		}
	}
	if !found {
		t.Fatalf("lines: %+v", output.Sections[0].Lines)
	}
	if output.Metrics["stat_allocated_bytes"] != int64(0) {
		t.Errorf("metrics: %+v", output.Metrics)
	}

	dense := fileStatBuild(fileStatData{Kind: "regular", Mode: 0o644, Size: 100, Allocated: 4096, HasAllocated: true})
	for _, line := range dense.Sections[0].Lines {
		if strings.Contains(line.Value, "sparse") {
			t.Errorf("a dense file is not sparse: %+v", line)
		}
	}
}

func TestFileStatOmitsWhatTheFilesystemDoesNotGive(t *testing.T) {
	fileTestEnglish(t)
	output := fileStatBuild(fileStatData{Kind: "regular", Mode: 0o600, Size: 1})
	for _, key := range []string{"stat_birth", "stat_uid", "stat_owner", "stat_allocated_bytes", "stat_mount_point", "stat_major"} {
		if _, ok := output.Metrics[key]; ok {
			t.Errorf("%s must be absent: %+v", key, output.Metrics)
		}
	}
}

func TestFileStatOwnerNamesAreCleanedBeforeTheyAreShown(t *testing.T) {
	fileTestEnglish(t)
	output := fileStatBuild(fileStatData{Kind: "regular", Mode: 0o600, HasOwner: true, UID: 7, GID: 8, Owner: "evil\x1b[31mname", Group: "grp"})
	var shown strings.Builder
	for _, line := range output.Sections[0].Lines {
		shown.WriteString(viewSanitize(line.Value))
	}
	if strings.Contains(shown.String(), "\x1b") || !strings.Contains(shown.String(), "grp") {
		t.Fatalf("lines: %q", shown.String())
	}
}

func TestFileStatOwnerLookupThatHangsDoesNotHoldTheInspector(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	saved := fileStatLookupName
	fileStatLookupName = func(string, uint32) (string, bool) {
		<-release
		return "late", true
	}
	fileStatLookupHung.Store(false)
	t.Cleanup(func() { fileStatLookupName = saved; fileStatLookupHung.Store(false) })
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	started := time.Now()
	owner, group := fileStatNames(ctx, 1, 2)
	if owner != "" || group != "" || time.Since(started) > 2*time.Second {
		t.Fatalf("owner %q group %q after %v", owner, group, time.Since(started))
	}
}

func TestFileStatLookupThatHungIsNotStartedAgain(t *testing.T) {
	release := make(chan struct{})
	var calls atomic.Int32
	saved := fileStatLookupName
	fileStatLookupName = func(string, uint32) (string, bool) {
		calls.Add(1)
		<-release
		return "late", true
	}
	fileStatLookupHung.Store(false)
	t.Cleanup(func() {
		close(release)
		fileStatLookupName = saved
		fileStatLookupHung.Store(false)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	fileStatNames(ctx, 1, 2)
	for index := 0; index < 5; index++ {
		started := time.Now()
		if owner, group := fileStatNames(context.Background(), 1, 2); owner != "" || group != "" || time.Since(started) > time.Second {
			t.Fatalf("a lookup that hung must not be waited for again: %q %q after %v", owner, group, time.Since(started))
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("%d lookups started, want 1", calls.Load())
	}
}
