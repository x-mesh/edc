//go:build darwin

package edc

import (
	"time"

	"golang.org/x/sys/unix"
)

func fileStatPlatform(f *fileFacts, data *fileStatData) {
	var stat unix.Stat_t
	if err := unix.Lstat(f.Path, &stat); err == nil {
		data.HasOwner, data.UID, data.GID = true, stat.Uid, stat.Gid
		data.HasLinks, data.Links = true, uint64(stat.Nlink)
		data.HasAllocated, data.Allocated = true, stat.Blocks*512
		data.Atime = time.Unix(stat.Atim.Unix())
		data.Ctime = time.Unix(stat.Ctim.Unix())
		if stat.Btim.Sec != 0 || stat.Btim.Nsec != 0 {
			data.Birth = time.Unix(stat.Btim.Unix())
		}
		if f.Kind == "char_device" || f.Kind == "block_device" {
			data.HasDevice, data.Major, data.Minor = true, unix.Major(uint64(stat.Rdev)), unix.Minor(uint64(stat.Rdev))
		}
	}
	real := f.RealPath
	if real == "" {
		real = f.Path
	}
	var fsStat unix.Statfs_t
	if err := unix.Statfs(real, &fsStat); err == nil {
		data.MountPoint = unix.ByteSliceToString(fsStat.Mntonname[:])
		data.FSType = unix.ByteSliceToString(fsStat.Fstypename[:])
	}
}
