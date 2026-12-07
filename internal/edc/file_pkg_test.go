package edc

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// filePkgTestRoot는 가짜 호스트 root를 만들고 filePkgRoot를 그리로 돌린다. 경로 해석 결과와 맞추려고 symlink를 푼 경로를 쓴다.
func filePkgTestRoot(t *testing.T) string {
	t.Helper()
	fileTestEnglish(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	saved := filePkgRoot
	filePkgRoot = root
	t.Cleanup(func() { filePkgRoot = saved })
	return root
}

func filePkgTestWrite(t *testing.T, root, path, content string) string {
	t.Helper()
	full := filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return full
}

// filePkgTestDpkg는 dpkg 기록을 만든다. md5sums가 빈 문자열이면 파일을 만들지 않는다.
func filePkgTestDpkg(t *testing.T, root, name, list, md5sums string) {
	t.Helper()
	filePkgTestWrite(t, root, "/var/lib/dpkg/info/"+name+".list", list)
	if md5sums != "" {
		filePkgTestWrite(t, root, "/var/lib/dpkg/info/"+name+".md5sums", md5sums)
	}
}

// 내용 "hello\n"의 md5다.
const filePkgHelloMD5 = "b1946ac92492d2347c6235b4d2611184"

func filePkgTestRun(t *testing.T, f *fileFacts) fileOutput {
	t.Helper()
	f.Single = true
	return filePkgInspector.Inspect(context.Background(), f)
}

func filePkgTestPackage(t *testing.T, out fileOutput) map[string]any {
	t.Helper()
	value, ok := out.Metrics["pkg_package"].(map[string]any)
	if !ok {
		t.Fatalf("pkg_package missing: %#v", out.Metrics)
	}
	return value
}

func filePkgTestText(out fileOutput) string {
	var text strings.Builder
	for _, section := range out.Sections {
		for _, line := range section.Lines {
			text.WriteString(line.Label + ": " + line.Value + "\n")
		}
	}
	return text.String()
}

func TestFilePackageDpkgUnchanged(t *testing.T) {
	root := filePkgTestRoot(t)
	path := filePkgTestWrite(t, root, "/usr/bin/tool", "hello\n")
	filePkgTestDpkg(t, root, "tool-pkg", "/usr/bin/tool\n", filePkgHelloMD5+"  usr/bin/tool\n")
	filePkgTestWrite(t, root, "/var/lib/dpkg/status", "Package: other\nVersion: 9\n\nPackage: tool-pkg\nStatus: install ok installed\nVersion: 1.2-3\n")
	out := filePkgTestRun(t, fileTestFacts(t, path))
	info := filePkgTestPackage(t, out)
	if info["manager"] != "dpkg" || info["name"] != "tool-pkg" || info["version"] != "1.2-3" || info["compared"] != true || info["modified"] != false {
		t.Fatalf("package: %#v", info)
	}
	if len(out.Warnings) != 0 || len(out.Next) != 0 {
		t.Fatalf("warnings %v next %v", out.Warnings, out.Next)
	}
	if text := filePkgTestText(out); !strings.Contains(text, "dpkg: tool-pkg 1.2-3") || !strings.Contains(text, "same as the package") {
		t.Fatalf("text: %s", text)
	}
}

func TestFilePackageDpkgModifiedWarns(t *testing.T) {
	root := filePkgTestRoot(t)
	path := filePkgTestWrite(t, root, "/usr/bin/tool", "changed\n")
	filePkgTestDpkg(t, root, "tool-pkg", "/usr/bin/tool\n", filePkgHelloMD5+"  usr/bin/tool\n")
	out := filePkgTestRun(t, fileTestFacts(t, path))
	info := filePkgTestPackage(t, out)
	if info["modified"] != true || info["compared"] != true {
		t.Fatalf("package: %#v", info)
	}
	if len(out.Warnings) != 1 || out.Warnings[0] != "modified since the package was installed" {
		t.Fatalf("warnings %v", out.Warnings)
	}
	if len(out.Next) != 1 || out.Next[0] != "dpkg --verify tool-pkg" {
		t.Fatalf("next %v", out.Next)
	}
}

func TestFilePackageDpkgConffileHasNoChecksum(t *testing.T) {
	root := filePkgTestRoot(t)
	path := filePkgTestWrite(t, root, "/etc/tool.conf", "edited\n")
	filePkgTestDpkg(t, root, "tool-pkg", "/etc/tool.conf\n", filePkgHelloMD5+"  usr/bin/tool\n")
	out := filePkgTestRun(t, fileTestFacts(t, path))
	info := filePkgTestPackage(t, out)
	if info["compared"] != false || info["modified"] != false || len(out.Warnings) != 0 {
		t.Fatalf("package: %#v warnings %v", info, out.Warnings)
	}
	if !strings.Contains(filePkgTestText(out), "owned by tool-pkg, no checksum recorded") {
		t.Fatalf("text: %s", filePkgTestText(out))
	}
}

func TestFilePackageDpkgConffileComparesWithStatus(t *testing.T) {
	cases := []struct {
		name, content, checksum string
		compared, modified      bool
		text                    string
	}{
		{name: "unchanged", content: "hello\n", checksum: filePkgHelloMD5, compared: true, text: "same as the package"},
		{name: "edited", content: "edited\n", checksum: filePkgHelloMD5, compared: true, modified: true, text: "content differs from the package"},
		{name: "obsolete mark", content: "hello\n", checksum: filePkgHelloMD5 + " obsolete", compared: true, text: "same as the package"},
		{name: "new conffile", content: "hello\n", checksum: "newconffile", text: "owned by tool-pkg, no checksum recorded"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := filePkgTestRoot(t)
			path := filePkgTestWrite(t, root, "/etc/tool.conf", tc.content)
			filePkgTestDpkg(t, root, "tool-pkg", "/etc/tool.conf\n", filePkgHelloMD5+"  usr/bin/tool\n")
			filePkgTestWrite(t, root, "/var/lib/dpkg/status", "Package: other\nConffiles:\n /etc/tool.conf 00000000000000000000000000000000\n\n"+
				"Package: tool-pkg\nStatus: install ok installed\nVersion: 1.2-3\nConffiles:\n /etc/tool.conf "+tc.checksum+"\n /etc/other.conf "+filePkgHelloMD5+"\nDescription: x\n")
			out := filePkgTestRun(t, fileTestFacts(t, path))
			info := filePkgTestPackage(t, out)
			if info["compared"] != tc.compared || info["modified"] != tc.modified || len(out.Warnings) != 0 || out.Next != nil && len(out.Next) != 0 {
				t.Fatalf("package: %#v warnings %v next %v", info, out.Warnings, out.Next)
			}
			if text := filePkgTestText(out); !strings.Contains(text, tc.text) || !strings.Contains(text, "1.2-3") {
				t.Fatalf("text: %s", text)
			}
		})
	}
}

