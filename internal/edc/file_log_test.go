package edc

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func fileLogRun(t *testing.T, content, name string) Result {
	t.Helper()
	fileTestInspectors(t, fileLogInspector())
	path := fileTestWrite(t, t.TempDir(), name, []byte(content))
	_, report := fileTestJSON(t, nil, path)
	return fileTestOne(t, report)
}

// fileLogLines는 한 줄을 count번 만들어 이어 붙인다. line은 0부터 센 번호를 받는다.
func fileLogLines(count int, line func(int) string) string {
	var builder strings.Builder
	for index := 0; index < count; index++ {
		builder.WriteString(line(index))
		builder.WriteByte('\n')
	}
	return builder.String()
}

var fileLogBase = time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC)

func fileLogWantTimes(t *testing.T, result Result, first, last string, ordered bool) {
	t.Helper()
	if result.Metrics["log_first"] != first || result.Metrics["log_last"] != last || result.Metrics["log_ordered"] != ordered {
		t.Fatalf("log metrics: %+v (want %s .. %s ordered %v)", result.Metrics, first, last, ordered)
	}
	if result.Next != "edc view" && !strings.HasPrefix(result.Next, "edc view ") {
		t.Fatalf("next: %q", result.Next)
	}
}

func TestFileLogJSONLines(t *testing.T) {
	content := fileLogLines(3000, func(index int) string {
		at := fileLogBase.Add(time.Duration(index) * time.Second).Format(time.RFC3339)
		return fmt.Sprintf(`{"time":"%s","level":"info","msg":"request handled number %d"}`, at, index)
	})
	result := fileLogRun(t, content, "app.log")
	if result.Metrics["log_format"] != "json" {
		t.Fatalf("format: %+v", result.Metrics)
	}
	fileLogWantTimes(t, result, "2026-03-04T10:00:00Z", fileLogBase.Add(2999*time.Second).Format(time.RFC3339), true)
}

func TestFileLogAccessLog(t *testing.T) {
	content := fileLogLines(2000, func(index int) string {
		at := fileLogBase.Add(time.Duration(index) * time.Second).Format("02/Jan/2006:15:04:05 -0700")
		return fmt.Sprintf(`10.0.0.1 - - [%s] "GET /items/%d HTTP/1.1" 200 512 "-" "curl/8"`, at, index)
	})
	result := fileLogRun(t, content, "access.log")
	if result.Metrics["log_format"] != "access" {
		t.Fatalf("format: %+v", result.Metrics)
	}
	fileLogWantTimes(t, result, "2026-03-04T10:00:00Z", fileLogBase.Add(1999*time.Second).Format(time.RFC3339), true)
}

func TestFileLogSyslog(t *testing.T) {
	content := fileLogLines(2000, func(index int) string {
		at := fileLogBase.Add(time.Duration(index) * time.Second).Format("Jan _2 15:04:05")
		return fmt.Sprintf("%s host sshd[%d]: Accepted publickey for deploy from 10.0.0.%d", at, 1000+index, index%250)
	})
	result := fileLogRun(t, content, "syslog")
	if result.Metrics["log_format"] != "syslog" {
		t.Fatalf("format: %+v", result.Metrics)
	}
	first, _ := result.Metrics["log_first"].(string)
	if !strings.Contains(first, "-03-04T10:00:00") {
		t.Fatalf("first: %+v", result.Metrics)
	}
}

func TestFileLogSmallFileUsesEveryLine(t *testing.T) {
	content := "2026-03-04 10:00:00 INFO start\n2026-03-04 10:00:05 INFO middle\n2026-03-04 10:00:09 INFO stop\n"
	result := fileLogRun(t, content, "tiny.log")
	if result.Metrics["log_ordered"] != true || result.Metrics["log_first"] == nil || result.Metrics["log_last"] == nil {
		t.Fatalf("small file: %+v", result.Metrics)
	}
	first, _ := result.Metrics["log_first"].(string)
	last, _ := result.Metrics["log_last"].(string)
	if !strings.Contains(first, "10:00:00") || !strings.Contains(last, "10:00:09") {
		t.Fatalf("first %s last %s", first, last)
	}
}

func TestFileLogUnorderedFileKeepsTimesAndSaysSo(t *testing.T) {
	content := fileLogLines(3000, func(index int) string {
		offset := index
		if index >= 1500 {
			offset = index - 1500
		}
		at := fileLogBase.Add(time.Duration(offset) * time.Minute).Format(time.RFC3339)
		return fmt.Sprintf(`{"time":"%s","level":"info","msg":"line %d"}`, at, index)
	})
	result := fileLogRun(t, content, "joined.log")
	if result.Metrics["log_ordered"] != false || result.Metrics["log_first"] == nil || result.Metrics["log_last"] == nil {
		t.Fatalf("unordered: %+v", result.Metrics)
	}
	terminal := fileTestInspectorsTerminal(t, content, "joined2.log")
	if !strings.Contains(terminal, "not in time order") {
		t.Fatalf("terminal output lacks the order note:\n%s", terminal)
	}
}

