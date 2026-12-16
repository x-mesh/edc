package edc

import (
	"context"
	"errors"
	"math"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestReadTopDiskSpacePicksLeastFreeLocalMount(t *testing.T) {
	mounts := []diskMount{
		{Point: "/", FSType: "ext4", Source: "/dev/sda1"},
		{Point: "/var", FSType: "xfs", Source: "/dev/sdb1"},
		// 아래는 모두 남은 용량이 0이지만 로컬 저장 장치가 아니거나 이미 센 장치라 뽑히지 않는다.
		{Point: "/mnt/share", FSType: "nfs4", Source: "server:/export"},
		{Point: "/mnt/sshfs", FSType: "fuse.sshfs", Source: "user@host:"},
		{Point: "/run", FSType: "tmpfs", Source: "tmpfs"},
		{Point: "/media/cdrom", FSType: "iso9660", Source: "/dev/sr0"},
		{Point: "/snap/core/1", FSType: "ext4", Source: "/dev/loop9"},
		{Point: "/proc", FSType: "proc", Source: "proc"},
		{Point: "/var/lib/docker/overlay2/x/merged", FSType: "overlay", Source: "overlay"},
		{Point: "/srv/bind", FSType: "ext4", Source: "/dev/sda1"},
		{Point: "/mnt/image", FSType: "ext4", Source: "/dev/loop3"},
	}
	usage := map[string]duUsage{
		"/":    {Size: 100, Used: 60, Avail: 40},
		"/var": {Size: 100, Used: 90, Avail: 10},
		// ro,loop로 붙인 ext4 image는 늘 차 있지만 더 차지 않는다.
		"/mnt/image": {Size: 100, Used: 100, ReadOnly: true},
	}
	var asked []string
	statfs := func(path string) (duUsage, bool) {
		asked = append(asked, path)
		if value, ok := usage[path]; ok {
			return value, true
		}
		return duUsage{Size: 100, Used: 100}, true
	}
	now := time.Unix(1700000000, 0)
	space, ok := newTopDiskSpaceReader(func() ([]diskMount, error) { return mounts, nil }, statfs, time.Second).read(now)
	if !ok || space.Mount != "/var" || space.FreePct != 10 || space.FreeBytes != 10 || !space.Time.Equal(now) {
		t.Fatalf("space %+v ok %v", space, ok)
	}
	if len(asked) != 3 {
		t.Fatalf("statfs asked %v", asked)
	}
}

func TestReadTopDiskSpaceWithoutMounts(t *testing.T) {
	statfs := func(string) (duUsage, bool) { return duUsage{}, false }
	if _, ok := newTopDiskSpaceReader(func() ([]diskMount, error) { return nil, errors.New("no table") }, statfs, time.Second).read(time.Now()); ok {
		t.Fatal("a failed mount table gave a value")
	}
	mounts := func() ([]diskMount, error) {
		return []diskMount{{Point: "/", FSType: "ext4", Source: "/dev/sda1"}}, nil
	}
	if _, ok := newTopDiskSpaceReader(mounts, statfs, time.Second).read(time.Now()); ok {
		t.Fatal("a failed statfs gave a value")
	}
}

func TestTopServeDiskSpaceDropsStaleValue(t *testing.T) {
	now := time.Unix(1700000000, 0)
	fresh := &topDiskSpace{Mount: "/", Time: now.Add(-topDiskSpaceStale)}
	if topServeDiskSpace(fresh, now) != fresh {
		t.Fatal("a value at the limit was dropped")
	}
	if topServeDiskSpace(&topDiskSpace{Mount: "/", Time: now.Add(-topDiskSpaceStale - time.Second)}, now) != nil {
		t.Fatal("a stale value was kept")
	}
	if topServeDiskSpace(nil, now) != nil {
		t.Fatal("nil became a value")
	}
}

// 첫 값은 시작하자마자 읽고, 읽기에 실패한 주기는 앞의 값을 지우지 않는다.
func TestWatchTopDiskSpaceKeepsLastValue(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var store atomic.Pointer[topDiskSpace]
	reads := make(chan int, 8)
	count := 0
	read := func(now time.Time) (topDiskSpace, bool) {
		count++
		reads <- count
		return topDiskSpace{Mount: "/", FreePct: 50, Time: now}, count == 1
	}
	done := make(chan struct{})
	go func() { watchTopDiskSpace(ctx, &store, read, 10*time.Millisecond); close(done) }()
	for <-reads < 3 {
	}
	cancel()
	<-done
	if space := store.Load(); space == nil || space.FreePct != 50 {
		t.Fatalf("store %+v", space)
	}
}

func TestTopGroupDiskFreeLevel(t *testing.T) {
	result := topGroupOKResult("a", 10, 10, time.Unix(1700000000, 0))
	for _, test := range []struct {
		free float64
		want topLevel
	}{{50, topLevelNormal}, {8, topLevelWarn}, {3, topLevelDanger}} {
		result.metrics.DiskSpace = &topDiskSpace{Mount: "/", FreePct: test.free}
		if got := topGroupColumnDiskFree.level(result); got != test.want {
			t.Fatalf("free %.0f%%: level %v", test.free, got)
		}
	}
	result.metrics.DiskSpace = nil
	if got := topGroupColumnDiskFree.text(result); got != "-" {
		t.Fatalf("no value: %q", got)
	}
}

// ext4는 root 예약 block을 빼고 df와 같은 비율을 내고, APFS는 다른 volume이 쓴 양까지 container 크기에 대해 센다.
func TestTopDiskSpaceFreePct(t *testing.T) {
	ext4 := duUsage{Size: 100, Used: 50, Avail: 45}
	if got := topDiskSpaceFreePct(ext4, "linux"); math.Abs(got-47.368) > 0.01 {
		t.Fatalf("linux: %.3f", got)
	}
	apfs := duUsage{Size: 926, Used: 13, Avail: 73}
	if got := topDiskSpaceFreePct(apfs, "darwin"); math.Abs(got-7.883) > 0.01 {
		t.Fatalf("darwin: %.3f", got)
	}
}

// 끝나지 않는 statfs는 그 마운트만 빼고, 끝날 때까지 다시 묻지 않는다. 다른 마운트는 계속 읽는다.
func TestTopDiskSpaceReaderSkipsHungMount(t *testing.T) {
	release := make(chan struct{})
	var calls atomic.Int32
	statfs := func(path string) (duUsage, bool) {
		if path == "/stuck" {
			calls.Add(1)
			<-release
		}
		return duUsage{Size: 100, Used: 50, Avail: 50}, true
	}
	mounts := func() ([]diskMount, error) {
		return []diskMount{{Point: "/", FSType: "ext4", Source: "/dev/sda1"}, {Point: "/stuck", FSType: "ocfs2", Source: "/dev/sdc1"}}, nil
	}
	reader := newTopDiskSpaceReader(mounts, statfs, 20*time.Millisecond)
	for round := 0; round < 2; round++ {
		space, ok := reader.read(time.Now())
		if !ok || space.Mount != "/" || len(space.Stalled) != 1 || space.Stalled[0] != "/stuck" {
			t.Fatalf("round %d: %+v %v", round, space, ok)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("the hung mount was asked %d times", calls.Load())
	}
	close(release)
	deadline := time.Now().Add(time.Second)
	for {
		reader.mutex.Lock()
		hung := reader.hung["/stuck"]
		reader.mutex.Unlock()
		if !hung {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the mount stayed hung after statfs returned")
		}
		time.Sleep(time.Millisecond)
	}
	if space, _ := reader.read(time.Now()); len(space.Stalled) != 0 {
		t.Fatalf("stalled after return: %v", space.Stalled)
	}
}

func TestTopGroupDecodeReportsStalledMounts(t *testing.T) {
	body := topGroupSampleBody("a", func(f map[string]interface{}) {
		f["disk_space"] = map[string]interface{}{"mount": "/", "free_pct": 50, "free_bytes": 1 << 30, "time": "2026-12-16T00:00:00Z", "stalled": []string{"/mnt/a", "/mnt/b"}}
	})
	result := topGroupDecode("a", body)
	if result.State != topGroupStateOK || !strings.Contains(result.Detail, "/mnt/a, /mnt/b") {
		t.Fatalf("%+v", result)
	}
}
