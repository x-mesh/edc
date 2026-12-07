package edc

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	fileAttrOrder = 110
	// fileAttrNameLimit은 보여 주는 xattr 이름의 상한이다. 나머지는 개수만 센다.
	fileAttrNameLimit = 64
	// fileAttrACLLimit은 보여 주는 ACL 항목의 상한이다.
	fileAttrACLLimit = 32
	// fileAttrValueLimit은 값을 읽어 해석하는 xattr(quarantine, SELinux 레이블)의 상한이다.
	fileAttrValueLimit = 1024

	fileACLNone       = "none"
	fileACLDecoded    = "decoded"
	fileACLNotDecoded = "not_decoded"
	fileACLNotRead    = "not_read"

	fileAttrQuarantineName = "com.apple.quarantine"
	fileAttrSELinuxName    = "security.selinux"
)

type fileXattr struct {
	Name string `json:"name"`
	Size int    `json:"size"`
	// Unreadable이면 값의 크기를 읽지 못했다(권한 부족 등). Size는 의미가 없다.
	Unreadable bool `json:"unreadable,omitempty"`
}

type fileQuarantine struct {
	FlagsHex string
	// Names는 이름을 아는 비트만 담는다. 나머지 비트는 FlagsHex에서 읽는다.
	Names []string
	Time  time.Time
	Agent string
}

// fileAttrData는 attr 검사기가 한 경로에서 읽은 값이다. Supported가 false면 이 운영체제는 읽을 수 있는 것이 없다.
type fileAttrData struct {
	Supported bool

	Xattrs     []fileXattr
	XattrExtra int
	// XattrError는 목록을 읽지 못한 이유다. ENOTSUP와 ENODATA는 "없음"이라 여기에 쓰지 않는다.
	XattrError string
	SELinux    string
	Quarantine *fileQuarantine
	// QuarantineRaw는 quarantine 속성이 있으나 해석하지 못했을 때의 표시다.
	QuarantineRaw bool

	// FlagsReported가 false면 파일 시스템이 immutable과 append 비트를 알려 주지 않았다.
	FlagsReported bool
	Flags         []string

	ACLState   string
	ACL        []string
	DefaultACL []string
	ACLMore    int
	ACLReason  string
}

// fileAttrRead는 테스트가 바꾸는 읽기 함수다.
var fileAttrRead = fileAttrCollect

var fileAttrInspector = fileInspector{
	Name:    "attr",
	Order:   fileAttrOrder,
	Applies: func(f *fileFacts) bool { return f.Info != nil },
	Inspect: func(ctx context.Context, f *fileFacts) fileOutput {
		data := fileAttrRead(ctx, f)
		if !data.Supported {
			return fileOutput{}
		}
		return fileAttrBuild(data)
	},
}

func init() { registerFileInspector(fileAttrInspector) }

// fileAttrSplitNames는 listxattr가 준 NUL로 끝나는 이름 목록을 limit개까지 나눈다.
func fileAttrSplitNames(buffer []byte, limit int) (names []string, extra int) {
	for len(buffer) > 0 {
		end := bytes.IndexByte(buffer, 0)
		if end < 0 {
			end = len(buffer)
		}
		name := string(buffer[:end])
		buffer = buffer[min(end+1, len(buffer)):]
		if name == "" {
			continue
		}
		if len(names) >= limit {
			extra++
			continue
		}
		names = append(names, name)
	}
	return names, extra
}

var filePosixACLTags = map[uint16]string{0x01: "user", 0x02: "user", 0x04: "group", 0x08: "group", 0x10: "mask", 0x20: "other"}

