package edc

import (
	"debug/elf"
	"debug/macho"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fileExecBuild는 작은 Go 프로그램을 goos용으로 빌드하고 경로를 돌려준다. go가 없으면 건너뛴다.
func fileExecBuild(t *testing.T, goos string) string {
	t.Helper()
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go is not installed")
	}
	dir := t.TempDir()
	source := fileTestWrite(t, dir, "main.go", []byte("package main\n\nfunc main() { println(\"hi\") }\n"))
	out := filepath.Join(dir, "prog-"+goos)
	cmd := exec.Command(goTool, "build", "-o", out, source)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH=amd64", "CGO_ENABLED=0", "GOFLAGS=-mod=mod")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("cannot build for %s: %v\n%s", goos, err, output)
	}
	return out
}

func fileExecRun(t *testing.T, path string) (Result, string) {
	t.Helper()
	fileTestInspectors(t, fileExecInspector)
	_, report := fileTestJSON(t, nil, path)
	result := fileTestOne(t, report)
	_, terminal := fileTestTerminal(t, nil, path)
	return result, terminal
}

func fileExecHasWarning(result Result, text string) bool {
	return strings.Contains(strings.Join(result.Warnings, "|"), text)
}

func TestFileExecELFAndGoBuildInfo(t *testing.T) {
	path := fileExecBuild(t, "linux")
	result, terminal := fileExecRun(t, path)
	m := result.Metrics
	if m["exec_format"] != "elf" || m["exec_arch"] != "x86-64" || m["exec_bits"] != float64(64) || m["exec_byte_order"] != "little" {
		t.Fatalf("metrics: %v", m)
	}
	if m["exec_kind"] != "executable" {
		t.Fatalf("kind: %v", m["exec_kind"])
	}

	reader, err := elf.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	dynamic := false
	for _, prog := range reader.Progs {
		if prog.Type == elf.PT_INTERP || prog.Type == elf.PT_DYNAMIC {
			dynamic = true
		}
	}
	libraries, _ := reader.ImportedLibraries()
	wantLinkage := map[bool]string{true: "dynamic", false: "static"}[dynamic]
	if m["exec_linkage"] != wantLinkage || m["exec_needed_total"] != float64(len(libraries)) {
		t.Fatalf("linkage %v needed %v, want %s %d", m["exec_linkage"], m["exec_needed_total"], wantLinkage, len(libraries))
	}

	goInfo, _ := m["exec_go"].(map[string]any)
	if goInfo == nil || !strings.HasPrefix(goInfo["version"].(string), "go") || goInfo["GOOS"] != "linux" || goInfo["GOARCH"] != "amd64" || goInfo["CGO_ENABLED"] != "0" {
		t.Fatalf("go info: %v", m["exec_go"])
	}
	if !strings.Contains(terminal, "x86-64") || !strings.Contains(terminal, "Go ") {
		t.Fatalf("terminal:\n%s", terminal)
	}
}

func TestFileExecMachOAndGoBuildInfo(t *testing.T) {
	path := fileExecBuild(t, "darwin")
	result, _ := fileExecRun(t, path)
	m := result.Metrics
	if m["exec_format"] != "macho" || m["exec_arch"] != "x86-64" || m["exec_bits"] != float64(64) || m["exec_kind"] != "executable" {
		t.Fatalf("metrics: %v", m)
	}
	reader, err := macho.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	libraries, _ := reader.ImportedLibraries()
	if m["exec_needed_total"] != float64(len(libraries)) {
		t.Fatalf("needed %v, want %d", m["exec_needed_total"], len(libraries))
	}
	if goInfo, _ := m["exec_go"].(map[string]any); goInfo == nil || goInfo["GOOS"] != "darwin" {
		t.Fatalf("go info: %v", m["exec_go"])
	}
}

func TestFileExecFatMachOListsEveryArchitecture(t *testing.T) {
	thin := fileExecBuild(t, "darwin")
	data, err := os.ReadFile(thin)
	if err != nil {
		t.Fatal(err)
	}
	// 같은 slice를 두 architecture로 담은 fat header를 직접 만든다. 8바이트 header 뒤 20바이트 항목 둘, 4096에 맞춘 offset이다.
	fat := make([]byte, 4096*2+len(data))
	copy(fat, []byte{0xca, 0xfe, 0xba, 0xbe, 0, 0, 0, 2})
	entry := func(at int, cpu, sub uint32, offset int) {
		put := func(pos int, v uint32) {
			fat[pos], fat[pos+1], fat[pos+2], fat[pos+3] = byte(v>>24), byte(v>>16), byte(v>>8), byte(v)
		}
		put(at, cpu)
		put(at+4, sub)
		put(at+8, uint32(offset))
		put(at+12, uint32(len(data)))
		put(at+16, 12)
	}
	entry(8, 0x0100000c, 0, 4096)
	copy(fat[4096:], data)
	entry(28, 0x0100000c, 0x80000002, 4096)
	path := fileTestWrite(t, t.TempDir(), "fat", fat)
	result, _ := fileExecRun(t, path)
	arches, _ := result.Metrics["exec_arches"].([]any)
	if result.Metrics["exec_format"] != "macho" || len(arches) != 2 || arches[0] != "arm64" || arches[1] != "arm64e" {
		t.Fatalf("metrics: %v warnings %v", result.Metrics, result.Warnings)
	}
}

func TestFileExecBrokenBinariesWarnAndKeepTheType(t *testing.T) {
	elfPath := fileExecBuild(t, "linux")
	machoPath := fileExecBuild(t, "darwin")
	elfData, _ := os.ReadFile(elfPath)
	machoData, _ := os.ReadFile(machoPath)
	random := make([]byte, 8192)
	rand.New(rand.NewSource(7)).Read(random)
	cases := map[string][]byte{
		"truncated-elf":   elfData[:100],
		"truncated-macho": machoData[:40],
		"elf-random":      append(append([]byte{}, elfData[:16]...), random...),
		"macho-random":    append([]byte{0xcf, 0xfa, 0xed, 0xfe}, random...),
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			path := fileTestWrite(t, t.TempDir(), name, content)
			result, _ := fileExecRun(t, path)
			if !fileExecHasWarning(result, "header found, details not readable") {
				t.Fatalf("warnings: %v metrics %v", result.Warnings, result.Metrics)
			}
			if result.Status != StatusWarn {
				t.Fatalf("status %s", result.Status)
			}
		})
	}
}

func TestFileExecCapsNeededLibraries(t *testing.T) {
	libraries := make([]string, 120)
	for i := range libraries {
		libraries[i] = "libfake" + string(rune('a'+i%26)) + string(rune('a'+i/26)) + ".so"
	}
	shown, total := fileExecCapLibraries(libraries)
	if len(shown) != fileExecMaxNeeded || total != 120 {
		t.Fatalf("shown %d total %d", len(shown), total)
	}
}

func TestFileExecIgnoresOtherTypesAndNonGoBinaries(t *testing.T) {
	path := fileTestWrite(t, t.TempDir(), "a.txt", []byte("plain text\n"))
	result, _ := fileExecRun(t, path)
	for key := range result.Metrics {
		if strings.HasPrefix(key, "exec_") {
			t.Fatalf("a text file got %s", key)
		}
	}
}

func TestFileExecSanitizesFileDerivedText(t *testing.T) {
	if got := fileExecClean("lib\x1b[31mx.so\n"); strings.ContainsAny(got, "\x1b\n") {
		t.Fatalf("not cleaned: %q", got)
	}
}
