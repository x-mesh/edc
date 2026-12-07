package edc

import (
	"context"
	"fmt"
	"io/fs"
	"os/user"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const (
	fileStatOrder = 100
	// fileStatBlockSize는 "할당이 크기보다 한 block 이상 적다"의 block이다. 작은 파일을 inode에 담는 파일 시스템은 크기보다 적게 할당하므로
	// block 미만의 차이는 희소 파일로 보지 않는다.
	fileStatBlockSize = 4096
	// fileStatLookupTimeout은 사용자와 그룹 이름 조회에 주는 시간이다. NSS가 LDAP 같은 원격 원천을 기다릴 수 있다.
	fileStatLookupTimeout = time.Second
	fileStatSpecialBits   = fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky
)

// fileStatData는 stat 검사기가 한 경로에서 읽은 값이다. 운영체제마다 채우는 필드가 달라서 Has* 필드와 0 시각으로 "없음"을 나타낸다.
type fileStatData struct {
	Kind string
	// Mode는 권한과 setuid, setgid, sticky 비트만 담는다.
	Mode fs.FileMode
	Size int64

	HasOwner bool
	UID, GID uint32
	// Owner와 Group은 이름 조회가 답한 경우에만 채운다.
	Owner, Group string

	HasLinks bool
	Links    uint64

	HasAllocated bool
	Allocated    int64

	Mtime, Ctime, Atime, Birth time.Time

	MountPoint, FSType string

	HasDevice    bool
	Major, Minor uint32

	// Target은 심볼릭 링크가 가리키는 곳이다. 링크가 풀리지 않으면 nil이다.
	Target *fileStatTarget
}

type fileStatTarget struct {
	Path string
	Mode fs.FileMode
	Size int64
}

var fileStatInspector = fileInspector{
	Name:    "stat",
	Order:   fileStatOrder,
	Applies: func(f *fileFacts) bool { return f.Info != nil },
	Inspect: func(ctx context.Context, f *fileFacts) fileOutput {
		return fileStatBuild(fileStatCollect(ctx, f))
	},
}

func init() { registerFileInspector(fileStatInspector) }

func fileStatCollect(ctx context.Context, f *fileFacts) fileStatData {
	data := fileStatData{
		Kind:  f.Kind,
		Mode:  f.Info.Mode() & fileStatSpecialBits,
		Size:  f.Info.Size(),
		Mtime: f.Info.ModTime(),
	}
	fileStatPlatform(f, &data)
	if data.HasOwner {
		data.Owner, data.Group = fileStatNames(ctx, data.UID, data.GID)
	}
	if f.Kind == "symlink" && f.Target != nil {
		data.Target = &fileStatTarget{Path: f.RealPath, Mode: f.Target.Mode() & fileStatSpecialBits, Size: f.Target.Size()}
	}
	return data
}

// fileStatLookupName은 테스트가 바꾸는 이름 조회다. kind는 "user" 또는 "group"이다.
var fileStatLookupName = func(kind string, id uint32) (string, bool) {
	if kind == "user" {
		found, err := user.LookupId(strconv.FormatUint(uint64(id), 10))
		if err != nil {
			return "", false
		}
		return found.Username, true
	}
	found, err := user.LookupGroupId(strconv.FormatUint(uint64(id), 10))
	if err != nil {
		return "", false
	}
	return found.Name, true
}

// fileStatLookupHung은 이름 조회가 제한 시간을 넘긴 적이 있다는 표시다. 멈춘 조회는 끝나지 않으므로 같은 프로세스에서
// 다시 시작하지 않는다. 경로마다 goroutine이 하나씩 쌓이는 것을 막는다.
var fileStatLookupHung atomic.Bool

// fileStatNames는 조회가 제한 시간 안에 답하지 않으면 이름 없이 돌아온다. 멈춘 조회 goroutine은 자기 채널에만 쓴다.
func fileStatNames(ctx context.Context, uid, gid uint32) (owner, group string) {
	if fileStatLookupHung.Load() {
		return "", ""
	}
	ctx, cancel := context.WithTimeout(ctx, fileStatLookupTimeout)
	defer cancel()
	type answer struct{ owner, group string }
	done := make(chan answer, 1)
	lookup := fileStatLookupName
	go func() {
		var result answer
		if name, ok := lookup("user", uid); ok {
			result.owner = name
		}
		if name, ok := lookup("group", gid); ok {
			result.group = name
		}
		done <- result
	}()
	select {
	case result := <-done:
		return result.owner, result.group
	case <-ctx.Done():
		fileStatLookupHung.Store(true)
		return "", ""
	}
}

// fileStatModeText는 rwx 아홉 글자다. setuid, setgid는 실행 비트 자리에 s(실행 없음이면 S), sticky는 t(T)로 쓴다.
func fileStatModeText(mode fs.FileMode) string {
	text := []byte("---------")
	for index := range text {
		if mode&(1<<(8-index)) != 0 {
			text[index] = "rwx"[index%3]
		}
	}
	special := func(flag fs.FileMode, at int, lower, upper byte) {
		if mode&flag == 0 {
			return
		}
		if text[at] == 'x' {
			text[at] = lower
		} else {
			text[at] = upper
		}
	}
	special(fs.ModeSetuid, 2, 's', 'S')
	special(fs.ModeSetgid, 5, 's', 'S')
	special(fs.ModeSticky, 8, 't', 'T')
	return string(text)
}

// fileStatModeOctal은 chmod에 쓰는 숫자다. 특수 비트가 없어도 네 자리다.
func fileStatModeOctal(mode fs.FileMode) string {
	value := uint32(mode.Perm())
	if mode&fs.ModeSetuid != 0 {
		value |= 0o4000
	}
	if mode&fs.ModeSetgid != 0 {
		value |= 0o2000
	}
	if mode&fs.ModeSticky != 0 {
		value |= 0o1000
	}
	return fmt.Sprintf("%04o", value)
}

func fileStatAllocatedLess(size, allocated int64) bool {
	return size-allocated >= fileStatBlockSize
}

// fileStatMountFor는 경로를 덮는 mount 가운데 지점이 가장 긴 것을 고른다. 같은 지점에 여러 번 mount했으면(덮어쓴 mount) 나중 항목이 현재 보이는 것이다.
func fileStatMountFor(mounts []diskMount, path string) (point, fsType string, ok bool) {
	best := -1
	for _, mount := range mounts {
		covers := mount.Point == "/" || path == mount.Point || strings.HasPrefix(path, strings.TrimSuffix(mount.Point, "/")+"/")
		if covers && len(mount.Point) >= best {
			best = len(mount.Point)
			point, fsType, ok = mount.Point, mount.FSType, true
		}
	}
	return point, fsType, ok
}

func fileStatBuild(data fileStatData) fileOutput {
	metrics := map[string]any{
		"stat_mode":      fileStatModeOctal(data.Mode),
		"stat_mode_text": fileStatModeText(data.Mode),
		"stat_size":      data.Size,
	}
	var lines []fileLine
	add := func(label, value string) {
		lines = append(lines, fileLine{Label: T("file.stat.label." + label), Value: value})
	}
	addTime := func(key, label string, at time.Time) {
		if at.IsZero() {
			return
		}
		metrics["stat_"+key] = at.UTC().Format(time.RFC3339Nano)
		add(label, at.Local().Format("2006-01-02 15:04:05 -0700"))
	}

	add("mode", fileStatModeOctal(data.Mode)+" ("+fileStatModeText(data.Mode)+")")
	if data.HasOwner {
		metrics["stat_uid"], metrics["stat_gid"] = data.UID, data.GID
		if data.Owner != "" {
			metrics["stat_owner"] = data.Owner
		}
		if data.Group != "" {
			metrics["stat_group"] = data.Group
		}
		add("owner", fileStatIDText(data.Owner, data.UID))
		add("group", fileStatIDText(data.Group, data.GID))
	}
	if data.HasLinks {
		metrics["stat_links"] = data.Links
		add("links", strconv.FormatUint(data.Links, 10))
	}
	add("size", fileStatSizeText(data.Size))
	if data.HasAllocated {
		metrics["stat_allocated_bytes"] = data.Allocated
		value := fileStatSizeText(data.Allocated)
		if data.Kind == "regular" && fileStatAllocatedLess(data.Size, data.Allocated) {
			value += " (" + T("file.stat.allocated_less") + ")"
		}
		add("allocated", value)
	}
	if data.HasDevice {
		metrics["stat_major"], metrics["stat_minor"] = data.Major, data.Minor
		add("device", fmt.Sprintf("%d, %d", data.Major, data.Minor))
	}
	addTime("mtime", "mtime", data.Mtime)
	addTime("ctime", "ctime", data.Ctime)
	addTime("atime", "atime", data.Atime)
	addTime("birth", "birth", data.Birth)
	if data.MountPoint != "" {
		metrics["stat_mount_point"] = data.MountPoint
		add("mount", data.MountPoint)
	}
	if data.FSType != "" {
		metrics["stat_fs_type"] = data.FSType
		add("fs_type", data.FSType)
	}
	if data.Target != nil {
		metrics["stat_target"] = map[string]any{
			"path": data.Target.Path, "mode": fileStatModeOctal(data.Target.Mode),
			"mode_text": fileStatModeText(data.Target.Mode), "size": data.Target.Size,
		}
		add("target", fmt.Sprintf("%s (%s, %s)", data.Target.Path, fileStatModeOctal(data.Target.Mode), fileStatSizeText(data.Target.Size)))
	}
	return fileOutput{Metrics: metrics, Sections: []fileSection{{Title: T("file.stat.title"), Lines: lines}}}
}

// fileStatIDText는 이름이 있으면 "name (501)"이고, 조회가 답하지 않았으면 숫자만 쓴다.
func fileStatIDText(name string, id uint32) string {
	if name == "" {
		return strconv.FormatUint(uint64(id), 10)
	}
	return fmt.Sprintf("%s (%d)", name, id)
}

func fileStatSizeText(bytes int64) string {
	if bytes < 1024 {
		return T("file.stat.bytes", bytes)
	}
	return T("file.stat.bytes_scaled", bytes, fileSizeText(bytes))
}

// fileSizeText는 edc file의 짧은 크기 표기다. 1024바이트 미만은 B로, 그 이상은 KiB부터 2진 단위로 쓴다.
func fileSizeText(bytes int64) string {
	if bytes < 1024 {
		return fmt.Sprintf("%d B", bytes)
	}
	value, unit := float64(bytes), ""
	for _, next := range []string{"KiB", "MiB", "GiB", "TiB", "PiB", "EiB"} {
		value /= 1024
		unit = next
		if value < 1024 {
			break
		}
	}
	return fmt.Sprintf("%.1f %s", value, unit)
}
