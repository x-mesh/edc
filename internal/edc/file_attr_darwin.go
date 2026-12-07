//go:build darwin

package edc

import (
	"context"
	"errors"
	"time"

	"golang.org/x/sys/unix"
)

// fileAttrLsTimeout은 ls 호출에 주는 시간이다.
const fileAttrLsTimeout = 3 * time.Second

func fileAttrCollect(ctx context.Context, f *fileFacts) fileAttrData {
	data := fileAttrData{Supported: true, FlagsReported: true}
	fileAttrCollectXattrs(f.Path, &data)
	var stat unix.Stat_t
	if err := unix.Lstat(f.Path, &stat); err == nil {
		for _, flag := range []struct {
			bit  uint32
			name string
		}{{unix.UF_IMMUTABLE, "uchg"}, {unix.SF_IMMUTABLE, "schg"}, {unix.UF_APPEND, "uappnd"}, {unix.SF_APPEND, "sappnd"}} {
			if stat.Flags&flag.bit != 0 {
				data.Flags = append(data.Flags, flag.name)
			}
		}
	} else {
		data.FlagsReported = false
	}
	fileAttrDarwinACL(ctx, f, &data)
	return data
}

// fileAttrDarwinACL은 ls -le의 출력으로 ACL을 읽는다. -q는 이름의 줄바꿈 같은 제어 문자를 ?로 바꿔
// 파일 이름이 ACL 줄을 흉내 내지 못하게 한다. 실패하면 "ACL 없음"이 아니라 "읽지 못함"이다.
func fileAttrDarwinACL(ctx context.Context, f *fileFacts, data *fileAttrData) {
	ctx, cancel := context.WithTimeout(ctx, fileAttrLsTimeout)
	defer cancel()
	output, _, err := runDarwinCheckTool(ctx, "/bin/ls", "-leqd", "--", f.Path)
	if err != nil {
		reason := err.Error()
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			reason = "timed out"
		}
		data.ACLState, data.ACLReason = fileACLNotRead, reason
		return
	}
	entries, extra := fileParseLsACL(output)
	data.ACLState = fileACLNone
	if len(entries) > 0 {
		data.ACLState, data.ACL, data.ACLMore = fileACLDecoded, entries, extra
	}
}