// fileParsePosixACL은 Linux의 system.posix_acl_* 값을 읽는다. 머리말(버전 2)과 8바이트 항목(tag, perm, id)의 모양이
// 맞지 않으면 ok가 false다. 항목은 fileAttrACLLimit개까지 줄로 만들고 나머지는 extra로 센다.
func fileParsePosixACL(data []byte) (lines []string, extra int, ok bool) {
	if len(data) < 4 || (len(data)-4)%8 != 0 || binary.LittleEndian.Uint32(data) != 2 {
		return nil, 0, false
	}
	for offset := 4; offset < len(data); offset += 8 {
		tag := binary.LittleEndian.Uint16(data[offset:])
		perm := binary.LittleEndian.Uint16(data[offset+2:])
		id := binary.LittleEndian.Uint32(data[offset+4:])
		name, known := filePosixACLTags[tag]
		if !known || perm > 7 {
			return nil, 0, false
		}
		if len(lines) >= fileAttrACLLimit {
			extra++
			continue
		}
		qualifier := ""
		if tag == 0x02 || tag == 0x08 {
			qualifier = strconv.FormatUint(uint64(id), 10)
		}
		lines = append(lines, fmt.Sprintf("%s:%s:%s", name, qualifier, filePermText(perm)))
	}
	return lines, extra, true
}

func filePermText(perm uint16) string {
	text := []byte("---")
	for index, letter := range []byte("rwx") {
		if perm&(4>>index) != 0 {
			text[index] = letter
		}
	}
	return string(text)
}

var fileQuarantineBits = []struct {
	bit  uint32
	name string
}{{0x1, "download"}, {0x2, "sandbox"}, {0x4, "hard"}, {0x40, "user_approved"}}

// fileDecodeQuarantine은 "flags;time;agent;uuid" 모양의 com.apple.quarantine 값을 읽는다. flags와 time은 16진수다.
func fileDecodeQuarantine(value string) (fileQuarantine, bool) {
	fields := strings.Split(value, ";")
	if len(fields) < 3 || len(fields[0]) == 0 || len(fields[0]) > 4 {
		return fileQuarantine{}, false
	}
	flags, err := strconv.ParseUint(fields[0], 16, 32)
	if err != nil {
		return fileQuarantine{}, false
	}
	seconds, err := strconv.ParseUint(fields[1], 16, 40)
	if err != nil {
		return fileQuarantine{}, false
	}
	quarantine := fileQuarantine{FlagsHex: fields[0], Time: time.Unix(int64(seconds), 0), Agent: fields[2]}
	for _, known := range fileQuarantineBits {
		if uint32(flags)&known.bit != 0 {
			quarantine.Names = append(quarantine.Names, known.name)
		}
	}
	return quarantine, true
}

var fileLsACLLine = regexp.MustCompile(`^ [0-9]+: `)

// fileParseLsACL은 "ls -led"의 첫 줄(파일 줄)을 건너뛰고 " N: " 으로 시작하는 줄을 ACL 항목으로 읽는다.
// 파일 이름에 " 0: "가 들어 있어도 첫 줄에 있으므로 항목이 되지 않는다.
func fileParseLsACL(output string) (entries []string, extra int) {
	lines := strings.Split(output, "\n")
	if len(lines) > 0 {
		lines = lines[1:]
	}
	for _, line := range lines {
		if !fileLsACLLine.MatchString(line) {
			continue
		}
		if len(entries) >= fileAttrACLLimit {
			extra++
			continue
		}
		entries = append(entries, strings.TrimSpace(line))
	}
	return entries, extra
}

// fileAttrFill은 xattr 이름 전체에서 표시할 목록(fileAttrNameLimit개)과 특별히 읽는 속성(quarantine, SELinux)을 만든다.
// 특별한 속성은 목록 상한과 상관없이 찾아야 하므로 이름 전체를 훑는다. size와 value는 속성 하나를 읽는 함수다.
func fileAttrFill(data *fileAttrData, names []string, size func(string) (int, error), value func(string) ([]byte, error)) {
	for index, name := range names {
		if index < fileAttrNameLimit {
			attribute := fileXattr{Name: name}
			if valueSize, err := size(name); err != nil {
				attribute.Unreadable = true
			} else {
				attribute.Size = valueSize
			}
			data.Xattrs = append(data.Xattrs, attribute)
		} else {
			data.XattrExtra++
		}
		switch name {
		case fileAttrQuarantineName:
			raw, err := value(name)
			if quarantine, ok := fileDecodeQuarantine(string(raw)); err == nil && ok {
				data.Quarantine = &quarantine
			} else {
				data.QuarantineRaw = true
			}
		case fileAttrSELinuxName:
			if raw, err := value(name); err == nil {
				data.SELinux = strings.TrimRight(string(raw), "\x00")
			}
		}
	}
}