func TestFilePackageDpkgConffileSurvivesAnUnreadableMd5sums(t *testing.T) {
	root := filePkgTestRoot(t)
	path := filePkgTestWrite(t, root, "/etc/tool.conf", "hello\n")
	filePkgTestDpkg(t, root, "tool-pkg", "/etc/tool.conf\n", "")
	if err := os.MkdirAll(filepath.Join(root, "/var/lib/dpkg/info/tool-pkg.md5sums"), 0o755); err != nil {
		t.Fatal(err)
	}
	filePkgTestWrite(t, root, "/var/lib/dpkg/status", "Package: tool-pkg\nVersion: 1.2-3\nConffiles:\n /etc/tool.conf "+filePkgHelloMD5+"\n")
	out := filePkgTestRun(t, fileTestFacts(t, path))
	info := filePkgTestPackage(t, out)
	if info["compared"] != true || info["modified"] != false || !strings.Contains(filePkgTestText(out), "same as the package") {
		t.Fatalf("package: %#v text %s", info, filePkgTestText(out))
	}
}

func TestFilePackageOwnerLookupFollowsTheDeadline(t *testing.T) {
	root := filePkgTestRoot(t)
	path := filePkgTestWrite(t, root, "/usr/bin/tool", "hello\n")
	filePkgTestDpkg(t, root, "tool-pkg", "/usr/bin/tool\n", filePkgHelloMD5+"  usr/bin/tool\n")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f := fileTestFacts(t, path)
	f.Single = true
	out := filePkgInspector.Inspect(ctx, f)
	info := filePkgTestPackage(t, out)
	text := filePkgTestText(out)
	listed, _ := out.Metrics[fileNotMeasuredKey].([]string)
	if info["compared"] != false || info["name"] != "" || strings.Contains(text, "no dpkg package owns") ||
		!strings.Contains(text, "the owner lookup did not finish within the time limit") || len(listed) != 1 || listed[0] != "package: timeout" {
		t.Fatalf("package: %#v not_measured %v text %s", info, listed, text)
	}
}

