package edc

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

const (
	fileArchiveTopCount = 5
	// fileArchiveNameColumns는 화면에 보이는 항목 이름의 최대 폭이다.
	fileArchiveNameColumns = 120
	// fileArchiveNameKeep은 metrics에 두는 이름의 최대 바이트 수다. PAX 이름은 길 수 있어 상위 항목마다 붙잡는 양을 묶는다.
	fileArchiveNameKeep = 1024
	// fileZipEndWindow는 끝 기록을 찾으려고 파일 끝에서 읽는 길이다. 끝 기록 22바이트, 주석 최대 64 KiB, zip64 locator 20바이트다.
	fileZipEndWindow = 64<<10 + 22 + 20
	fileZipEndSize   = 22
)

var (
	// 아래 상한은 시험에서 낮춘다.
	fileArchiveStreamLimit       int64 = 4 << 30
	fileArchiveReadLimit         int64 = 0
	fileArchiveZipDirectoryLimit int64 = 64 << 20

	errFileArchiveStream = errors.New("decompressed data over the stream limit")
	errFileArchiveDone   = errors.New("archive scan finished")
	errFileArchiveSize   = errors.New("archive over the read limit")
	errFileZipIncomplete = errors.New("truncated or incomplete zip")
)

// fileArchiveCompressed는 한 줄로 풀어 읽는 압축 형식이다. 7z, rar, lz4는 형식만 알린다.
var fileArchiveCompressed = map[string]bool{"gzip": true, "zstd": true, "xz": true, "bzip2": true}

type fileArchiveEntry struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// fileArchiveStats는 한 번 훑으며 모은 값이다.
type fileArchiveStats struct {
	format       string
	entries      int64
	bytes        int64
	top          []fileArchiveEntry
	encrypted    int
	truncated    bool
	truncEntries int64
	truncBytes   int64
	atLeast      bool
	// stream이면 tar가 아닌 압축 stream 하나라 항목이 없다. decompressed는 풀린 바이트 수다.
	stream       bool
	decompressed int64
	// sizesKnown가 false이면 항목 수만 안다(zip 목록이 상한보다 큼).
	sizesKnown bool
}

func (stats *fileArchiveStats) add(name string, size int64) {
	stats.entries++
	if size < 0 {
		size = 0
	}
	if stats.bytes > math.MaxInt64-size {
		stats.bytes = math.MaxInt64
	} else {
		stats.bytes += size
	}
	if size == 0 {
		return
	}
	if len(stats.top) == fileArchiveTopCount && size <= stats.top[len(stats.top)-1].Size {
		return
	}
	if len(name) > fileArchiveNameKeep {
		name = strings.ToValidUTF8(name[:fileArchiveNameKeep], "")
	}
	at, _ := slices.BinarySearchFunc(stats.top, size, func(entry fileArchiveEntry, size int64) int {
		if entry.Size > size {
			return -1
		}
		return 1
	})
	stats.top = slices.Insert(stats.top, at, fileArchiveEntry{Name: name, Size: size})
	if len(stats.top) > fileArchiveTopCount {
		stats.top = stats.top[:fileArchiveTopCount]
	}
}

var fileArchiveInspector = fileInspector{
	Name:    "archive",
	Order:   320,
	Applies: fileArchiveApplies,
	Inspect: fileArchiveInspect,
}

func init() { registerFileInspector(fileArchiveInspector) }

func fileArchiveApplies(f *fileFacts) bool {
	switch f.Type {
	case "tar", "zip", "gzip", "zstd", "xz", "bzip2", "7z", "rar", "lz4":
		return true
	}
	return false
}

func fileArchiveInspect(ctx context.Context, f *fileFacts) fileOutput {
	switch f.Type {
	case "7z", "rar", "lz4":
		return fileOutput{
			Metrics:  map[string]any{"archive_format": f.Type},
			Sections: []fileSection{{Title: T("file.archive.title"), Lines: []fileLine{{Label: T("file.archive.label.format"), Value: f.Type}, {Label: T("file.archive.label.content"), Value: T("file.archive.not_read")}}}},
		}
	case "zip":
		return fileArchiveZipInspect(ctx, f)
	}
	return fileArchiveStreamInspect(ctx, f)
}

// fileArchiveNotMeasuredOutput은 값을 재지 못했을 때의 결과다. reason은 size_limit, timeout, stream_limit이다.
func fileArchiveNotMeasuredOutput(f *fileFacts, reason string, metrics map[string]any) fileOutput {
	if metrics == nil {
		metrics = map[string]any{}
	}
	metrics[fileNotMeasuredKey] = []string{"archive: " + reason}
	line := T("file.archive.not_measured_" + reason)
	if reason == "stream_limit" {
		line = T("file.archive.not_measured_stream_limit", fileArchiveSize(uint64(fileArchiveStreamLimit)))
	}
	output := fileOutput{Metrics: metrics, Sections: []fileSection{{Title: T("file.archive.title"), Lines: []fileLine{{Label: T("file.label.not_measured"), Value: line}}}}}
	if reason != "timeout" {
		output.Next = []string{"edc file --full " + cleanShellQuote(f.Path)}
	}
	return output
}

