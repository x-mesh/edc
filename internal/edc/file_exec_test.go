package edc

import (
	"debug/elf"
	"debug/macho"
	"encoding/binary"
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

// fileExecTestELF는 program header 하나(PT_INTERP)와 section 셋(null, dynamic, strtab)을 가진 작은 ELF64를 만든다.
func fileExecTestELF(interpOffset, interpSize uint64, dynamicSize uint64) []byte {
	const phoff, shoff, dynOff = 64, 120, 312
	strtab := []byte("\x00libx.so\x00")
	dynamic := make([]byte, 32)
	binary.LittleEndian.PutUint64(dynamic[0:], 1) // DT_NEEDED
	binary.LittleEndian.PutUint64(dynamic[8:], 1)
	data := make([]byte, dynOff+len(dynamic)+len(strtab))
	copy(data, []byte{0x7f, 'E', 'L', 'F', 2, 1, 1})
	le := binary.LittleEndian
	le.PutUint16(data[16:], 2)  // ET_EXEC
	le.PutUint16(data[18:], 62) // x86-64
	le.PutUint32(data[20:], 1)
	le.PutUint64(data[32:], phoff)
	le.PutUint64(data[40:], shoff)
	le.PutUint16(data[52:], 64)
	le.PutUint16(data[54:], 56)
	le.PutUint16(data[56:], 1)
	le.PutUint16(data[58:], 64)
	le.PutUint16(data[60:], 3)
	le.PutUint16(data[62:], 2)
	le.PutUint32(data[phoff:], 3) // PT_INTERP
	le.PutUint64(data[phoff+8:], interpOffset)
	le.PutUint64(data[phoff+32:], interpSize)
	le.PutUint64(data[phoff+40:], interpSize)
	section := func(index int, kind uint32, offset, size uint64, link uint32) {
		at := shoff + index*64
		le.PutUint32(data[at+4:], kind)
		le.PutUint64(data[at+24:], offset)
		le.PutUint64(data[at+32:], size)
		le.PutUint32(data[at+40:], link)
		le.PutUint64(data[at+56:], 16)
	}
	section(1, 6, dynOff, dynamicSize, 2)
	section(2, 3, uint64(dynOff+len(dynamic)), uint64(len(strtab)), 0)
	copy(data[dynOff:], dynamic)
	copy(data[dynOff+len(dynamic):], strtab)
	return data
}

func TestFileExecWarnsWhenTheInterpreterCannotBeRead(t *testing.T) {
	path := fileTestWrite(t, t.TempDir(), "interp", fileExecTestELF(1<<20, 20, 32))
	result, _ := fileExecRun(t, path)
	if !fileExecHasWarning(result, "header found, details not readable") || result.Metrics["exec_format"] != "elf" {
		t.Fatalf("warnings %v metrics %v", result.Warnings, result.Metrics)
	}
}

func TestFileExecReadsNeededLibrariesFromASmallDynamicSection(t *testing.T) {
	path := fileTestWrite(t, t.TempDir(), "small", fileExecTestELF(0, 0, 32))
	result, _ := fileExecRun(t, path)
	needed, _ := result.Metrics["exec_needed"].([]any)
	if len(needed) != 1 || needed[0] != "libx.so" || len(result.Warnings) != 0 {
		t.Fatalf("needed %v warnings %v", result.Metrics["exec_needed"], result.Warnings)
	}
}

func TestFileExecSkipsAnOversizedDynamicSection(t *testing.T) {
	path := fileTestWrite(t, t.TempDir(), "big", fileExecTestELF(0, 0, 8<<20))
	result, _ := fileExecRun(t, path)
	if !fileExecHasWarning(result, "header found, details not readable") || result.Metrics["exec_format"] != "elf" {
		t.Fatalf("warnings %v metrics %v", result.Warnings, result.Metrics)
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
