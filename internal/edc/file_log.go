package edc

import (
	"bytes"
	"context"
	"errors"
	"io"
	"time"
)

// fileLogGoloopLayout은 goloop 로그의 시각 표기다. grepTimeLayouts에 없다.
const fileLogGoloopLayout = "20060102-15:04:05.999999"

// fileLogProbeBytes는 grepProbeBytes를 int64로 쓴 값이다.
const fileLogProbeBytes int64 = grepProbeBytes

func init() { registerFileInspector(fileLogInspector()) }

func fileLogInspector() fileInspector {
	return fileInspector{
		Name:    "log",
		Order:   340,
		Applies: func(f *fileFacts) bool { return f.Type == "text" && len(f.Head) > 0 },
		Inspect: fileLogInspect,
	}
}

func fileLogInspect(ctx context.Context, f *fileFacts) fileOutput {
	format := grepDetectFormat(f.Head, len(f.Head) < fileHeadBytes)
	if format == viewFormatPlain || ctx.Err() != nil {
		return fileOutput{}
	}
	file, err := fileOpenRegular(f)
	if err != nil {
		return fileOutput{}
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return fileOutput{}
	}
	filter := newGrepFilter(format, nil, f.Src.Now())
	lineTime := fileLogLineTime(format)
	timeOf := lineTime
	if timeOf == nil {
		timeOf = func(line []byte) (time.Time, bool) { return filter.timeOf(filter.track(line)) }
	}
	var first, last time.Time
	var ordered bool
	switch {
	case info.Size() <= fileLogProbeBytes:
		first, last, ordered = fileLogScan(file, info.Size(), timeOf)
	case lineTime == nil:
		first, last, _, ordered = filter.bounds(file, info.Size())
		if !ordered && !first.IsZero() {
			// bounds는 역행을 만난 자리에서 멈추므로 마지막 시각은 따로 파일 끝에서 읽는다.
			probe := *filter
			probe.event = grepEvent{}
			if tail, ok := probe.lastTime(file, info.Size()); ok {
				last = tail
			}
		}
	default:
		first, last, ordered = fileLogProbe(ctx, file, info.Size(), lineTime)
	}
	if first.IsZero() {
		return fileOutput{}
	}

	lines := []fileLine{
		{T("file.log.format"), string(format)},
		{T("file.log.first"), first.Format(time.RFC3339)},
		{T("file.log.last"), last.Format(time.RFC3339)},
	}
	if !ordered {
		lines = append(lines, fileLine{T("file.log.order"), T("file.log.unordered")})
	}
	return fileOutput{
		Metrics: map[string]any{
			"log_format":  string(format),
			"log_first":   first.Format(time.RFC3339),
			"log_last":    last.Format(time.RFC3339),
			"log_ordered": ordered,
		},
		Sections: []fileSection{{Title: T("file.log.title"), Lines: lines}},
		Next:     []string{"edc view " + cleanShellQuote(f.Path)},
	}
}

// fileLogScan은 bounds가 찍는 자리보다 작은 파일을 줄마다 읽는다. 작은 파일은 찍은 자리가 마지막 줄에 걸려 순서가 아니라고
// 잘못 나오기 때문이다. 순서는 bounds와 같이 grepTolerance 안의 역행을 허용한다.
func fileLogScan(file io.ReaderAt, size int64, timeOf func([]byte) (time.Time, bool)) (first, last time.Time, ordered bool) {
	buffer := make([]byte, size)
	count, err := file.ReadAt(buffer, 0)
	if err != nil && err != io.EOF {
		return time.Time{}, time.Time{}, false
	}
	ordered = true
	var previous time.Time
	for _, line := range splitLogLines(buffer[:count]) {
		at, ok := timeOf(line)
		if !ok {
			continue
		}
		if first.IsZero() {
			first = at
		} else if at.Before(previous.Add(-grepTolerance)) {
			ordered = false
		}
		previous, last = at, at
	}
	return first, last, ordered
}