func fileAttrBuild(data fileAttrData) fileOutput {
	metrics := map[string]any{}
	var warnings []string
	var lines []fileLine
	add := func(label, value string) {
		lines = append(lines, fileLine{Label: T("file.attr.label." + label), Value: value})
	}

	xattrs := data.Xattrs
	if xattrs == nil {
		xattrs = []fileXattr{}
	}
	metrics["attr_xattrs"] = xattrs
	switch {
	case data.XattrError != "":
		add("xattr", T("file.attr.xattr_error", data.XattrError))
	case len(data.Xattrs) == 0:
		add("xattr", T("file.attr.none"))
	}
	for _, attribute := range data.Xattrs {
		if attribute.Unreadable {
			add("xattr", T("file.attr.xattr_unreadable", attribute.Name))
			continue
		}
		add("xattr", T("file.attr.xattr", attribute.Name, attribute.Size))
	}
	if data.XattrExtra > 0 {
		metrics["attr_xattrs_more"] = data.XattrExtra
		add("xattr", T("file.attr.more", data.XattrExtra))
	}
	if data.SELinux != "" {
		metrics["attr_selinux"] = data.SELinux
		add("selinux", data.SELinux)
	}

	switch {
	case data.Quarantine != nil:
		quarantine := data.Quarantine
		names := quarantine.Names
		if names == nil {
			names = []string{}
		}
		metrics["attr_quarantine"] = map[string]any{
			"flags": quarantine.FlagsHex, "flag_names": names,
			"time": quarantine.Time.UTC().Format(time.RFC3339), "agent": quarantine.Agent,
		}
		detail := T("file.attr.quarantine.detail", quarantine.FlagsHex, strings.Join(names, ", "), quarantine.Time.Local().Format("2006-01-02 15:04:05 -0700"), quarantine.Agent)
		add("quarantine", detail)
		warnings = append(warnings, T("file.attr.warning.quarantine", detail))
	case data.QuarantineRaw:
		metrics["attr_quarantine"] = map[string]any{}
		add("quarantine", T("file.attr.quarantine.raw"))
		warnings = append(warnings, T("file.attr.warning.quarantine", T("file.attr.quarantine.raw")))
	}

	if data.FlagsReported {
		flags := data.Flags
		if flags == nil {
			flags = []string{}
		}
		metrics["attr_flags"] = flags
		if len(flags) == 0 {
			add("flags", T("file.attr.none"))
		}
		for _, flag := range flags {
			add("flags", T("file.attr.flag."+flag))
		}
	} else {
		add("flags", T("file.attr.flags_unreported"))
	}

	if data.ACLState != "" {
		metrics["attr_acl_status"] = data.ACLState
	}
	switch data.ACLState {
	case fileACLDecoded:
		acl := append([]string{}, data.ACL...)
		for _, entry := range data.DefaultACL {
			acl = append(acl, "default:"+entry)
		}
		metrics["attr_acl"] = acl
		for _, entry := range acl {
			add("acl", entry)
		}
		if data.ACLMore > 0 {
			metrics["attr_acl_more"] = data.ACLMore
			add("acl", T("file.attr.more", data.ACLMore))
		}
	case fileACLNotDecoded:
		add("acl", T("file.attr.acl_not_decoded"))
	case fileACLNotRead:
		add("acl", T("file.attr.acl_not_read", data.ACLReason))
	case fileACLNone:
		add("acl", T("file.attr.none"))
	}
	return fileOutput{Metrics: metrics, Sections: []fileSection{{Title: T("file.attr.title"), Lines: lines}}, Warnings: warnings}
}