// fileArchivePackNext는 edc pack -l이 목록을 보이는 입력에만 명령을 준다.
func fileArchivePackNext(f *fileFacts) []string {
	return []string{"edc pack -l " + cleanShellQuote(f.Path)}
}

func fileArchiveOutput(f *fileFacts, stats *fileArchiveStats, compressedSize int64) fileOutput {
	metrics := map[string]any{"archive_format": stats.format, "archive_truncated": stats.truncated, "archive_encrypted_entries": stats.encrypted}
	var lines []fileLine
	lines = append(lines, fileLine{Label: T("file.archive.label.format"), Value: stats.format})
	least := ""
	if stats.atLeast {
		least = "≥ "
		metrics["archive_at_least"] = true
	}
	var output fileOutput
	if stats.stream {
		metrics["archive_uncompressed_bytes"] = stats.decompressed
		lines = append(lines, fileLine{Label: T("file.archive.label.size"), Value: least + fileArchiveSize(uint64(stats.decompressed))})
		if compressedSize > 0 && !stats.truncated {
			ratio := math.Round(float64(stats.decompressed)/float64(compressedSize)*100) / 100
			metrics["archive_ratio"] = ratio
			lines = append(lines, fileLine{Label: T("file.archive.label.ratio"), Value: fmt.Sprintf("%s%.2f", least, ratio)})
		}
	} else {
		metrics["archive_entries"] = stats.entries
		lines = append(lines, fileLine{Label: T("file.archive.label.entries"), Value: least + fmt.Sprint(stats.entries)})
		if stats.sizesKnown {
			metrics["archive_uncompressed_bytes"] = stats.bytes
			metrics["archive_top"] = stats.top
			lines = append(lines, fileLine{Label: T("file.archive.label.size"), Value: least + fileArchiveSize(uint64(stats.bytes))})
		}
		if stats.encrypted > 0 {
			lines = append(lines, fileLine{Label: T("file.archive.label.encrypted"), Value: T("file.archive.encrypted", stats.encrypted)})
		}
		for index, entry := range stats.top {
			name := ansi.Truncate(viewSanitize(entry.Name), fileArchiveNameColumns, "…")
			lines = append(lines, fileLine{Label: fmt.Sprintf("#%d", index+1), Value: name + "  " + fileArchiveSize(uint64(entry.Size))})
		}
		output.Next = fileArchivePackNext(f)
	}
	if stats.truncated {
		message := T("file.archive.truncated", stats.truncEntries, stats.truncBytes)
		if stats.stream {
			message = T("file.archive.truncated_stream", stats.truncBytes)
		}
		output.Warnings = append(output.Warnings, message)
	}
	if stats.atLeast {
		metrics[fileNotMeasuredKey] = []string{"archive: stream_limit"}
		lines = append(lines, fileLine{Label: T("file.label.not_measured"), Value: T("file.archive.not_measured_stream_limit", fileArchiveSize(uint64(fileArchiveStreamLimit)))})
		output.Next = append(output.Next, "edc file --full "+cleanShellQuote(f.Path))
	}
	output.Metrics = metrics
	output.Sections = []fileSection{{Title: T("file.archive.title"), Lines: lines}}
	return output
}

// fileArchiveCounter는 풀린 바이트를 세고, 상한을 넘거나 ctx가 끝나면 읽기를 멈춘다. 작은 파일이 거대한 stream으로 풀리는 경우를 막는다.
type fileArchiveCounter struct {
	ctx    context.Context
	reader io.Reader
	count  int64
	limit  int64
}

func (counter *fileArchiveCounter) Read(p []byte) (int, error) {
	if err := counter.ctx.Err(); err != nil {
		return 0, err
	}
	remaining := counter.limit - counter.count
	if remaining <= 0 {
		// 정확히 상한에서 끝난 stream은 "at least"가 아니므로 한 바이트를 더 읽어 끝을 확인한다.
		var probe [1]byte
		n, err := counter.reader.Read(probe[:])
		if n > 0 {
			return 0, errFileArchiveStream
		}
		return 0, err
	}
	if int64(len(p)) > remaining {
		p = p[:remaining]
	}
	n, err := counter.reader.Read(p)
	counter.count += int64(n)
	return n, err
}

