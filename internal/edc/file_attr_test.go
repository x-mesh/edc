package edc

import (
	"context"
	"encoding/binary"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// fileAttrTestACL은 POSIX ACL xattr의 이진 형식을 만든다. 항목은 {tag, perm, id}다.
func fileAttrTestACL(version uint32, entries ...[3]uint32) []byte {
	data := binary.LittleEndian.AppendUint32(nil, version)
	for _, entry := range entries {
		data = binary.LittleEndian.AppendUint16(data, uint16(entry[0]))
		data = binary.LittleEndian.AppendUint16(data, uint16(entry[1]))
		data = binary.LittleEndian.AppendUint32(data, entry[2])
	}
	return data
}

const fileAttrTestNoID = 0xFFFFFFFF

func TestFileAttrACLParserDecodesEntries(t *testing.T) {
	data := fileAttrTestACL(2,
		[3]uint32{0x01, 6, fileAttrTestNoID},
		[3]uint32{0x02, 6, 1000},
		[3]uint32{0x04, 4, fileAttrTestNoID},
		[3]uint32{0x08, 5, 100},
		[3]uint32{0x10, 7, fileAttrTestNoID},
		[3]uint32{0x20, 0, fileAttrTestNoID},
	)
	lines, extra, ok := fileParsePosixACL(data)
	want := []string{"user::rw-", "user:1000:rw-", "group::r--", "group:100:r-x", "mask::rwx", "other::---"}
	if !ok || extra != 0 || !reflect.DeepEqual(lines, want) {
		t.Fatalf("lines %q extra %d ok %v", lines, extra, ok)
	}
}

func TestFileAttrACLParserRefusesWhatItCannotRead(t *testing.T) {
	valid := fileAttrTestACL(2, [3]uint32{0x01, 6, fileAttrTestNoID}, [3]uint32{0x20, 4, fileAttrTestNoID})
	cases := map[string][]byte{
		"nil":             nil,
		"short header":    {2, 0, 0},
		"truncated":       valid[:len(valid)-3],
		"one extra byte":  append(append([]byte(nil), valid...), 0),
		"wrong version":   fileAttrTestACL(1, [3]uint32{0x01, 6, fileAttrTestNoID}),
		"unknown tag":     fileAttrTestACL(2, [3]uint32{0x40, 6, fileAttrTestNoID}),
		"permission over": fileAttrTestACL(2, [3]uint32{0x01, 9, fileAttrTestNoID}),
	}
	for name, data := range cases {
		if lines, _, ok := fileParsePosixACL(data); ok || lines != nil {
			t.Errorf("%s: lines %q ok %v", name, lines, ok)
		}
	}
	if lines, extra, ok := fileParsePosixACL(fileAttrTestACL(2)); !ok || len(lines) != 0 || extra != 0 {
		t.Errorf("a header with no entries is an empty ACL: %q %d %v", lines, extra, ok)
	}
}

func TestFileAttrACLParserCapsTheEntries(t *testing.T) {
	var entries [][3]uint32
	for index := 0; index < 33; index++ {
		entries = append(entries, [3]uint32{0x02, 4, uint32(1000 + index)})
	}
	lines, extra, ok := fileParsePosixACL(fileAttrTestACL(2, entries...))
	if !ok || len(lines) != 32 || extra != 1 || lines[31] != "user:1031:r--" {
		t.Fatalf("%d lines, extra %d, ok %v", len(lines), extra, ok)
	}
}

func TestFileAttrQuarantineDecoder(t *testing.T) {
	got, ok := fileDecodeQuarantine("0083;6a040055;Chrome;DB5E6C8C-179A-4148-908F-EEEC4E46314F")
	if !ok || got.FlagsHex != "0083" || got.Agent != "Chrome" || got.Time.Unix() != 0x6a040055 {
		t.Fatalf("decoded: %+v ok %v", got, ok)
	}
	if !reflect.DeepEqual(got.Names, []string{"download", "sandbox"}) {
		t.Errorf("names: %v", got.Names)
	}
	if got, ok := fileDecodeQuarantine("0044;6a040055;Chrome;UUID"); !ok || len(got.Names) != 0 || got.FlagsHex != "0044" {
		t.Errorf("bits without a documented name keep only the hex flags: %+v %v", got, ok)
	}
	if got, ok := fileDecodeQuarantine("0001;5f000000;;"); !ok || got.Agent != "" {
		t.Errorf("an empty agent is valid: %+v %v", got, ok)
	}
	for _, bad := range []string{"", "0083", "0083;6a040055", "zz;6a040055;Chrome", "0083;nothex;Chrome", "0083;;Chrome", "123456789;6a040055;Chrome", strings.Repeat(";", 5)} {
		if _, ok := fileDecodeQuarantine(bad); ok {
			t.Errorf("%q must not decode", bad)
		}
	}
}

func TestFileAttrLsParser(t *testing.T) {
	none := "-rw-r--r--  1 user  staff  0 Dec  7 12:00 file\n"
	if entries, extra := fileParseLsACL(none); len(entries) != 0 || extra != 0 {
		t.Errorf("no ACL: %q", entries)
	}
	two := "-rw-r--r--+ 1 user  staff  0 Dec  7 12:00 file\n 0: user:alice allow read,write\n 1: group:staff deny delete\n"
	entries, extra := fileParseLsACL(two)
	if want := []string{"0: user:alice allow read,write", "1: group:staff deny delete"}; !reflect.DeepEqual(entries, want) || extra != 0 {
		t.Errorf("two entries: %q %d", entries, extra)
	}
	named := "-rw-r--r--  1 user  staff  0 Dec  7 12:00 file 0: user:root allow all\n"
	if entries, _ := fileParseLsACL(named); len(entries) != 0 {
		t.Errorf("a file name that looks like an entry is not one: %q", entries)
	}
	var many strings.Builder
	many.WriteString("-rw-r--r--+ 1 u g 0 Dec 7 12:00 f\n")
	for index := 0; index < 40; index++ {
		fmt.Fprintf(&many, " %d: user:u%d allow read\n", index, index)
	}
	if entries, extra := fileParseLsACL(many.String()); len(entries) != 32 || extra != 8 {
		t.Errorf("cap: %d entries, extra %d", len(entries), extra)
	}
}

func TestFileAttrSplitNamesCapsAtSixtyFour(t *testing.T) {
	var buffer []byte
	for index := 0; index < 70; index++ {
		buffer = append(buffer, fmt.Sprintf("user.n%02d", index)...)
		buffer = append(buffer, 0)
	}
	names, extra := fileAttrSplitNames(buffer, 64)
	if len(names) != 64 || extra != 6 || names[0] != "user.n00" || names[63] != "user.n63" {
		t.Fatalf("%d names, extra %d", len(names), extra)
	}
	if names, extra := fileAttrSplitNames([]byte("a\x00b"), 64); !reflect.DeepEqual(names, []string{"a", "b"}) || extra != 0 {
		t.Errorf("an unterminated last name still counts: %q", names)
	}
	if names, _ := fileAttrSplitNames(nil, 64); len(names) != 0 {
		t.Errorf("empty list: %q", names)
	}
}

func fileAttrTestRun(t *testing.T, data fileAttrData) (Result, string, int) {
	t.Helper()
	saved := fileAttrRead
	fileAttrRead = func(context.Context, *fileFacts) fileAttrData { return data }
	t.Cleanup(func() { fileAttrRead = saved })
	fileTestInspectors(t, fileAttrInspector)
	path := fileTestWrite(t, t.TempDir(), "a", []byte("x"))
	code, report := fileTestJSON(t, nil, path)
	_, terminal := fileTestTerminal(t, nil, path)
	return fileTestOne(t, report), terminal, code
}

func TestFileAttrQuarantineMakesTheResultWarn(t *testing.T) {
	quarantine, _ := fileDecodeQuarantine("0083;6a040055;Chrome\x1b[31m;UUID")
	result, terminal, _ := fileAttrTestRun(t, fileAttrData{Supported: true, Xattrs: []fileXattr{{Name: "com.apple.quarantine", Size: 57}}, Quarantine: &quarantine})
	if result.Status != StatusWarn || len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], "quarantine") {
		t.Fatalf("status %s warnings %q", result.Status, result.Warnings)
	}
	metric, ok := result.Metrics["attr_quarantine"].(map[string]interface{})
	if !ok || metric["flags"] != "0083" || !strings.HasPrefix(metric["agent"].(string), "Chrome") {
		t.Fatalf("quarantine metric: %#v", result.Metrics["attr_quarantine"])
	}
	if strings.Contains(terminal, "\x1b") || !strings.Contains(terminal, "Chrome") {
		t.Fatalf("terminal:\n%q", terminal)
	}
}

