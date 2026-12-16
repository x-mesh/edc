package edc

import (
	"context"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// topDiskSpaceInterval은 남은 용량을 읽는 간격이다. 용량은 분 단위로 바뀌므로 표본마다 읽지 않는다.
	topDiskSpaceInterval = time.Minute
	// topDiskSpaceStale보다 오래된 값은 표본에 넣지 않는다. 마운트 표를 읽지 못하는 호스트는 예전 값 대신 "-"를 보인다.
	topDiskSpaceStale = 3 * topDiskSpaceInterval
	// topDiskSpaceReadLimit은 statfs 한 번을 기다리는 시간이다. 넘긴 마운트는 그 호출이 끝날 때까지 다시 묻지 않는다.
	topDiskSpaceReadLimit = 2 * time.Second
)

// topDiskSpace는 로컬 파일 시스템 중 남은 비율이 가장 낮은 것이다. 비율은 topDiskSpaceFreePct로 센다.
type topDiskSpace struct {
	Mount     string    `json:"mount"`
	FreePct   float64   `json:"free_pct"`
	FreeBytes uint64    `json:"free_bytes"`
	Time      time.Time `json:"time"`
	// Stalled는 statfs가 topDiskSpaceReadLimit 안에 답하지 않아 세지 못한 마운트다.
	Stalled []string `json:"stalled,omitempty"`
}

// topDiskSpaceSkipTypes는 남은 용량을 읽지 않는 파일 시스템이다. 네트워크 파일 시스템은 statfs가 원격에 묻고, 서버가
// 답하지 않으면 끝나지 않는다. 읽기 전용 image는 늘 0%라 가장 여유 없는 마운트로 뽑힌다.
var topDiskSpaceSkipTypes = map[string]bool{
	"nfs": true, "nfs4": true, "cifs": true, "smb3": true, "smbfs": true, "afpfs": true, "webdav": true, "9p": true,
	"virtiofs": true, "ceph": true, "glusterfs": true, "lustre": true, "gpfs": true,
	"squashfs": true, "iso9660": true, "udf": true, "erofs": true, "cramfs": true, "ramfs": true,
}

func topDiskSpaceLocal(mount diskMount) bool {
	fsType := mount.FSType
	if topDiskSpaceSkipTypes[fsType] || findPseudoFSTypes[fsType] || diskPseudoDevices[fsType] || strings.HasPrefix(fsType, "fuse") {
		return false
	}
	return !hiddenDisk(diskDetails{Mount: mount.Point, Device: mount.Source, Total: 1})
}

// topDiskSpaceReader는 마운트 표에서 로컬 파일 시스템을 골라 statfs로 읽는다. 목록에 없는 네트워크 파일 시스템이나
// 멈춘 장치에서 statfs가 끝나지 않아도, 그 마운트만 빼고 나머지는 계속 읽는다.
type topDiskSpaceReader struct {
	mounts func() ([]diskMount, error)
	statfs func(string) (duUsage, bool)
	limit  time.Duration
	mutex  sync.Mutex
	// hung은 아직 끝나지 않은 statfs의 마운트다. 그 호출이 끝나면 지운다.
	hung map[string]bool
}

func newTopDiskSpaceReader(mounts func() ([]diskMount, error), statfs func(string) (duUsage, bool), limit time.Duration) *topDiskSpaceReader {
	return &topDiskSpaceReader{mounts: mounts, statfs: statfs, limit: limit, hung: map[string]bool{}}
}

// statfsWithin은 statfs가 limit 안에 답하지 않으면 기다리지 않는다. 멈춘 호출은 고루틴 하나에 남고, 같은 마운트를 다시
// 묻지 않으므로 마운트마다 하나를 넘지 않는다.
func (reader *topDiskSpaceReader) statfsWithin(path string) (usage duUsage, ok, stalled bool) {
	reader.mutex.Lock()
	if reader.hung[path] {
		reader.mutex.Unlock()
		return duUsage{}, false, true
	}
	reader.mutex.Unlock()
	type reply struct {
		usage duUsage
		ok    bool
	}
	done := make(chan reply, 1)
	finished := false
	go func() {
		usage, ok := reader.statfs(path)
		reader.mutex.Lock()
		finished = true
		delete(reader.hung, path)
		reader.mutex.Unlock()
		done <- reply{usage, ok}
	}()
	timer := time.NewTimer(reader.limit)
	defer timer.Stop()
	select {
	case answer := <-done:
		return answer.usage, answer.ok, false
	case <-timer.C:
		reader.mutex.Lock()
		defer reader.mutex.Unlock()
		if finished {
			answer := <-done
			return answer.usage, answer.ok, false
		}
		reader.hung[path] = true
		return duUsage{}, false, true
	}
}

// read는 남은 비율이 가장 낮은 마운트를 고른다. 같은 장치를 여러 곳에 붙인 bind mount와 btrfs subvolume은 처음 마운트
// 하나만 센다. 읽기 전용 마운트는 더 차지 않으므로 세지 않는다.
func (reader *topDiskSpaceReader) read(now time.Time) (topDiskSpace, bool) {
	list, err := reader.mounts()
	if err != nil {
		return topDiskSpace{}, false
	}
	var worst topDiskSpace
	var stalled []string
	found := false
	seen := map[string]bool{}
	for _, mount := range list {
		key := mount.Source
		if key == "" {
			key = mount.Point
		}
		if !topDiskSpaceLocal(mount) || seen[key] {
			continue
		}
		usage, ok, hung := reader.statfsWithin(mount.Point)
		if hung {
			stalled = append(stalled, mount.Point)
		}
		if !ok || usage.ReadOnly || usage.Size == 0 || usage.Used+usage.Avail == 0 {
			continue
		}
		seen[key] = true
		free := topDiskSpaceFreePct(usage, runtime.GOOS)
		if !found || free < worst.FreePct {
			worst, found = topDiskSpace{Mount: mount.Point, FreePct: free, FreeBytes: usage.Avail, Time: now}, true
		}
	}
	worst.Stalled = stalled
	return worst, found
}

// topDiskSpaceFreePct는 Linux에서 df의 Use%처럼 root 예약 block을 빼고 센다. APFS는 container 하나를 여러 volume이
// 나눠 쓰므로 Used가 그 volume의 몫뿐이라, macOS에서는 container 크기에 대한 비율로 센다. APFS에는 예약 block이 없다.
func topDiskSpaceFreePct(usage duUsage, goos string) float64 {
	if goos == "darwin" {
		return float64(usage.Avail) / float64(usage.Size) * 100
	}
	return float64(usage.Avail) / float64(usage.Used+usage.Avail) * 100
}

// watchTopDiskSpace는 표본 루프와 따로 돈다. statfs가 멈춰도 CPU와 메모리 표본은 늦어지지 않는다.
func watchTopDiskSpace(ctx context.Context, store *atomic.Pointer[topDiskSpace], read func(time.Time) (topDiskSpace, bool), interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if space, ok := read(time.Now()); ok {
			store.Store(&space)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func topServeDiskSpace(space *topDiskSpace, now time.Time) *topDiskSpace {
	if space == nil || now.Sub(space.Time) > topDiskSpaceStale {
		return nil
	}
	return space
}
