package edc

import (
	"io/fs"
	"path/filepath"
	"syscall"
)

func init() {
	fileOpenMode = "proc"
	fileOpenTargetID = fileOpenLinuxTargetID
	fileOpenIdent = fileOpenLinuxIdent
}

func fileOpenLinuxTargetID(info fs.FileInfo) (ino, dev uint64, ok bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return uint64(stat.Ino), uint64(stat.Dev), true
}

// fileOpenLinuxIdent는 fdinfo의 inode와, 그 fd의 mount id를 그 process의 mountinfo에서 찾은 장치 번호를 준다. fd를 stat하지
// 않으므로 응답하지 않는 NFS나 FUSE의 fd에서도 멈추지 않는다.
func fileOpenLinuxIdent(procRoot, pid, fd string) (ino, dev uint64, hasIno, ok bool) {
	info := codecFdInfo(filepath.Join(procRoot, pid, "fdinfo", fd))
	if !info.hasIno {
		return 0, 0, false, true
	}
	dev, ok = codecMountDevIn(procRoot, pid, info.mnt)
	return info.ino, dev, true, ok
}
