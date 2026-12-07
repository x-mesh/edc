package edc

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fileOpenLinuxHolder(t *testing.T, path string, deleted bool) map[string]interface{} {
	t.Helper()
	fileOpenTestMode(t, "proc")
	fileOpenTargetID, fileOpenIdent = fileOpenLinuxTargetID, fileOpenLinuxIdent
	_, report := fileTestJSON(t, nil, path)
	for _, holder := range fileOpenTestHolders(t, fileTestOne(t, report)) {
		if holder["pid"] == float64(os.Getpid()) && holder["deleted"] == deleted {
			return holder
		}
	}
	return nil
}

func TestFileOpenLinuxFindsThisProcess(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := fileTestWrite(t, dir, "held.txt", []byte("held"))
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if holder := fileOpenLinuxHolder(t, path, false); holder == nil || holder["fds"].(float64) < 1 {
		t.Fatalf("the test process is not listed as a holder of %s", path)
	}
}

func TestFileOpenLinuxFindsTheDeletedFile(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := fileTestWrite(t, dir, "held.txt", []byte("held"))
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	holder := fileOpenLinuxHolder(t, path, true)
	if holder == nil || holder["bytes"] != float64(4) {
		t.Fatalf("holder %+v", holder)
	}
	_, output := fileTestTerminal(t, nil, path)
	if !strings.Contains(output, "deleted, but still open by") {
		t.Fatalf("terminal output:\n%s", output)
	}
}

func TestFileOpenLinuxFindsAHardLinkOpenedUnderAnotherName(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := fileTestWrite(t, dir, "one.txt", []byte("held"))
	other := filepath.Join(dir, "two.txt")
	if err := os.Link(path, other); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(other)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if fileOpenLinuxHolder(t, path, false) == nil {
		t.Fatal("the fd opened through the other hard link was not found by inode and device")
	}
}
