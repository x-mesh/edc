//go:build linux || darwin

package edc

import (
	"errors"
	"strings"

	"golang.org/x/sys/unix"
)

// fileAttrListLimit은 xattr 이름 목록을 읽는 버퍼의 상한이다. Linux의 목록 상한은 64 KiB다.
const fileAttrListLimit = 1 << 20

var errFileAttrTooLong = errors.New("value is longer than the read limit")

// fileAttrAbsent는 파일 시스템이 xattr를 지원하지 않거나 그 속성이 없을 때다. 오류가 아니라 "없음"이다.
func fileAttrAbsent(err error) bool {
	return errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.ENODATA) || errors.Is(err, unix.EOPNOTSUPP)
}

// fileAttrXattrValue는 속성 값을 limit 바이트까지 읽는다. 크기를 먼저 물어 limit을 넘으면 읽지 않는다.
func fileAttrXattrValue(path, name string, limit int) ([]byte, error) {
	size, err := unix.Lgetxattr(path, name, nil)
	if err != nil {
		return nil, err
	}
	if size > limit {
		return nil, errFileAttrTooLong
	}
	buffer := make([]byte, size)
	size, err = unix.Lgetxattr(path, name, buffer)
	if err != nil {
		return nil, err
	}
	return buffer[:size], nil
}

// fileAttrCollectXattrs는 xattr 이름과 값의 크기를 읽는다. 값은 읽지 않고, quarantine과 SELinux 레이블만 예외다.
func fileAttrCollectXattrs(path string, data *fileAttrData) {
	size, err := unix.Llistxattr(path, nil)
	if err == nil && size > fileAttrListLimit {
		err = errFileAttrTooLong
	}
	var list []byte
	for attempt := 0; err == nil && size > 0 && attempt < 2; attempt++ {
		list = make([]byte, size)
		size, err = unix.Llistxattr(path, list)
		if errors.Is(err, unix.ERANGE) {
			// 읽는 사이 목록이 늘었다. 크기를 다시 묻고 한 번만 더 시도한다.
			size, err = unix.Llistxattr(path, nil)
			continue
		}
		break
	}
	if err != nil {
		if !fileAttrAbsent(err) {
			data.XattrError = err.Error()
		}
		return
	}
	names, extra := fileAttrSplitNames(list[:min(size, len(list))], fileAttrNameLimit)
	data.XattrExtra = extra
	for _, name := range names {
		attribute := fileXattr{Name: name}
		if valueSize, err := unix.Lgetxattr(path, name, nil); err != nil {
			attribute.Unreadable = true
		} else {
			attribute.Size = valueSize
		}
		data.Xattrs = append(data.Xattrs, attribute)
		switch name {
		case fileAttrQuarantineName:
			value, err := fileAttrXattrValue(path, name, fileAttrValueLimit)
			if quarantine, ok := fileDecodeQuarantine(string(value)); err == nil && ok {
				data.Quarantine = &quarantine
			} else {
				data.QuarantineRaw = true
			}
		case fileAttrSELinuxName:
			if value, err := fileAttrXattrValue(path, name, fileAttrValueLimit); err == nil {
				data.SELinux = strings.TrimRight(string(value), "\x00")
			}
		}
	}
}