func TestFileAttrXattrNamesShowSizesAndNeverValues(t *testing.T) {
	result, terminal, _ := fileAttrTestRun(t, fileAttrData{Supported: true,
		Xattrs:     []fileXattr{{Name: "user.note", Size: 5}, {Name: "user.evil\x1b[2J", Size: 1}, {Name: "security.capability", Unreadable: true}},
		XattrExtra: 3, SELinux: "system_u:object_r:etc_t:s0"})
	listed, _ := result.Metrics["attr_xattrs"].([]interface{})
	if len(listed) != 3 || result.Metrics["attr_xattrs_more"] != float64(3) {
		t.Fatalf("metrics: %+v", result.Metrics)
	}
	for _, want := range []string{"user.note", "5 bytes", "system_u:object_r:etc_t:s0", "3 more"} {
		if !strings.Contains(terminal, want) {
			t.Errorf("terminal lacks %q:\n%s", want, terminal)
		}
	}
	if strings.Contains(terminal, "\x1b") {
		t.Errorf("escape in terminal: %q", terminal)
	}
	if result.Status != StatusPass {
		t.Errorf("xattrs alone are not a warning: %v", result.Warnings)
	}
}

func TestFileAttrImmutableFlagIsShownAndIsNotAWarning(t *testing.T) {
	result, terminal, _ := fileAttrTestRun(t, fileAttrData{Supported: true, FlagsReported: true, Flags: []string{"immutable", "append"}})
	flags, _ := result.Metrics["attr_flags"].([]interface{})
	if result.Status != StatusPass || len(flags) != 2 || !strings.Contains(terminal, "immutable") || !strings.Contains(terminal, "append-only") {
		t.Fatalf("status %s flags %v\n%s", result.Status, flags, terminal)
	}
}