func TestFilePackageDpkgDivertedIsNotCompared(t *testing.T) {
	root := filePkgTestRoot(t)
	path := filePkgTestWrite(t, root, "/usr/bin/tool", "changed\n")
	filePkgTestDpkg(t, root, "tool-pkg", "/usr/bin/tool\n", filePkgHelloMD5+"  usr/bin/tool\n")
	filePkgTestWrite(t, root, "/var/lib/dpkg/diversions", "/usr/bin/tool\n/usr/bin/tool.real\nother-pkg\n")
	out := filePkgTestRun(t, fileTestFacts(t, path))
	info := filePkgTestPackage(t, out)
	if info["compared"] != false || info["modified"] != false || len(out.Warnings) != 0 {
		t.Fatalf("package: %#v warnings %v", info, out.Warnings)
	}
	if !strings.Contains(filePkgTestText(out), "diverted, not compared") {
		t.Fatalf("text: %s", filePkgTestText(out))
	}
}

func TestFilePackageDpkgUsrMergePath(t *testing.T) {
	root := filePkgTestRoot(t)
	path := filePkgTestWrite(t, root, "/usr/lib/x/libfoo.so", "hello\n")
	filePkgTestDpkg(t, root, "foo", "/lib/x/libfoo.so\n", filePkgHelloMD5+"  lib/x/libfoo.so\n")
	out := filePkgTestRun(t, fileTestFacts(t, path))
	info := filePkgTestPackage(t, out)
	if info["name"] != "foo" || info["compared"] != true || info["modified"] != false {
		t.Fatalf("package: %#v", info)
	}
}

func TestFilePackageDpkgFindsArchQualifiedMD5Sums(t *testing.T) {
	root := filePkgTestRoot(t)
	path := filePkgTestWrite(t, root, "/usr/lib/libbar.so", "hello\n")
	filePkgTestWrite(t, root, "/var/lib/dpkg/info/bar:amd64.list", "/usr/lib/libbar.so\n")
	filePkgTestWrite(t, root, "/var/lib/dpkg/info/bar:amd64.md5sums", filePkgHelloMD5+"  usr/lib/libbar.so\n")
	info := filePkgTestPackage(t, filePkgTestRun(t, fileTestFacts(t, path)))
	if info["name"] != "bar" || info["compared"] != true || info["modified"] != false {
		t.Fatalf("package: %#v", info)
	}
}

func TestFilePackageUnownedSaysSoOnlyWithADatabase(t *testing.T) {
	root := filePkgTestRoot(t)
	path := filePkgTestWrite(t, root, "/usr/local/bin/mine", "hello\n")
	if out := filePkgTestRun(t, fileTestFacts(t, path)); len(out.Sections) != 0 || out.Metrics != nil {
		t.Fatalf("no database must add nothing: %#v", out)
	}
	filePkgTestDpkg(t, root, "tool-pkg", "/usr/bin/tool\n", "")
	out := filePkgTestRun(t, fileTestFacts(t, path))
	info := filePkgTestPackage(t, out)
	if info["manager"] != "dpkg" || info["name"] != "" || info["compared"] != false || len(out.Warnings) != 0 {
		t.Fatalf("package: %#v warnings %v", info, out.Warnings)
	}
	if !strings.Contains(filePkgTestText(out), "no dpkg package owns this file") {
		t.Fatalf("text: %s", filePkgTestText(out))
	}
}