func splitLogLines(data []byte) [][]byte {
	var lines [][]byte
	for len(data) > 0 {
		end := 0
		for end < len(data) && data[end] != '\n' {
			end++
		}
		lines = append(lines, data[:end])
		if end == len(data) {
			break
		}
		data = data[end+1:]
	}
	return lines
}

// fileLogLineTime은 grepFilter가 시각을 꺼내지 못하는 형식(syslog, goloop)의 줄 하나에서 시각을 읽는 함수다. 나머지 형식은 nil이다.
// syslog 표기는 연도가 없어 grepTimeParser가 now의 연도를 쓴다.
func fileLogLineTime(format viewFormat) func([]byte) (time.Time, bool) {
	switch format {
	case viewFormatSyslog:
		parser := grepTimeParser{now: time.Now()}
		return func(line []byte) (time.Time, bool) {
			var parsed viewLine
			if !viewParseSyslog(string(line), &parsed) {
				return time.Time{}, false
			}
			return parser.parse([]byte(parsed.time))
		}
	case viewFormatGoloop:
		return func(line []byte) (time.Time, bool) {
			var parsed viewLine
			if !viewParseGoloop(string(line), &parsed) {
				return time.Time{}, false
			}
			at, err := time.ParseInLocation(fileLogGoloopLayout, parsed.time, time.Local)
			return at, err == nil
		}
	}
	return nil
}

// fileLogProbe는 filter.bounds와 같은 규칙으로 grepOrderProbes 자리를 찍는다. 자리마다 fileLogProbeBytes를 읽어 첫 줄을 건너뛰고
// 시각이 있는 첫 줄을 쓰며, 마지막 자리는 파일 끝이다.
func fileLogProbe(ctx context.Context, file io.ReaderAt, size int64, timeOf func([]byte) (time.Time, bool)) (first, last time.Time, ordered bool) {
	var previous time.Time
	for index := 0; index < grepOrderProbes; index++ {
		if ctx.Err() != nil {
			return first, previous, false
		}
		offset := size * int64(index) / int64(grepOrderProbes-1)
		at, ok := fileLogProbeAt(file, size, offset, index == grepOrderProbes-1, timeOf)
		if !ok || (index > 0 && at.Before(previous.Add(-grepTolerance))) {
			// 여기서 멈추면 마지막 시각이 중간 표본의 것이 되므로, 마지막 시각은 파일 끝에서 따로 읽는다.
			if tail, tailOK := fileLogProbeAt(file, size, size, true, timeOf); tailOK && !first.IsZero() {
				previous = tail
			}
			return first, previous, false
		}
		if index == 0 {
			first = at
		}
		previous = at
	}
	return first, previous, true
}

func fileLogProbeAt(file io.ReaderAt, size, offset int64, tail bool, timeOf func([]byte) (time.Time, bool)) (time.Time, bool) {
	if tail {
		offset = size - fileLogProbeBytes
		if offset < 0 {
			offset = 0
		}
	}
	length := size - offset
	if length > fileLogProbeBytes {
		length = fileLogProbeBytes
	}
	buffer := make([]byte, length)
	count, err := file.ReadAt(buffer, offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return time.Time{}, false
	}
	buffer = buffer[:count]
	if offset > 0 {
		newline := bytes.IndexByte(buffer, '\n')
		if newline < 0 {
			return time.Time{}, false
		}
		buffer = buffer[newline+1:]
	}
	lines := splitLogLines(buffer)
	// 읽은 조각의 마지막 줄은 잘렸을 수 있어, 파일 끝이 아니면 믿지 않는다.
	if !tail && len(lines) > 0 {
		lines = lines[:len(lines)-1]
	}
	if tail {
		for index := len(lines) - 1; index >= 0; index-- {
			if at, ok := timeOf(lines[index]); ok {
				return at, true
			}
		}
		return time.Time{}, false
	}
	for _, line := range lines {
		if at, ok := timeOf(line); ok {
			return at, true
		}
	}
	return time.Time{}, false
}