func TestFileAttrFlagsNotReportedByTheFilesystem(t *testing.T) {
	result, terminal, _ := fileAttrTestRun(t, fileAttrData{Supported: true})
	if _, ok := result.Metrics["attr_flags"]; ok {
		t.Errorf("flags must be absent when the filesystem does not report them: %+v", result.Metrics)
	}
	if !strings.Contains(terminal, "not reported by this filesystem") {
		t.Errorf("terminal:\n%s", terminal)
	}
}

func TestFileAttrACLStates(t *testing.T) {
	cases := []struct {
		name   string
		data   fileAttrData
		status string
		text   string
	}{
		{"decoded", fileAttrData{Supported: true, ACLState: fileACLDecoded, ACL: []string{"user::rw-", "user:1000:r--"}, DefaultACL: []string{"user::rwx"}}, "decoded", "default:user::rwx"},
		{"not decoded", fileAttrData{Supported: true, ACLState: fileACLNotDecoded}, "not_decoded", "ACL present, not decoded"},
		{"not read", fileAttrData{Supported: true, ACLState: fileACLNotRead, ACLReason: "timed out"}, "not_read", "ACL not read: timed out"},
		{"none", fileAttrData{Supported: true, ACLState: fileACLNone}, "none", "none"},
	}
	for _, item := range cases {
		result, terminal, _ := fileAttrTestRun(t, item.data)
		if result.Metrics["attr_acl_status"] != item.status || !strings.Contains(terminal, item.text) {
			t.Errorf("%s: status %v\n%s", item.name, result.Metrics["attr_acl_status"], terminal)
		}
		if item.name == "decoded" {
			acl, _ := result.Metrics["attr_acl"].([]interface{})
			if len(acl) != 3 || acl[2] != "default:user::rwx" {
				t.Errorf("acl metric: %#v", acl)
			}
		}
	}
}

func TestFileAttrUnsupportedSystemAddsNothing(t *testing.T) {
	result, _, _ := fileAttrTestRun(t, fileAttrData{})
	for key := range result.Metrics {
		if strings.HasPrefix(key, "attr_") {
			t.Errorf("unexpected %s", key)
		}
	}
}

func TestFileAttrSpecialAttributesAreFoundPastTheNameLimit(t *testing.T) {
	var names []string
	for index := 0; index < 70; index++ {
		names = append(names, fmt.Sprintf("user.n%02d", index))
	}
	names = append(names, fileAttrQuarantineName, fileAttrSELinuxName)
	values := map[string]string{
		fileAttrQuarantineName: "0083;6a040055;Chrome;UUID",
		fileAttrSELinuxName:    "system_u:object_r:etc_t:s0\x00",
	}
	var data fileAttrData
	fileAttrFill(&data, names,
		func(string) (int, error) { return 3, nil },
		func(name string) ([]byte, error) { return []byte(values[name]), nil })
	if len(data.Xattrs) != fileAttrNameLimit || data.XattrExtra != 72-fileAttrNameLimit {
		t.Fatalf("%d names shown, extra %d", len(data.Xattrs), data.XattrExtra)
	}
	if data.Quarantine == nil || data.Quarantine.Agent != "Chrome" || data.SELinux != "system_u:object_r:etc_t:s0" {
		t.Fatalf("quarantine %+v selinux %q", data.Quarantine, data.SELinux)
	}
}