func TestFilePackageRPM(t *testing.T) {
	const file = "/usr/bin/tool"
	timeout := fmt.Errorf("rpm: %w", context.DeadlineExceeded)
	tests := []struct {
		name       string
		verify     string
		verifyErr  error
		compared   bool
		modified   bool
		warn       string
		reason     string
		attributes string
	}{
		{name: "unchanged", compared: true},
		{name: "digest differs", verify: "S.5....T.    " + file + "\n", verifyErr: &exec.ExitError{}, compared: true, modified: true, warn: "content differs from the package"},
		{name: "digest unreadable", verify: "..?......    " + file + "\n", verifyErr: &exec.ExitError{}, reason: "not compared: rpm cannot read the digest"},
		{name: "config attributes only", verify: "......G..  c " + file + "\n", verifyErr: &exec.ExitError{}, compared: true, attributes: "G"},
		{name: "other file of the package", verify: "S.5....T.  c /etc/other.conf\n", verifyErr: &exec.ExitError{}, compared: true},
		{name: "missing", verify: "missing     " + file + "\n", verifyErr: &exec.ExitError{}, reason: "not compared: the package lists the file but it is missing"},
		{name: "config file digest differs", verify: "S.5....T.  c " + file + "\n", verifyErr: &exec.ExitError{}, compared: true, modified: true},
		{name: "digest differs with an unreadable attribute", verify: "S.5..?...    " + file + "\n", verifyErr: &exec.ExitError{}, compared: true, modified: true, warn: "content differs from the package"},
		{name: "unreadable attribute", verify: ".....?...    " + file + "\n", verifyErr: &exec.ExitError{}, reason: "not compared: rpm cannot read an attribute"},
		{name: "unrelated line and a run error", verify: "S.5....T.  c /etc/other.conf\n", verifyErr: errors.New("exit status 1"), reason: "not compared: exit status 1"},
		{name: "timeout", verify: "", verifyErr: timeout, reason: "not compared: rpm: context deadline exceeded"},
		{name: "run error", verify: "", verifyErr: errors.New("exit status 2"), reason: "not compared: exit status 2"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := filePkgTestRoot(t)
			path := filePkgTestWrite(t, root, file, "hello\n")
			if err := os.MkdirAll(filepath.Join(root, "/var/lib/rpm"), 0o755); err != nil {
				t.Fatal(err)
			}
			src := defaultFileSources()
			src.Run = func(_ context.Context, name string, args ...string) ([]byte, error) {
				if name != "rpm" || len(args) == 0 {
					t.Fatalf("unexpected run %s %v", name, args)
				}
				if args[0] == "-qf" {
					return []byte("tool-pkg\n1.2-3\n"), nil
				}
				if strings.Join(args, " ") != "-V -f "+file {
					t.Fatalf("verify args %v", args)
				}
				return []byte(test.verify), test.verifyErr
			}
			f := fileTestFacts(t, path)
			f.Src = src
			out := filePkgTestRun(t, f)
			info := filePkgTestPackage(t, out)
			if info["manager"] != "rpm" || info["name"] != "tool-pkg" || info["version"] != "1.2-3" {
				t.Fatalf("package: %#v", info)
			}
			if info["compared"] != test.compared || info["modified"] != test.modified {
				t.Fatalf("package: %#v", info)
			}
			if test.reason != "" && info["reason"] != test.reason {
				t.Fatalf("reason %v, want %s", info["reason"], test.reason)
			}
			if test.warn == "" && len(out.Warnings) != 0 || test.warn != "" && (len(out.Warnings) != 1 || out.Warnings[0] != test.warn) {
				t.Fatalf("warnings %v, want %q", out.Warnings, test.warn)
			}
			if test.attributes != "" && !strings.Contains(filePkgTestText(out), test.attributes) {
				t.Fatalf("text: %s", filePkgTestText(out))
			}
		})
	}
}

func TestFilePackageRPMNotOwned(t *testing.T) {
	root := filePkgTestRoot(t)
	path := filePkgTestWrite(t, root, "/usr/bin/tool", "hello\n")
	if err := os.MkdirAll(filepath.Join(root, "/var/lib/rpm"), 0o755); err != nil {
		t.Fatal(err)
	}
	src := defaultFileSources()
	src.Run = func(context.Context, string, ...string) ([]byte, error) {
		return []byte("file " + path + " is not owned by any package\n"), &exec.ExitError{}
	}
	f := fileTestFacts(t, path)
	f.Src = src
	out := filePkgTestRun(t, f)
	info := filePkgTestPackage(t, out)
	if info["manager"] != "rpm" || info["name"] != "" || len(out.Warnings) != 0 {
		t.Fatalf("package: %#v warnings %v", info, out.Warnings)
	}
}

