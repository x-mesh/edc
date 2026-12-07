//go:build darwin

package edc

import (
	"os/exec"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestFileAttrDarwinXattrFlagsAndACLOnARealFile(t *testing.T) {
	path := fileTestWrite(t, t.TempDir(), "a", []byte("x"))
	if err := unix.Setxattr(path, "user.edc_test", []byte("secret"), 0); err != nil {
		t.Skipf("the filesystem refuses xattrs: %v", err)
	}
	if out, err := exec.Command("/bin/chmod", "+a", "everyone allow read", path).CombinedOutput(); err != nil {
		t.Skipf("chmod +a failed: %v %s", err, out)
	}
	fileTestInspectors(t, fileAttrInspector)
	_, report := fileTestJSON(t, nil, path)
	result := fileTestOne(t, report)
	_, terminal := fileTestTerminal(t, nil, path)
	if result.Metrics["attr_acl_status"] != "decoded" || !strings.Contains(terminal, "everyone allow read") {
		t.Fatalf("acl: %+v\n%s", result.Metrics, terminal)
	}
	if !strings.Contains(terminal, "user.edc_test") || strings.Contains(terminal, "secret") {
		t.Fatalf("xattr:\n%s", terminal)
	}
	if _, ok := result.Metrics["attr_flags"].([]interface{}); !ok {
		t.Fatalf("macOS always reports flags: %+v", result.Metrics)
	}
}