func fileArchiveStreamInspect(ctx context.Context, f *fileFacts) fileOutput {
	pipeReader, pipeWriter := io.Pipe()
	var measured bool
	var readErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		measured, readErr = fileReadWhole(ctx, f, fileArchiveReadLimit, func(chunk []byte) error {
			_, err := pipeWriter.Write(chunk)
			return err
		})
		switch {
		case readErr != nil:
			pipeWriter.CloseWithError(readErr)
		case !measured:
			pipeWriter.CloseWithError(errFileArchiveSize)
		default:
			pipeWriter.Close()
		}
	}()
	stats := &fileArchiveStats{format: f.Type, stream: fileArchiveCompressed[f.Type], sizesKnown: true}
	counter := &fileArchiveCounter{ctx: ctx, limit: fileArchiveStreamLimit}
	scanErr := fileArchiveScan(ctx, pipeReader, f, counter, stats)
	pipeReader.CloseWithError(errFileArchiveDone)
	<-done
	switch {
	case errors.Is(scanErr, errFileArchiveSize) && readErr == nil && !measured:
		return fileArchiveNotMeasuredOutput(f, "size_limit", nil)
	case ctx.Err() != nil:
		return fileArchiveNotMeasuredOutput(f, "timeout", nil)
	case readErr != nil && !errors.Is(readErr, errFileArchiveDone):
		return fileOutput{Warnings: []string{T("file.archive.unreadable", readErr)}}
	}
	if errors.Is(scanErr, errFileArchiveStream) {
		stats.atLeast = true
	} else if scanErr != nil {
		stats.truncated = true
		stats.truncEntries, stats.truncBytes = stats.entries, counter.count
	}
	stats.decompressed = counter.count
	var compressedSize int64
	if f.Info != nil && stats.stream && !stats.atLeast {
		compressedSize = f.Info.Size()
		if f.Target != nil {
			compressedSize = f.Target.Size()
		}
	}
	return fileArchiveOutput(f, stats, compressedSize)
}

// fileArchiveScan은 압축을 풀며 tar 항목을 세거나, tar가 아니면 풀린 크기만 센다. stream을 끝까지 정상으로 읽으면 nil이다.
func fileArchiveScan(ctx context.Context, source io.Reader, f *fileFacts, counter *fileArchiveCounter, stats *fileArchiveStats) error {
	if fileArchiveCompressed[f.Type] {
		reader, err := packOpenStream(source, f.Type)
		if err != nil {
			return err
		}
		defer reader.Close()
		counter.reader = reader
		head := make([]byte, 512)
		n, _ := io.ReadFull(counter, head)
		head = head[:n]
		if n == 512 && packEmptyTar(head, counter) {
			stats.format, stats.stream = "tar."+fileArchiveExtension(f.Type), false
			return nil
		}
		if n < 512 || !packTarBlock(head) {
			// 짧게 풀리거나 tar가 아니면 풀린 크기만 센다. 오류는 이어 읽을 때 다시 난다.
			_, err := io.Copy(io.Discard, counter)
			return err
		}
		stats.format, stats.stream = "tar."+fileArchiveExtension(f.Type), false
		return fileArchiveTarEntries(io.MultiReader(bytes.NewReader(head), counter), stats)
	}
	counter.reader = source
	return fileArchiveTarEntries(counter, stats)
}

func fileArchiveExtension(format string) string {
	switch format {
	case "gzip":
		return "gz"
	case "zstd":
		return "zst"
	case "bzip2":
		return "bz2"
	}
	return format
}

func fileArchiveTarEntries(reader io.Reader, stats *fileArchiveStats) error {
	archive := tar.NewReader(reader)
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		stats.add(header.Name, header.Size)
	}
}

// fileArchiveContextReaderAt는 zip 목록을 읽는 동안 ctx를 확인한다.
type fileArchiveContextReaderAt struct {
	ctx    context.Context
	reader io.ReaderAt
}

func (source fileArchiveContextReaderAt) ReadAt(p []byte, offset int64) (int, error) {
	if err := source.ctx.Err(); err != nil {
		return 0, err
	}
	return source.reader.ReadAt(p, offset)
}

// fileZipDirectory는 끝 기록이 가리키는 중앙 디렉터리다.
type fileZipDirectory struct {
	entries, size, offset uint64
}