func fileTestInspectorsTerminal(t *testing.T, content, name string) string {
	t.Helper()
	fileTestInspectors(t, fileLogInspector())
	path := fileTestWrite(t, t.TempDir(), name, []byte(content))
	_, output := fileTestTerminal(t, nil, path)
	return output
}

func TestFileLogTextWithoutTimestampsAddsNothing(t *testing.T) {
	content := fileLogLines(500, func(index int) string { return fmt.Sprintf("just a note number %d without any clock", index) })
	result := fileLogRun(t, content, "notes.txt")
	for key := range result.Metrics {
		if strings.HasPrefix(key, "log_") {
			t.Fatalf("unexpected metric %s: %+v", key, result.Metrics)
		}
	}
	if result.Next != "" {
		t.Fatalf("next: %q", result.Next)
	}
}

func TestFileLogIgnoresNonText(t *testing.T) {
	result := fileLogRun(t, "\x89PNG\r\n\x1a\n"+strings.Repeat("x", 100), "image.png")
	for key := range result.Metrics {
		if strings.HasPrefix(key, "log_") {
			t.Fatalf("unexpected metric %s", key)
		}
	}
}

func TestFileLogGoloop(t *testing.T) {
	content := fileLogLines(2000, func(index int) string {
		at := fileLogBase.Add(time.Duration(index) * time.Second).Format("20060102-15:04:05.000000")
		return fmt.Sprintf("D|%s|c248|1|CS|syncer.go:210 block %d", at, index)
	})
	result := fileLogRun(t, content, "goloop.log")
	if result.Metrics["log_format"] != "goloop" || result.Metrics["log_ordered"] != true || result.Metrics["log_first"] == nil {
		t.Fatalf("goloop: %+v", result.Metrics)
	}
}

// 대형 파일의 중간에서 시간이 되돌아가도 마지막 시각은 파일 끝의 시각이어야 한다.
func fileLogReversedMiddle(index int, line func(at string, index int) string, layout string) string {
	offset := index
	if index >= 1000 && index < 1100 {
		offset = index - 900
	}
	return line(fileLogBase.Add(time.Duration(offset)*time.Minute).Format(layout), index)
}

func TestFileLogUnorderedSyslogReportsTheRealLastTime(t *testing.T) {
	content := fileLogLines(3000, func(index int) string {
		return fileLogReversedMiddle(index, func(at string, index int) string {
			return fmt.Sprintf("%s host sshd[%d]: Accepted publickey for deploy from 10.0.0.1", at, index)
		}, "Jan _2 15:04:05")
	})
	result := fileLogRun(t, content, "syslog")
	want := fileLogBase.Add(2999 * time.Minute).Format("01-02T15:04:05")
	last, _ := result.Metrics["log_last"].(string)
	if result.Metrics["log_ordered"] != false || !strings.Contains(last, want) {
		t.Fatalf("unordered syslog: %+v (last should end with %s)", result.Metrics, want)
	}
}

func TestFileLogUnorderedJSONReportsTheRealLastTime(t *testing.T) {
	content := fileLogLines(3000, func(index int) string {
		return fileLogReversedMiddle(index, func(at string, index int) string {
			return fmt.Sprintf(`{"time":"%s","level":"info","msg":"line %d"}`, at, index)
		}, time.RFC3339)
	})
	result := fileLogRun(t, content, "app.log")
	want := fileLogBase.Add(2999 * time.Minute).Format(time.RFC3339)
	if result.Metrics["log_ordered"] != false || result.Metrics["log_last"] != want {
		t.Fatalf("unordered json: %+v (want last %s)", result.Metrics, want)
	}
}

func TestFileLogProbeWithoutTimestampKeepsTheTailTime(t *testing.T) {
	content := fileLogLines(3000, func(index int) string {
		if index >= 1100 && index < 2200 {
			return fmt.Sprintf("    continuation without a clock %d", index)
		}
		at := fileLogBase.Add(time.Duration(index) * time.Second).Format("Jan _2 15:04:05")
		return fmt.Sprintf("%s host sshd[%d]: Accepted publickey for deploy from 10.0.0.1", at, index)
	})
	result := fileLogRun(t, content, "syslog")
	last, _ := result.Metrics["log_last"].(string)
	if !strings.Contains(last, "T10:49:59") {
		t.Fatalf("last must come from the end of the file: %+v", result.Metrics)
	}
}