func TestFilePackageHomebrewPathThroughASymlink(t *testing.T) {
	fileTestEnglish(t)
	prefix, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	filePkgTestWrite(t, prefix, "/Cellar/ack/3.7.0/bin/ack", "hello\n")
	if err := os.MkdirAll(filepath.Join(prefix, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(prefix, "bin", "ack")
	if err := os.Symlink("../Cellar/ack/3.7.0/bin/ack", link); err != nil {
		t.Fatal(err)
	}
	saved := filePkgBrewPrefixes
	filePkgBrewPrefixes = []string{prefix}
	t.Cleanup(func() { filePkgBrewPrefixes = saved })
	out := filePkgTestRun(t, fileTestFacts(t, link))
	info := filePkgTestPackage(t, out)
	if info["manager"] != "brew" || info["name"] != "ack" || info["version"] != "3.7.0" || info["compared"] != false || info["modified"] != false {
		t.Fatalf("package: %#v", info)
	}
	if len(out.Warnings) != 0 || !strings.Contains(filePkgTestText(out), "Homebrew records no checksum for each file, content not compared") {
		t.Fatalf("warnings %v text %s", out.Warnings, filePkgTestText(out))
	}
}

func TestFilePackageSeveralPathsSkipTheLookup(t *testing.T) {
	root := filePkgTestRoot(t)
	path := filePkgTestWrite(t, root, "/usr/bin/tool", "hello\n")
	filePkgTestDpkg(t, root, "tool-pkg", "/usr/bin/tool\n", filePkgHelloMD5+"  usr/bin/tool\n")
	f := fileTestFacts(t, path)
	f.Single = false
	out := filePkgInspector.Inspect(context.Background(), f)
	if out.Metrics != nil || len(out.Sections) != 0 {
		t.Fatalf("lookup ran: %#v", out)
	}
	if len(out.Next) != 1 || out.Next[0] != "edc file "+cleanShellQuote(path) {
		t.Fatalf("next %v", out.Next)
	}
}

func TestFilePackageAppliesToRegularFilesAndLinksToThem(t *testing.T) {
	dir := t.TempDir()
	file := fileTestWrite(t, dir, "a", []byte("x"))
	link := filepath.Join(dir, "l")
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{file: true, link: true, dir: false} {
		if got := filePkgInspector.Applies(fileTestFacts(t, path)); got != want {
			t.Errorf("Applies(%s) = %t, want %t", path, got, want)
		}
	}
}

func TestFilePackageCancelledContextIsNotCompared(t *testing.T) {
	root := filePkgTestRoot(t)
	path := filePkgTestWrite(t, root, "/usr/bin/tool", "changed\n")
	filePkgTestDpkg(t, root, "tool-pkg", "/usr/bin/tool\n", filePkgHelloMD5+"  usr/bin/tool\n")
	f := fileTestFacts(t, path)
	f.Single = true
	ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	<-ctx.Done()
	out := filePkgInspector.Inspect(ctx, f)
	info := filePkgTestPackage(t, out)
	if info["compared"] != false || info["modified"] != false || len(out.Warnings) != 0 {
		t.Fatalf("package: %#v warnings %v", info, out.Warnings)
	}
}

func TestFilePackageDirectoryGetsNoPackageLineOrMetrics(t *testing.T) {
	root := filePkgTestRoot(t)
	filePkgTestWrite(t, root, "/usr/bin/tool", "hello\n")
	filePkgTestDpkg(t, root, "tool-pkg", "/usr/bin/tool\n", filePkgHelloMD5+"  usr/bin/tool\n")
	fileTestInspectors(t, filePkgInspector)
	code, report := fileTestJSON(t, nil, filepath.Join(root, "usr/bin"))
	result := fileTestOne(t, report)
	for key := range result.Metrics {
		if strings.HasPrefix(key, "pkg_") {
			t.Errorf("directory has metric %s (exit %d)", key, code)
		}
	}
	next, _ := result.Metrics["next"].([]any)
	for _, cmd := range append(next, result.Next) {
		if s, _ := cmd.(string); strings.HasPrefix(s, "dpkg ") || strings.HasPrefix(s, "rpm ") || strings.HasPrefix(s, "edc file ") {
			t.Errorf("package next on a directory: %q", s)
		}
	}
	_, text := fileTestTerminal(t, nil, filepath.Join(root, "usr/bin"))
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == "Package" || strings.HasPrefix(strings.TrimSpace(line), "package:") {
			t.Errorf("package section on a directory:\n%s", text)
		}
	}
}

func TestFilePackageSizeLimitIsListedAsNotMeasured(t *testing.T) {
	root := filePkgTestRoot(t)
	path := filePkgTestWrite(t, root, "/usr/bin/big", "")
	if err := os.Truncate(path, fileWholeLimit+1); err != nil {
		t.Fatal(err)
	}
	filePkgTestDpkg(t, root, "big-pkg", "/usr/bin/big\n", filePkgHelloMD5+"  usr/bin/big\n")
	out := filePkgTestRun(t, fileTestFacts(t, path))
	info := filePkgTestPackage(t, out)
	if info["compared"] != false || len(out.Warnings) != 0 {
		t.Fatalf("package: %#v warnings %v", info, out.Warnings)
	}
	listed, _ := out.Metrics[fileNotMeasuredKey].([]string)
	if len(listed) != 1 || listed[0] != "package: size_limit" {
		t.Fatalf("not_measured %v", listed)
	}
	if len(out.Next) != 1 || out.Next[0] != "edc file --full "+cleanShellQuote(path) {
		t.Fatalf("next %v", out.Next)
	}
}

func TestFilePackageRPMConfigDigestChangeHasNoNext(t *testing.T) {
	root := filePkgTestRoot(t)
	path := filePkgTestWrite(t, root, "/etc/tool.conf", "hello\n")
	if err := os.MkdirAll(filepath.Join(root, "/var/lib/rpm"), 0o755); err != nil {
		t.Fatal(err)
	}
	src := defaultFileSources()
	src.Run = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		if args[0] == "-qf" {
			return []byte("tool-pkg\n1.2-3\n"), nil
		}
		return []byte("S.5....T.  c /etc/tool.conf\n"), &exec.ExitError{}
	}
	f := fileTestFacts(t, path)
	f.Src = src
	out := filePkgTestRun(t, f)
	if len(out.Warnings) != 0 || len(out.Next) != 0 || !strings.Contains(filePkgTestText(out), "content differs from the package") {
		t.Fatalf("warnings %v next %v text %s", out.Warnings, out.Next, filePkgTestText(out))
	}
}

