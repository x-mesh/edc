//go:build linux

package edc

import (
	"context"
	"errors"
	"strings"

	"golang.org/x/sys/unix"
)

const (
	fileAttrPosixACLAccess  = "system.posix_acl_access"
	fileAttrPosixACLDefault = "system.posix_acl_default"
	fileAttrNFS4ACL         = "system.nfs4_acl"
	// fileAttrACLValueLimit은 ACL 값의 읽기 상한이다. 4 + 8 x 32 바이트를 넉넉히 넘는다.
	fileAttrACLValueLimit = 4096
)

func fileAttrCollect(_ context.Context, f *fileFacts) fileAttrData {
	data := fileAttrData{Supported: true, ACLState: fileACLNone}
	fileAttrCollectXattrs(f.Path, &data)
	fileAttrLinuxACL(f, &data)
	fileAttrLinuxFlags(f, &data)
	return data
}

// fileAttrLinuxFlags는 T03과 같은 statx 호출의 Attributes를 읽는다. 파일 시스템이 mask에 올리지 않은 비트는 값을 믿을 수 없다.
func fileAttrLinuxFlags(f *fileFacts, data *fileAttrData) {
	stat, err := fileStatx(f.Path)
	if err != nil {
		return
	}
	known := stat.Attributes_mask & (unix.STATX_ATTR_IMMUTABLE | unix.STATX_ATTR_APPEND)
	if known == 0 {
		return
	}
	data.FlagsReported = true
	if known&stat.Attributes&unix.STATX_ATTR_IMMUTABLE != 0 {
		data.Flags = append(data.Flags, "immutable")
	}
	if known&stat.Attributes&unix.STATX_ATTR_APPEND != 0 {
		data.Flags = append(data.Flags, "append")
	}
}

// fileAttrLinuxACL은 POSIX ACL을 풀고, 풀 수 없는 ACL은 "있으나 풀지 못함"으로 알린다.
func fileAttrLinuxACL(f *fileFacts, data *fileAttrData) {
	names := []string{fileAttrPosixACLAccess}
	if f.Kind == "directory" {
		names = append(names, fileAttrPosixACLDefault)
	}
	for _, name := range names {
		value, err := fileAttrXattrValue(f.Path, name, fileAttrACLValueLimit)
		if err != nil {
			switch {
			case fileAttrAbsent(err):
			case errors.Is(err, errFileAttrTooLong):
				data.ACLState = fileACLNotDecoded
			default:
				data.ACLState, data.ACLReason = fileACLNotRead, err.Error()
				return
			}
			continue
		}
		lines, extra, ok := fileParsePosixACL(value)
		if !ok {
			data.ACLState = fileACLNotDecoded
			continue
		}
		if len(lines) == 0 {
			continue
		}
		if name == fileAttrPosixACLAccess {
			data.ACL = lines
		} else {
			data.DefaultACL = lines
		}
		data.ACLMore += extra
		if data.ACLState == fileACLNone {
			data.ACLState = fileACLDecoded
		}
	}
	for _, attribute := range data.Xattrs {
		if strings.HasPrefix(attribute.Name, fileAttrNFS4ACL) && data.ACLState == fileACLNone {
			data.ACLState = fileACLNotDecoded
		}
	}
}
