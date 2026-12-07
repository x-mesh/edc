package edc

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/ulikunitz/xz"
	"github.com/x-mesh/fastcompress/zstd"
)

type fileArchiveItem struct {
	name string
	size int
}

// fileArchiveNoise는 압축해도 줄지 않는 내용이다. 중간에서 자른 시험이 항목 안에서 끊기게 한다.
func fileArchiveNoise(size int) []byte {
	data := make([]byte, size)
	rand.New(rand.NewSource(7)).Read(data)
	return data
}

func fileArchiveTar(t *testing.T, items ...fileArchiveItem) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := tar.NewWriter(&buffer)
	for _, item := range items {
		if err := writer.WriteHeader(&tar.Header{Name: item.name, Mode: 0o644, Size: int64(item.size)}); err != nil {
			t.Fatal(err)
		}
		writer.Write(fileArchiveNoise(item.size))
	}
	writer.Close()
	return buffer.Bytes()
}

func fileArchiveXZ(t *testing.T, content []byte) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer, err := xz.NewWriter(&buffer)
	if err != nil {
		t.Fatal(err)
	}
	writer.Write(content)
	writer.Close()
	return buffer.Bytes()
}

func fileArchiveZip(t *testing.T, items ...fileArchiveItem) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for _, item := range items {
		entry, err := writer.CreateHeader(&zip.FileHeader{Name: item.name, Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		entry.Write(fileArchiveNoise(item.size))
	}
	writer.Close()
	return buffer.Bytes()
}

// fileArchiveRun은 archive 검사기만 켜고 경로 하나의 Result를 돌려준다.
func fileArchiveRun(t *testing.T, path string, args ...string) Result {
	t.Helper()
	fileTestInspectors(t, fileArchiveInspector)
	_, report := fileTestJSON(t, nil, append(args, path)...)
	return fileTestOne(t, report)
}

func fileArchiveTop(t *testing.T, result Result) []map[string]interface{} {
	t.Helper()
	raw, _ := result.Metrics["archive_top"].([]interface{})
	top := make([]map[string]interface{}, 0, len(raw))
	for _, item := range raw {
		entry, ok := item.(map[string]interface{})
		if !ok {
			t.Fatalf("top entry: %#v", item)
		}
		top = append(top, entry)
	}
	return top
}

func fileArchiveWarned(result Result, text string) bool {
	for _, warning := range result.Warnings {
		if strings.Contains(warning, text) {
			return true
		}
	}
	return false
}

func fileArchiveNotMeasured(result Result, reason string) bool {
	listed, _ := result.Metrics["not_measured"].([]interface{})
	for _, item := range listed {
		if text, _ := item.(string); strings.Contains(text, reason) {
			return true
		}
	}
	return false
}

func TestFileArchiveTarListsEntriesAndTopFive(t *testing.T) {
	items := []fileArchiveItem{{"a", 10}, {"b", 700}, {"c", 30}, {"d", 5000}, {"e", 2}, {"f", 90}, {"g", 1200}}
	path := fileTestWrite(t, t.TempDir(), "x.tar", fileArchiveTar(t, items...))
	result := fileArchiveRun(t, path)
	if result.Status != StatusPass || result.Metrics["archive_format"] != "tar" || result.Metrics["archive_entries"] != float64(7) ||
		result.Metrics["archive_uncompressed_bytes"] != float64(7032) || result.Metrics["archive_truncated"] != false {
		t.Fatalf("result: %+v", result)
	}
	top := fileArchiveTop(t, result)
	if len(top) != 5 || top[0]["name"] != "d" || top[0]["size"] != float64(5000) || top[1]["name"] != "g" || top[4]["name"] != "c" {
		t.Fatalf("top: %+v", top)
	}
	if !strings.HasPrefix(result.Next, "edc pack -l ") {
		t.Fatalf("next: %q", result.Next)
	}
}

func TestFileArchiveCompressedTar(t *testing.T) {
	content := fileArchiveTar(t, fileArchiveItem{"one", 3000}, fileArchiveItem{"two", 20})
	cases := map[string][]byte{
		"tar.gz":  fileTestGzip(t, content),
		"tar.zst": zstd.Encode(nil, content, 3),
		"tar.xz":  fileArchiveXZ(t, content),
	}
	for format, data := range cases {
		t.Run(format, func(t *testing.T) {
			path := fileTestWrite(t, t.TempDir(), "x."+format, data)
			result := fileArchiveRun(t, path)
			if result.Status != StatusPass || result.Metrics["archive_format"] != format || result.Metrics["archive_entries"] != float64(2) ||
				result.Metrics["archive_uncompressed_bytes"] != float64(3020) {
				t.Fatalf("result: %+v", result)
			}
			if top := fileArchiveTop(t, result); len(top) != 2 || top[0]["name"] != "one" {
				t.Fatalf("top: %+v", top)
			}
		})
	}
}

func TestFileArchiveLoneGzipReportsSizeAndRatio(t *testing.T) {
	path := fileTestWrite(t, t.TempDir(), "log.gz", fileTestGzip(t, bytes.Repeat([]byte("hello\n"), 10000)))
	result := fileArchiveRun(t, path)
	ratio, _ := result.Metrics["archive_ratio"].(float64)
	if result.Status != StatusPass || result.Metrics["archive_format"] != "gzip" || result.Metrics["archive_uncompressed_bytes"] != float64(60000) || ratio < 10 {
		t.Fatalf("result: %+v", result)
	}
	if _, ok := result.Metrics["archive_entries"]; ok {
		t.Fatalf("a lone stream has no entries: %+v", result.Metrics)
	}
	if result.Next != "" {
		t.Fatalf("pack does not list a lone stream: %q", result.Next)
	}
}

func TestFileArchiveEmptyTarInGzip(t *testing.T) {
	path := fileTestWrite(t, t.TempDir(), "empty.tar.gz", fileTestGzip(t, fileArchiveTar(t)))
	result := fileArchiveRun(t, path)
	if result.Status != StatusPass || result.Metrics["archive_entries"] != float64(0) || result.Metrics["archive_format"] != "tar.gz" {
		t.Fatalf("result: %+v", result)
	}
}

func TestFileArchiveTarWithManySmallEntries(t *testing.T) {
	items := make([]fileArchiveItem, 10000)
	for i := range items {
		items[i] = fileArchiveItem{fmt.Sprintf("f%05d", i), 1 + i%7}
	}
	path := fileTestWrite(t, t.TempDir(), "many.tar", fileArchiveTar(t, items...))
	result := fileArchiveRun(t, path)
	if result.Status != StatusPass || result.Metrics["archive_entries"] != float64(10000) || len(fileArchiveTop(t, result)) != 5 {
		t.Fatalf("result: %+v", result.Metrics["archive_entries"])
	}
}

func TestFileArchiveSizesUseBinaryUnits(t *testing.T) {
	for bytes, want := range map[uint64]string{512: "512 B", 2048: "2.0 KiB", 31 << 20: "31.0 MiB", 3 << 30: "3.0 GiB"} {
		if got := fileArchiveSize(bytes); got != want {
			t.Fatalf("%d: %q want %q", bytes, got, want)
		}
	}
}

func TestFileArchiveZip(t *testing.T) {
	path := fileTestWrite(t, t.TempDir(), "x.zip", fileArchiveZip(t, fileArchiveItem{"a", 10}, fileArchiveItem{"big", 4000}, fileArchiveItem{"c", 300}))
	result := fileArchiveRun(t, path)
	top := fileArchiveTop(t, result)
	if result.Status != StatusPass || result.Metrics["archive_format"] != "zip" || result.Metrics["archive_entries"] != float64(3) ||
		result.Metrics["archive_uncompressed_bytes"] != float64(4310) || result.Metrics["archive_encrypted_entries"] != float64(0) ||
		len(top) != 3 || top[0]["name"] != "big" {
		t.Fatalf("result: %+v", result)
	}
	if !strings.HasPrefix(result.Next, "edc pack -l ") {
		t.Fatalf("next: %q", result.Next)
	}
}

func TestFileArchiveZipWithNoEntries(t *testing.T) {
	path := fileTestWrite(t, t.TempDir(), "empty.zip", fileArchiveZip(t))
	result := fileArchiveRun(t, path)
	if result.Status != StatusPass || result.Metrics["archive_entries"] != float64(0) || result.Metrics["archive_uncompressed_bytes"] != float64(0) {
		t.Fatalf("result: %+v", result)
	}
}

func TestFileArchiveZipCountsEncryptedEntriesWithoutOpeningThem(t *testing.T) {
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for _, flags := range []uint16{0x1, 0} {
		entry, err := writer.CreateHeader(&zip.FileHeader{Name: fmt.Sprintf("f%d", flags), Method: zip.Store, Flags: flags})
		if err != nil {
			t.Fatal(err)
		}
		entry.Write([]byte("secret"))
	}
	writer.Close()
	path := fileTestWrite(t, t.TempDir(), "enc.zip", buffer.Bytes())
	result := fileArchiveRun(t, path)
	if result.Status != StatusPass || result.Metrics["archive_entries"] != float64(2) || result.Metrics["archive_encrypted_entries"] != float64(1) {
		t.Fatalf("result: %+v", result)
	}
}

func TestFileArchiveCutInTheMiddleWarns(t *testing.T) {
	content := fileArchiveTar(t, fileArchiveItem{"one", 100000}, fileArchiveItem{"two", 100000})
	cases := map[string][]byte{
		"tar":     content,
		"tar.gz":  fileTestGzip(t, content),
		"tar.zst": zstd.Encode(nil, content, 3),
		"zip":     fileArchiveZip(t, fileArchiveItem{"one", 100000}, fileArchiveItem{"two", 100000}),
		"gzip":    fileTestGzip(t, fileArchiveNoise(200000)),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			path := fileTestWrite(t, t.TempDir(), "cut."+name, data[:len(data)/2])
			result := fileArchiveRun(t, path)
			if result.Status != StatusWarn || !fileArchiveWarned(result, "truncated") {
				t.Fatalf("status %s warnings %v metrics %+v", result.Status, result.Warnings, result.Metrics)
			}
			if name != "zip" && result.Metrics["archive_truncated"] != true {
				t.Fatalf("metrics: %+v", result.Metrics)
			}
		})
	}
}