func TestFilePackageDpkgRecordOverTheLimitIsNotCompared(t *testing.T) {
	saved := filePkgRecordLimit
	filePkgRecordLimit = 64
	t.Cleanup(func() { filePkgRecordLimit = saved })
	padding := strings.Repeat("0", 100) + "  usr/bin/pad\n"
	t.Run("md5sums", func(t *testing.T) {
		root := filePkgTestRoot(t)
		path := filePkgTestWrite(t, root, "/usr/bin/tool", "changed\n")
		filePkgTestDpkg(t, root, "tool-pkg", "/usr/bin/tool\n", padding+filePkgHelloMD5+"  usr/bin/tool\n")
		out := filePkgTestRun(t, fileTestFacts(t, path))
		info := filePkgTestPackage(t, out)
		if info["compared"] != false || info["modified"] != false || len(out.Warnings) != 0 || !strings.Contains(info["reason"].(string), "not compared") {
			t.Fatalf("package: %#v warnings %v", info, out.Warnings)
		}
	})
	t.Run("diversions", func(t *testing.T) {
		root := filePkgTestRoot(t)
		path := filePkgTestWrite(t, root, "/usr/bin/tool", "hello\n")
		filePkgTestDpkg(t, root, "tool-pkg", "/usr/bin/tool\n", filePkgHelloMD5+"  usr/bin/tool\n")
		filePkgTestWrite(t, root, "/var/lib/dpkg/diversions", strings.Repeat("/usr/bin/x\n/usr/bin/y\nz\n", 10)+"/usr/bin/tool\n/usr/bin/tool.real\nother\n")
		info := filePkgTestPackage(t, filePkgTestRun(t, fileTestFacts(t, path)))
		if info["compared"] != false || !strings.Contains(info["reason"].(string), "not compared") {
			t.Fatalf("package: %#v", info)
		}
	})
}
