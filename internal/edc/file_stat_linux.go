//go:build linux

package edc

import (
	"errors"
	"io"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// fileStatMountInfoLimit은 mountinfo를 읽는 상한이다. mount가 아주 많은 호스트에서도 메모리를 묶지 않는다.
const fileStatMountInfoLimit = 8 << 20

// fileStatx는 심볼릭 링크를 따라가지 않는 statx 호출 하나다. attr 검사기가 같은 호출을 다시 쓴다.
var fileStatxCall = fileStatx

func fileStatx(path string) (unix.Statx_t, error) {
	var stat unix.Statx_t
	err := unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW|unix.AT_STATX_SYNC_AS_STAT, unix.STATX_BASIC_STATS|unix.STATX_BTIME, &stat)
	return stat, err
}

func fileStatPlatform(f *fileFacts, data *fileStatData) {
	stat, err := fileStatxCall(f.Path)
	switch {
	case err == nil:
		fileStatFromStatx(&stat, f, data)
	case errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EPERM):
		// 4.11보다 오래된 커널이나 seccomp가 statx를 막으면 Lstat이 준 값을 쓴다. 생성 시각은 없다.
		if raw, ok := f.Info.Sys().(*syscall.Stat_t); ok {
			data.HasOwner, data.UID, data.GID = true, raw.Uid, raw.Gid
			data.HasLinks, data.Links = true, uint64(raw.Nlink)
			data.HasAllocated, data.Allocated = true, raw.Blocks*512
			data.Atime = time.Unix(int64(raw.Atim.Sec), int64(raw.Atim.Nsec))
			data.Ctime = time.Unix(int64(raw.Ctim.Sec), int64(raw.Ctim.Nsec))
			if f.Kind == "char_device" || f.Kind == "block_device" {
				data.HasDevice, data.Major, data.Minor = true, unix.Major(uint64(raw.Rdev)), unix.Minor(uint64(raw.Rdev))
			}
		}
	}
	real := f.RealPath
	if real == "" {
		real = f.Path
	}
	if f.Src != nil {
		mounts := fileStatReadMounts(f)
		if point, fsType, ok := fileStatMountFor(mounts, real); ok {
			data.MountPoint, data.FSType = point, fsType
		}
	}
}

func fileStatFromStatx(stat *unix.Statx_t, f *fileFacts, data *fileStatData) {
	has := func(mask uint32) bool { return stat.Mask&mask == mask }
	if has(unix.STATX_UID | unix.STATX_GID) {
		data.HasOwner, data.UID, data.GID = true, stat.Uid, stat.Gid
	}
	if has(unix.STATX_NLINK) {
		data.HasLinks, data.Links = true, uint64(stat.Nlink)
	}
	if has(unix.STATX_BLOCKS) {
		data.HasAllocated, data.Allocated = true, int64(stat.Blocks)*512
	}
	if has(unix.STATX_ATIME) {
		data.Atime = time.Unix(stat.Atime.Sec, int64(stat.Atime.Nsec))
	}
	if has(unix.STATX_CTIME) {
		data.Ctime = time.Unix(stat.Ctime.Sec, int64(stat.Ctime.Nsec))
	}
	// 생성 시각은 파일 시스템이 주지 않으면 mask에 STATX_BTIME이 없다. 이때 Btime 필드는 0이라 읽지 않는다.
	if has(unix.STATX_BTIME) {
		data.Birth = time.Unix(stat.Btime.Sec, int64(stat.Btime.Nsec))
	}
	if f.Kind == "char_device" || f.Kind == "block_device" {
		data.HasDevice, data.Major, data.Minor = true, stat.Rdev_major, stat.Rdev_minor
	}
}

// fileStatReadMounts는 ProcRoot의 mountinfo만 읽는다. 응답하지 않는 파일 시스템을 건드리지 않는다.
func fileStatReadMounts(f *fileFacts) []diskMount {
	handle, err := f.Src.Open(filepath.Join(f.Src.ProcRoot, "self", "mountinfo"), unix.O_RDONLY, 0)
	if err != nil {
		return nil
	}
	defer handle.Close()
	text, err := io.ReadAll(io.LimitReader(handle, fileStatMountInfoLimit))
	if err != nil {
		return nil
	}
	return parseMountInfo(string(text))
}