func TestFileArchiveZipRecordDeclaringAHugeDirectory(t *testing.T) {
	record := make([]byte, 22)
	copy(record, "PK\x05\x06")
	record[10], record[11] = 1, 0
	copy(record[12:], []byte{0, 0, 0, 0x10})
	path := fileTestWrite(t, t.TempDir(), "huge.zip", record)
	result := fileArchiveRun(t, path)
	if result.Status != StatusWarn || !fileArchiveWarned(result, "truncated or incomplete zip") {
		t.Fatalf("result: %+v", result)
	}
	if _, ok := result.Metrics["archive_entries"]; ok {
		t.Fatalf("no entries are read: %+v", result.Metrics)
	}
}

func TestFileArchiveZipDirectoryOverTheLimitIsNotLoaded(t *testing.T) {
	saved := fileArchiveZipDirectoryLimit
	fileArchiveZipDirectoryLimit = 8
	t.Cleanup(func() { fileArchiveZipDirectoryLimit = saved })
	path := fileTestWrite(t, t.TempDir(), "x.zip", fileArchiveZip(t, fileArchiveItem{"a", 10}, fileArchiveItem{"b", 20}))
	result := fileArchiveRun(t, path)
	if result.Status != StatusPass || result.Metrics["archive_entries"] != float64(2) || !fileArchiveNotMeasured(result, "size_limit") {
		t.Fatalf("result: %+v", result)
	}
	if _, ok := result.Metrics["archive_uncompressed_bytes"]; ok {
		t.Fatalf("sizes are not read: %+v", result.Metrics)
	}
}