// fileZipFindDirectory는 파일 끝의 기록에서 중앙 디렉터리의 위치를 읽는다. 선언된 값으로는 아무것도 할당하지 않는다.
func fileZipFindDirectory(file io.ReaderAt, size int64) (fileZipDirectory, error) {
	window := min(size, fileZipEndWindow)
	tail := make([]byte, window)
	if _, err := file.ReadAt(tail, size-window); err != nil && !errors.Is(err, io.EOF) {
		return fileZipDirectory{}, err
	}
	var end = -1
	for index := len(tail) - fileZipEndSize; index >= 0; index-- {
		if !bytes.Equal(tail[index:index+4], []byte("PK\x05\x06")) {
			continue
		}
		if index+fileZipEndSize+int(binary.LittleEndian.Uint16(tail[index+20:])) <= len(tail) {
			end = index
			break
		}
	}
	if end < 0 {
		return fileZipDirectory{}, errFileZipIncomplete
	}
	directory := fileZipDirectory{
		entries: uint64(binary.LittleEndian.Uint16(tail[end+10:])),
		size:    uint64(binary.LittleEndian.Uint32(tail[end+12:])),
		offset:  uint64(binary.LittleEndian.Uint32(tail[end+16:])),
	}
	recordAt := uint64(size) - uint64(len(tail)) + uint64(end)
	if end >= 20 && bytes.Equal(tail[end-20:end-16], []byte("PK\x06\x07")) {
		zip64At := binary.LittleEndian.Uint64(tail[end-12:])
		record := make([]byte, 56)
		if zip64At > uint64(size)-56 || uint64(size) < 56 {
			return fileZipDirectory{}, errFileZipIncomplete
		}
		if _, err := file.ReadAt(record, int64(zip64At)); err != nil || !bytes.Equal(record[:4], []byte("PK\x06\x06")) {
			return fileZipDirectory{}, errFileZipIncomplete
		}
		directory = fileZipDirectory{
			entries: binary.LittleEndian.Uint64(record[32:]),
			size:    binary.LittleEndian.Uint64(record[40:]),
			offset:  binary.LittleEndian.Uint64(record[48:]),
		}
		recordAt = zip64At
	}
	// 앞에 데이터가 붙은 zip이 있어 offset은 끝 기록 앞 목록 길이만큼 남기면 받는다. 목록은 끝 기록 앞에 들어가야 한다.
	if directory.size > recordAt || directory.offset > recordAt-directory.size {
		return fileZipDirectory{}, errFileZipIncomplete
	}
	return directory, nil
}

func fileArchiveZipInspect(ctx context.Context, f *fileFacts) fileOutput {
	file, err := fileOpenRegular(f)
	if err != nil {
		return fileOutput{Warnings: []string{T("file.archive.unreadable", err)}}
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return fileOutput{Warnings: []string{T("file.archive.unreadable", err)}}
	}
	size := info.Size()
	limit := fileArchiveReadLimit
	if limit <= 0 {
		limit = fileWholeLimit
	}
	if size > limit && !f.Full {
		return fileArchiveNotMeasuredOutput(f, "size_limit", nil)
	}
	source := fileArchiveContextReaderAt{ctx: ctx, reader: file}
	stats := &fileArchiveStats{format: "zip", sizesKnown: true}
	directory, err := fileZipFindDirectory(source, size)
	switch {
	case ctx.Err() != nil:
		return fileArchiveNotMeasuredOutput(f, "timeout", nil)
	case errors.Is(err, errFileZipIncomplete):
		return fileOutput{Metrics: map[string]any{"archive_format": "zip", "archive_truncated": true}, Warnings: []string{T("file.archive.zip_incomplete")}}
	case err != nil:
		return fileOutput{Warnings: []string{T("file.archive.unreadable", err)}}
	}
	if directory.size > uint64(fileArchiveZipDirectoryLimit) {
		stats.entries, stats.sizesKnown = int64(directory.entries), false
		output := fileArchiveOutput(f, stats, 0)
		output.Metrics[fileNotMeasuredKey] = []string{"archive: size_limit"}
		output.Sections[0].Lines = append(output.Sections[0].Lines, fileLine{Label: T("file.label.not_measured"), Value: T("file.archive.zip_directory_large", fileArchiveSize(uint64(fileArchiveZipDirectoryLimit)))})
		return output
	}
	archive, err := zip.NewReader(io.NewSectionReader(source, 0, size), size)
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		if ctx.Err() != nil {
			return fileArchiveNotMeasuredOutput(f, "timeout", nil)
		}
		return fileOutput{Metrics: map[string]any{"archive_format": "zip", "archive_truncated": true}, Warnings: []string{T("file.archive.zip_incomplete")}}
	}
	for _, entry := range archive.File {
		stats.add(entry.Name, int64(min(entry.UncompressedSize64, math.MaxInt64)))
		if entry.Flags&0x1 != 0 {
			stats.encrypted++
		}
	}
	return fileArchiveOutput(f, stats, 0)
}

// fileArchiveSize는 stat 검사기와 같은 2진 단위(KiB, MiB, GiB)로 크기를 쓴다.
func fileArchiveSize(bytes uint64) string {
	if bytes < 1024 {
		return fmt.Sprintf("%d B", bytes)
	}
	value, unit := float64(bytes), ""
	for _, next := range []string{"KiB", "MiB", "GiB", "TiB", "PiB", "EiB"} {
		value /= 1024
		unit = next
		if value < 1024 {
			break
		}
	}
	return fmt.Sprintf("%.1f %s", value, unit)
}
