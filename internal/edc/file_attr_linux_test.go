//go:build linux

package edc

import (
	"os"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// fileAttrTestAppendFlag는 linux/fs.h의 FS_APPEND_FL이다. x/sys가 이 이름을 내보내지 않는다.
const fileAttrTestAppendFlag = 0x20

func fileAttrLinuxRun(t *testing.T, path string) (Result, string) {
	t.Helper()
	fileTestInspectors(t, fileAttrInspector)
	_, report := fileTestJSON(t, nil, path)
	_, terminal := fileTestTerminal(t, nil, path)
	return fileTestOne(t, report), terminal
}

func TestFileAttrLinuxUserXattrShowsNameAndSizeNotValue(t *testing.T) {
	path := fileTestWrite(t, t.TempDir(), "a", []byte("x"))
	if err := unix.Setxattr(path, "user.edc_test", []byte("secret"), 0); err != nil {
		t.Skipf("the filesystem refuses xattrs: %v", err)
	}
	result, terminal := fileAttrLinuxRun(t, path)
	listed, _ := result.Metrics["attr_xattrs"].([]interface{})
	var found bool
	for _, item := range listed {
		entry := item.(map[string]interface{})
		if entry["name"] == "user.edc_test" && entry["size"] == float64(6) {
			found = true
		}
	}
	if !found || strings.Contains(terminal, "secret") {
		t.Fatalf("xattrs %v\n%s", listed, terminal)
	}
}

func TestFileAttrLinuxACLIsDecodedFromTheRealXattr(t *testing.T) {
	path := fileTestWrite(t, t.TempDir(), "a", []byte("x"))
	acl := fileAttrTestACL(2,
		[3]uint32{0x01, 6, fileAttrTestNoID}, [3]uint32{0x02, 4, 4242},
		[3]uint32{0x04, 4, fileAttrTestNoID}, [3]uint32{0x10, 4, fileAttrTestNoID}, [3]uint32{0x20, 0, fileAttrTestNoID})
	if err := unix.Setxattr(path, "system.posix_acl_access", acl, 0); err != nil {
		t.Skipf("the filesystem refuses ACLs: %v", err)
	}
	result, _ := fileAttrLinuxRun(t, path)
	lines, _ := result.Metrics["attr_acl"].([]interface{})
	if result.Metrics["attr_acl_status"] != "decoded" || len(lines) != 5 || lines[1] != "user:4242:r--" {
		t.Fatalf("metrics: %+v", result.Metrics)
	}
}

func TestFileAttrLinuxBrokenACLIsNotDecodedWithoutAPanic(t *testing.T) {
	path := fileTestWrite(t, t.TempDir(), "a", []byte("x"))
	if err := unix.Setxattr(path, "system.posix_acl_access", []byte{9, 9, 9}, 0); err != nil {
		t.Skipf("the kernel refuses a malformed ACL: %v", err)
	}
	result, _ := fileAttrLinuxRun(t, path)
	if result.Metrics["attr_acl_status"] != "not_decoded" {
		t.Fatalf("metrics: %+v", result.Metrics)
	}
}

func TestFileAttrLinuxPlainFileHasNoACL(t *testing.T) {
	path := fileTestWrite(t, t.TempDir(), "a", []byte("x"))
	result, _ := fileAttrLinuxRun(t, path)
	if result.Metrics["attr_acl_status"] != "none" || result.Status != StatusPass {
		t.Fatalf("status %s metrics %+v", result.Status, result.Metrics)
	}
}

func TestFileAttrLinuxAppendOnlyFlagIsReadBack(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("setting the append-only flag needs root")
	}
	path := fileTestWrite(t, t.TempDir(), "a", []byte("x"))
	handle, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	flags, err := unix.IoctlGetInt(int(handle.Fd()), unix.FS_IOC_GETFLAGS)
	if err != nil {
		t.Skipf("the filesystem has no inode flags: %v", err)
	}
	if err := unix.IoctlSetPointerInt(int(handle.Fd()), unix.FS_IOC_SETFLAGS, flags|fileAttrTestAppendFlag); err != nil {
		t.Skipf("the filesystem refuses the append-only flag: %v", err)
	}
	// 플래그가 남아 있으면 TempDir 정리가 파일을 지우지 못한다. 정리는 나중에 등록한 것이 먼저 돈다.
	t.Cleanup(func() {
		defer handle.Close()
		if err := unix.IoctlSetPointerInt(int(handle.Fd()), unix.FS_IOC_SETFLAGS, flags&^fileAttrTestAppendFlag); err != nil {
			t.Errorf("clear the flag: %v", err)
		}
	})
	result, terminal := fileAttrLinuxRun(t, path)
	listed, _ := result.Metrics["attr_flags"].([]interface{})
	if len(listed) != 1 || listed[0] != "append" || result.Status != StatusPass || !strings.Contains(terminal, "append-only") {
		t.Fatalf("status %s flags %v\n%s", result.Status, listed, terminal)
	}
}