func TestFileArchiveEntryNameWithEscapeIsSanitizedAndCut(t *testing.T) {
	long := strings.Repeat("n", 200)
	fileTestInspectors(t, fileArchiveInspector)
	path := fileTestWrite(t, t.TempDir(), "esc.tar", fileArchiveTar(t, fileArchiveItem{"a\x1b[31mred\x1b[0m", 50}, fileArchiveItem{long, 40}))
	_, output := fileTestTerminal(t, nil, path)
	if strings.Contains(output, "\x1b[31m") {
		t.Fatalf("escape reached the terminal: %q", output)
	}
	if !strings.Contains(output, "ared") {
		t.Fatalf("entry name missing: %q", output)
	}
	for _, line := range strings.Split(output, "\n") {
		if strings.Contains(line, "nnnn") && ansi.StringWidth(line) > 120+40 {
			t.Fatalf("long name not cut: %q", line)
		}
		if strings.Contains(line, strings.Repeat("n", 121)) {
			t.Fatalf("name over 120 columns: %q", line)
		}
	}
}

func TestFileArchiveStreamLimitGivesAtLeastValues(t *testing.T) {
	saved := fileArchiveStreamLimit
	fileArchiveStreamLimit = 100 << 10
	t.Cleanup(func() { fileArchiveStreamLimit = saved })
	path := fileTestWrite(t, t.TempDir(), "zeros.gz", fileTestGzip(t, make([]byte, 4<<20)))
	result := fileArchiveRun(t, path)
	if result.Metrics["archive_uncompressed_bytes"] != float64(100<<10) || result.Metrics["archive_at_least"] != true || !fileArchiveNotMeasured(result, "stream_limit") {
		t.Fatalf("result: %+v", result.Metrics)
	}
	if !strings.HasPrefix(result.Next, "edc file --full ") && result.Next != "" {
		t.Fatalf("next: %q", result.Next)
	}
}

func TestFileArchiveSizeLimitAndFull(t *testing.T) {
	saved := fileArchiveReadLimit
	fileArchiveReadLimit = 64
	t.Cleanup(func() { fileArchiveReadLimit = saved })
	path := fileTestWrite(t, t.TempDir(), "x.tar", fileArchiveTar(t, fileArchiveItem{"a", 1000}))
	result := fileArchiveRun(t, path)
	if result.Status != StatusPass || !fileArchiveNotMeasured(result, "size_limit") || result.Next != "edc file --full "+cleanShellQuote(path) {
		t.Fatalf("result: %+v next %q", result.Metrics, result.Next)
	}
	if _, ok := result.Metrics["archive_entries"]; ok {
		t.Fatalf("entries must be absent: %+v", result.Metrics)
	}
	full := fileArchiveRun(t, path, "--full")
	if full.Metrics["archive_entries"] != float64(1) || fileArchiveNotMeasured(full, "size_limit") {
		t.Fatalf("--full: %+v", full.Metrics)
	}
}

func TestFileArchiveCancelledContextIsNotMeasured(t *testing.T) {
	path := fileTestWrite(t, t.TempDir(), "x.tar", fileArchiveTar(t, fileArchiveItem{"a", 1000}))
	facts := fileTestFacts(t, path)
	facts.Type = "tar"
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	output := fileArchiveInspector.Inspect(ctx, facts)
	listed, _ := output.Metrics["not_measured"].([]string)
	if len(listed) != 1 || !strings.Contains(listed[0], "timeout") || len(output.Warnings) != 0 {
		t.Fatalf("output: %+v", output)
	}
	if _, ok := output.Metrics["archive_entries"]; ok {
		t.Fatalf("metrics: %+v", output.Metrics)
	}
}

func TestFileArchiveForeignFormatsReportTheTypeOnly(t *testing.T) {
	path := fileTestWrite(t, t.TempDir(), "x.7z", append([]byte{'7', 'z', 0xbc, 0xaf, 0x27, 0x1c}, make([]byte, 100)...))
	result := fileArchiveRun(t, path)
	if result.Status != StatusPass || result.Metrics["archive_format"] != "7z" {
		t.Fatalf("result: %+v", result)
	}
	if _, ok := result.Metrics["archive_entries"]; ok {
		t.Fatalf("content is not read: %+v", result.Metrics)
	}
}

func TestFileArchiveSkipsOtherTypes(t *testing.T) {
	path := fileTestWrite(t, t.TempDir(), "a.txt", []byte("hello\n"))
	result := fileArchiveRun(t, path)
	if _, ok := result.Metrics["archive_format"]; ok {
		t.Fatalf("metrics: %+v", result.Metrics)
	}
}

func TestFileArchiveZipDirectoryMustEndBeforeTheRecord(t *testing.T) {
	saved := fileArchiveZipDirectoryLimit
	fileArchiveZipDirectoryLimit = 8
	t.Cleanup(func() { fileArchiveZipDirectoryLimit = saved })
	record := make([]byte, 22)
	copy(record, "PK\x05\x06")
	record[10] = 3
	record[12] = 50
	record[16] = 90
	path := fileTestWrite(t, t.TempDir(), "outside.zip", append(append([]byte("PK\x03\x04"), make([]byte, 96)...), record...))
	result := fileArchiveRun(t, path)
	if result.Status != StatusWarn || !fileArchiveWarned(result, "truncated or incomplete zip") {
		t.Fatalf("result: %+v", result)
	}
	if _, ok := result.Metrics["archive_entries"]; ok {
		t.Fatalf("a directory outside the file gives no count: %+v", result.Metrics)
	}
}

func TestFileArchiveZipFollowsTheReadLimit(t *testing.T) {
	saved := fileArchiveReadLimit
	fileArchiveReadLimit = 64
	t.Cleanup(func() { fileArchiveReadLimit = saved })
	path := fileTestWrite(t, t.TempDir(), "x.zip", fileArchiveZip(t, fileArchiveItem{"a", 1000}))
	result := fileArchiveRun(t, path)
	if result.Status != StatusPass || !fileArchiveNotMeasured(result, "size_limit") || result.Next != "edc file --full "+cleanShellQuote(path) {
		t.Fatalf("result: %+v next %q", result.Metrics, result.Next)
	}
	if _, ok := result.Metrics["archive_entries"]; ok {
		t.Fatalf("entries must be absent: %+v", result.Metrics)
	}
	full := fileArchiveRun(t, path, "--full")
	if full.Metrics["archive_entries"] != float64(1) || fileArchiveNotMeasured(full, "size_limit") {
		t.Fatalf("--full: %+v", full.Metrics)
	}
}
