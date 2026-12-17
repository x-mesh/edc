package edc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

var eventsTestNow = time.Date(2026, 10, 12, 12, 0, 0, 0, time.UTC)

func eventsResultByID(t *testing.T, results []Result, id string) Result {
	t.Helper()
	for _, result := range results {
		if result.Probe == "events."+id {
			return result
		}
	}
	t.Fatalf("events.%s가 없다", id)
	return Result{}
}

func eventsEvidenceValue(result Result, label string) string {
	for _, evidence := range result.Evidence {
		if evidence.Label == T(label) {
			return evidence.Value
		}
	}
	return ""
}

// journalLine은 journalctl -o json 한 줄을 만든다. at은 eventsTestNow에서 거꾸로 잰 시각이다.
func journalLine(boot string, ago, monotonic time.Duration, transport, messageID, unit, message string) string {
	realtime := eventsTestNow.Add(-ago).UnixMicro()
	return fmt.Sprintf(`{"__REALTIME_TIMESTAMP":"%d","__MONOTONIC_TIMESTAMP":"%d","_BOOT_ID":%q,"_TRANSPORT":%q,"MESSAGE_ID":%q,"UNIT":%q,"MESSAGE":%q}`,
		realtime, monotonic.Microseconds(), boot, transport, messageID, unit, message)
}

func kernelJournalLine(ago time.Duration, message string) string {
	return journalLine("boot1", ago, 24*time.Hour-ago, "kernel", "", "", message)
}

func eventsTestSources(journal string, journalErr error, kmsg []string, kmsgErr error) eventsSources {
	return eventsSources{
		now:  eventsTestNow,
		boot: eventsTestNow.Add(-24 * time.Hour),
		kmsg: func(context.Context) ([]string, error) { return kmsg, kmsgErr },
		journal: func(context.Context, time.Time) (io.Reader, []string, error) {
			if journalErr != nil {
				return nil, nil, journalErr
			}
			return strings.NewReader(journal), nil, nil
		},
	}
}

func evaluateEventsFixture(sources eventsSources) []Result {
	return evaluateEvents(collectEventsFacts(context.Background(), sources, 6*time.Hour))
}

// eventsKernelCases는 실제 커널 줄과 그 줄에서 읽어야 하는 신호다. 빈 kind는 신호가 아닌 줄이다.
var eventsKernelCases = []struct {
	message, kind, brief string
}{
	{"Out of memory: Killed process 4242 (java) total-vm:8123456kB, anon-rss:4012345kB, file-rss:0kB, shmem-rss:0kB, UID:1000 pgtables:9000kB oom_score_adj:0", eventsOOM, "java pid=4242 cgroup=?"},
	{"Memory cgroup out of memory: Killed process 777 (node) total-vm:1234kB, anon-rss:512kB", eventsOOM, "node pid=777 cgroup=?"},
	// 4.x 커널은 Kill process로 쓴다.
	{"Out of memory: Kill process 99 (mysqld) score 901 or sacrifice child", eventsOOM, "mysqld pid=99 cgroup=?"},
	{"nginx[1234]: segfault at 0 ip 000055d5c0a1b2c3 sp 00007ffd2b3c4d50 error 4 in nginx[55d5c0a00000+100000] likely on CPU 3 (core 3, socket 0)", eventsSegfault, "nginx pid=1234 segfault"},
	{"traps: python3[5678] general protection fault ip:7f1e2d3c4b5a sp:7ffc1a2b3c4d error:0 in libc.so.6[7f1e2d200000+195000]", eventsSegfault, "python3 pid=5678 general protection"},
	{"blk_update_request: I/O error, dev sda, sector 2048 op 0x0:(READ) flags 0x0 phys_seg 1 prio class 0", eventsDiskIO, "dev=sda"},
	{"I/O error, dev nvme0n1, sector 123456 op 0x1:(WRITE) flags 0x800 phys_seg 1 prio class 2", eventsDiskIO, "dev=nvme0n1"},
	{"Buffer I/O error on dev sdb1, logical block 0, async page read", eventsDiskIO, "dev=sdb1"},
	{"critical medium error, dev sdc, sector 99 op 0x0:(READ) flags 0x0 phys_seg 1 prio class 0", eventsDiskIO, "dev=sdc"},
	{"XFS (dm-2): metadata I/O error in \"xfs_trans_read_buf_map\" at daddr 0x2 len 1 error 5", eventsDiskIO, "dev=dm-2"},
	{"EXT4-fs (sda1): Remounting filesystem read-only", eventsFSReadonly, "dev=sda1"},
	{"BTRFS info (device sdd1): forced readonly", eventsFSReadonly, "dev=sdd1"},
	{"XFS (sdb1): Log I/O Error Detected. Shutting down filesystem", "", ""},
	{"XFS (sdb2): Filesystem has been shut down due to log error (0x2).", eventsFSReadonly, "dev=sdb2"},
	{"e1000e 0000:00:1f.6 eno1: NIC Link is Down", eventsLink, "eno1 down"},
	{"igb 0000:01:00.0 eth1: igb: eth1 NIC Link is Up 1000 Mbps Full Duplex, Flow Control: RX/TX", eventsLink, "eth1 up"},
	{"r8169 0000:02:00.0 enp2s0: Link is Down", eventsLink, "enp2s0 down"},
	// tg3는 상태를 소문자로 쓴다. 20.20.0.11의 em3가 이 줄로 내려갔는데 events.link가 놓쳤다.
	{"tg3 0000:19:00.0 em3: Link is down", eventsLink, "em3 down"},
	{"tg3 0000:19:00.0 em3: Link is up at 100 Mbps, full duplex", eventsLink, "em3 up"},
	{"IPv6: ADDRCONF(NETDEV_CHANGE): ens3: link becomes ready", eventsLink, "ens3 up"},
	{"INFO: task kworker/u8:3:1234 blocked for more than 122 seconds.", eventsHungTask, "kworker/u8:3 pid=1234 122s"},
	{"INFO: task java:4242 blocked for more than 120 seconds.", eventsHungTask, "java pid=4242 120s"},
	{"watchdog: BUG: soft lockup - CPU#3 stuck for 23s! [java:4242]", eventsLockup, "soft lockup cpu=3 23s java pid=4242"},
	{"NMI watchdog: Watchdog detected hard LOCKUP on cpu 2", eventsLockup, "hard lockup cpu=2"},
	{"rcu: INFO: rcu_sched detected stalls on CPUs/tasks:", eventsLockup, "rcu_sched stall"},
	{"INFO: rcu_preempt self-detected stall on CPU", eventsLockup, "rcu_preempt stall"},
	{"BUG: workqueue lockup - pool cpus=1 node=0 flags=0x0 nice=0 stuck for 35s!", eventsLockup, "workqueue lockup cpus=1"},
	{"BUG: unable to handle kernel NULL pointer dereference at 0000000000000010", eventsOops, "BUG: unable to handle kernel NULL pointer dereference"},
	{"BUG: unable to handle page fault for address: ffffffffc0a1b2c3", eventsOops, "BUG: unable to handle page fault"},
	{"kernel BUG at mm/slub.c:1234!", eventsOops, "kernel BUG at mm/slub.c:1234!"},
	{"Oops: 0002 [#1] SMP PTI", eventsOops, "Oops"},
	{"Kernel panic - not syncing: Fatal exception", eventsOops, "Kernel panic"},
	{"general protection fault, probably for non-canonical address 0xdead000000000100: 0000 [#1] SMP NOPTI", eventsOops, "general protection fault"},
	{"WARNING: CPU: 2 PID: 345 at drivers/net/ethernet/intel/igb/igb_main.c:1234 igb_poll+0x12/0x34 [igb]", eventsOops, "WARNING at drivers/net/ethernet/intel/igb/igb_main.c:1234 pid=345"},
	{"Call Trace:", "", ""},
	{"RIP: 0010:igb_poll+0x12/0x34 [igb]", "", ""},
	{"systemd-journald[300]: Received SIGTERM", "", ""},
	{"audit: type=1400 audit(1700000000.123:45): apparmor=\"DENIED\"", "", ""},
}

func TestEventsKernelMatchersReadRealLines(t *testing.T) {
	for _, test := range eventsKernelCases {
		signals := matchKernelLines([]kernelLine{{Time: eventsTestNow, Message: test.message}})
		if test.kind == "" {
			if len(signals) != 0 {
				t.Errorf("%q를 신호로 읽었다: %+v", test.message, signals)
			}
			continue
		}
		if len(signals) != 1 || signals[0].Kind != test.kind || signals[0].Brief != test.brief {
			t.Errorf("%q = %+v, want %s %q", test.message, signals, test.kind, test.brief)
		}
	}
}

// 키워드가 패턴의 고정 글자를 빠뜨리면 그 신호가 조용히 사라진다. 패턴마다 그 패턴에 맞는 실제 줄이 있고, 그 줄이 키워드 검사를 지나야 한다.
func TestEventsKernelKeywordsCoverEveryPattern(t *testing.T) {
	patterns := []*regexp.Regexp{eventsOOMKilled, eventsSegfaultLine, eventsGPFault, eventsHungTaskLine, eventsSoftLockup, eventsHardLockup,
		eventsRCUStall, eventsWorkqueueLockup, eventsKernelWarning, eventsLinkNIC, eventsLinkPlain, eventsLinkReady}
	patterns = append(append(append(patterns, eventsDiskErrors...), eventsReadonly...), eventsOopsLines...)
	for _, pattern := range patterns {
		matched := false
		for _, test := range eventsKernelCases {
			if !pattern.MatchString(test.message) {
				continue
			}
			matched = true
			if !eventsKernelCandidate(test.message) {
				t.Errorf("%q는 %s에 맞지만 키워드 검사에서 빠진다", test.message, pattern)
			}
		}
		if !matched {
			t.Errorf("%s에 맞는 줄이 eventsKernelCases에 없다", pattern)
		}
	}
}

func TestEventsOOMPairsTheCgroupByPID(t *testing.T) {
	lines := []kernelLine{
		{Time: eventsTestNow, Message: "oom-kill:constraint=CONSTRAINT_MEMCG,nodemask=(null),cpuset=/,mems_allowed=0,oom_memcg=/system.slice/app.service,task_memcg=/system.slice/app.service,task=java,pid=4242,uid=1000"},
		{Time: eventsTestNow, Message: "Memory cgroup out of memory: Killed process 4242 (java) total-vm:8123456kB"},
		// oom-kill 줄이 빠진 kill은 cgroup을 모른다고 적는다.
		{Time: eventsTestNow, Message: "Out of memory: Killed process 31 (cron) total-vm:1kB"},
	}
	signals := matchKernelLines(lines)
	if len(signals) != 2 {
		t.Fatalf("signals = %+v", signals)
	}
	if signals[0].Brief != "java pid=4242 cgroup=/system.slice/app.service" || signals[1].Brief != "cron pid=31 cgroup=?" {
		t.Fatalf("briefs = %q, %q", signals[0].Brief, signals[1].Brief)
	}
}

func TestParseKmsgRecord(t *testing.T) {
	record, ok := parseKmsgRecord("3,1234,5678901,-,caller=T42;EXT4-fs (sda1): Remounting filesystem read-only\n SUBSYSTEM=block\n DEVICE=b8:1\n")
	if !ok || record.Priority != 3 || record.Sequence != 1234 || record.Micros != 5678901 || record.Message != "EXT4-fs (sda1): Remounting filesystem read-only" {
		t.Fatalf("record = %+v, %v", record, ok)
	}
	for _, bad := range []string{
		"",
		" SUBSYSTEM=block",
		"6,1,2,-",
		"6,1,abc,-;message",
		"x,1,2,-;message",
		"6,1;message",
		"6,1,-5,-;message",
	} {
		if record, ok := parseKmsgRecord(bad); ok {
			t.Errorf("%q를 읽었다: %+v", bad, record)
		}
	}
}

func TestParseJournalLineDecodesByteArrayMessages(t *testing.T) {
	entry, ok := parseJournalLine([]byte(`{"__REALTIME_TIMESTAMP":"1760270400000000","__MONOTONIC_TIMESTAMP":"5000000","_BOOT_ID":"abc","_TRANSPORT":"kernel","MESSAGE":[73,47,79,32,101,114,114,111,114,255]}`))
	if !ok || entry.Realtime != 1760270400000000 || entry.Monotonic != 5000000 || entry.Boot != "abc" || entry.Transport != "kernel" || !strings.HasPrefix(entry.Message, "I/O error") {
		t.Fatalf("entry = %+v, %v", entry, ok)
	}
	entry, ok = parseJournalLine([]byte(`{"__REALTIME_TIMESTAMP":"1","__MONOTONIC_TIMESTAMP":"2","UNIT":["a.service","b.service"],"MESSAGE":null}`))
	if !ok || entry.Unit != "a.service" || entry.Message != "" {
		t.Fatalf("entry = %+v, %v", entry, ok)
	}
	for _, bad := range []string{`not json`, `{"MESSAGE":"x"}`, `{"__REALTIME_TIMESTAMP":"x","__MONOTONIC_TIMESTAMP":"1"}`, `{"__REALTIME_TIMESTAMP":"1"}`} {
		if entry, ok := parseJournalLine([]byte(bad)); ok {
			t.Errorf("%q를 읽었다: %+v", bad, entry)
		}
	}
}

func TestReadJournalEntriesStopsAtTheLimits(t *testing.T) {
	line := kernelJournalLine(time.Hour, "hello") + "\n"
	entries, truncated, err := readJournalEntries(strings.NewReader(line+line), eventsJournalLimit)
	if err != nil || truncated || len(entries) != 2 {
		t.Fatalf("entries = %d, truncated = %v, err = %v", len(entries), truncated, err)
	}
	entries, truncated, err = readJournalEntries(strings.NewReader(strings.Repeat(line, 10)), int64(len(line)*3+5))
	if err != nil || !truncated || len(entries) != 3 {
		t.Fatalf("limit: entries = %d, truncated = %v, err = %v", len(entries), truncated, err)
	}
	long := `{"MESSAGE":"` + strings.Repeat("x", eventsJournalLineLimit) + `"}` + "\n"
	entries, truncated, err = readJournalEntries(strings.NewReader(line+long+line), eventsJournalLimit)
	if err != nil || !truncated || len(entries) != 1 {
		t.Fatalf("long line: entries = %d, truncated = %v, err = %v", len(entries), truncated, err)
	}
}

func TestEventsTruncatedJournalWarnsOnTheWindow(t *testing.T) {
	long := `{"MESSAGE":"` + strings.Repeat("x", eventsJournalLineLimit) + `"}`
	results := evaluateEventsFixture(eventsTestSources(kernelJournalLine(time.Hour, "r8169 eth0: Link is Down")+"\n"+long+"\n", nil, nil, errors.New("unused")))
	window := eventsResultByID(t, results, "window")
	if window.Status != StatusPass || len(window.Warnings) != 1 || !strings.Contains(window.Warnings[0], "journalctl") {
		t.Fatalf("window = %+v", window)
	}
	if link := eventsResultByID(t, results, "link"); link.Status != StatusFail {
		t.Fatalf("link = %+v", link)
	}
}

func TestReadKmsgRecordsEndsOnEAGAINAndSkipsEPIPE(t *testing.T) {
	steps := []struct {
		data string
		err  error
	}{
		{"6,1,10,-;first", nil},
		{"", syscall.EPIPE},
		{"6,3,30,-;third", nil},
		{"", syscall.EAGAIN},
		{"6,4,40,-;never", nil},
	}
	index := 0
	records, err := readKmsgRecords(context.Background(), func(buffer []byte) (int, error) {
		step := steps[index]
		index++
		return copy(buffer, step.data), step.err
	})
	if err != nil || len(records) != 2 || records[1] != "6,3,30,-;third" {
		t.Fatalf("records = %q, err = %v", records, err)
	}

	// 끝없이 EPIPE를 주는 원천도 상한에서 멈춘다.
	calls := 0
	records, err = readKmsgRecords(context.Background(), func([]byte) (int, error) {
		calls++
		return 0, syscall.EPIPE
	})
	if err != nil || len(records) != 0 || calls != eventsKmsgMaxRecords {
		t.Fatalf("records = %d, calls = %d, err = %v", len(records), calls, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := readKmsgRecords(ctx, func([]byte) (int, error) { return 0, nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestEventsFallsBackToKmsgAndFiltersTheWindow(t *testing.T) {
	kmsg := []string{
		// 부팅 뒤 1시간이라 창(최근 6시간)보다 앞이다.
		"6,1,3600000000,-;Out of memory: Killed process 1 (old) total-vm:1kB",
		"3,2,86000000000,-;Out of memory: Killed process 2 (new) total-vm:1kB",
		"bad record",
	}
	results := evaluateEventsFixture(eventsTestSources("", errEventsNoJournal, kmsg, nil))
	oom := eventsResultByID(t, results, "oom")
	if oom.Status != StatusFail || !strings.Contains(oom.Summary, "new pid=2") || strings.Contains(eventsEvidenceValue(oom, "events.evidence.events"), "old") {
		t.Fatalf("oom = %+v", oom)
	}
	if oom.Next != "dmesg -T" {
		t.Fatalf("next = %q", oom.Next)
	}
	for _, id := range []string{"units", "clock"} {
		if result := eventsResultByID(t, results, id); result.Status != StatusSkip || result.Summary != T("events.skip.no_journal") {
			t.Fatalf("%s = %+v", id, result)
		}
	}
	window := eventsResultByID(t, results, "window")
	if window.Status != StatusPass || !strings.Contains(eventsEvidenceValue(window, "events.evidence.source"), "kernel: /dev/kmsg") {
		t.Fatalf("window = %+v", window)
	}
}

func TestEventsPrefersJournalKernelEntries(t *testing.T) {
	journal := strings.Join([]string{
		kernelJournalLine(2*time.Hour, "EXT4-fs (sda1): Remounting filesystem read-only"),
		kernelJournalLine(time.Hour, "blk_update_request: I/O error, dev sda, sector 1 op 0x0:(READ)"),
	}, "\n")
	kmsgRead := false
	sources := eventsTestSources(journal, nil, nil, nil)
	sources.kmsg = func(context.Context) ([]string, error) {
		kmsgRead = true
		return nil, nil
	}
	results := evaluateEventsFixture(sources)
	if kmsgRead {
		t.Fatal("journal에 커널 기록이 있는데 /dev/kmsg도 읽었다")
	}
	window := eventsResultByID(t, results, "window")
	timeline := eventsEvidenceValue(window, "events.evidence.timeline")
	if window.Summary != T("events.window.summary", 2, "6h", "2026-10-12 06:00:00") || strings.Index(timeline, "fs_readonly") > strings.Index(timeline, "disk_io") {
		t.Fatalf("window = %+v", window)
	}
	diskIO := eventsResultByID(t, results, "disk_io")
	if diskIO.Status != StatusFail || diskIO.Next != fmt.Sprintf("journalctl -k --since @%d", eventsTestNow.Add(-6*time.Hour).Unix()) {
		t.Fatalf("disk_io = %+v", diskIO)
	}
	if result := eventsResultByID(t, results, "segfault"); result.Status != StatusPass {
		t.Fatalf("segfault = %+v", result)
	}
}

func TestEventsNeedsRootSkipsInsteadOfPassing(t *testing.T) {
	results := evaluateEventsFixture(eventsTestSources("", errEventsNeedsRoot, nil, errEventsNeedsRoot))
	if len(results) != 13 || results[0].Probe != "events.window" {
		t.Fatalf("results = %+v", results)
	}
	for _, result := range results {
		if result.Status != StatusSkip {
			t.Errorf("%s = %s: %s", result.Probe, result.Status, result.Summary)
		}
	}
	if units := eventsResultByID(t, results, "units"); units.Summary != T("events.skip.needs_root", "journal") {
		t.Fatalf("units = %q", units.Summary)
	}
	if oom := eventsResultByID(t, results, "oom"); oom.Summary != T("events.skip.needs_root", "/dev/kmsg") {
		t.Fatalf("oom = %q", oom.Summary)
	}
}

func TestEventsJournalTimeoutSkipsWithTheError(t *testing.T) {
	results := evaluateEventsFixture(eventsTestSources("", context.DeadlineExceeded, nil, nil))
	units := eventsResultByID(t, results, "units")
	if units.Status != StatusSkip || !strings.Contains(units.Summary, "deadline exceeded") {
		t.Fatalf("units = %+v", units)
	}
	// /dev/kmsg는 읽혔으므로 커널 범주는 판정한다.
	if oom := eventsResultByID(t, results, "oom"); oom.Status != StatusPass {
		t.Fatalf("oom = %+v", oom)
	}
}

func TestEventsLinkFlapWarnsAndDownFails(t *testing.T) {
	flap := strings.Join([]string{
		kernelJournalLine(3*time.Hour, "e1000e 0000:00:1f.6 eno1: NIC Link is Down"),
		kernelJournalLine(2*time.Hour, "e1000e 0000:00:1f.6 eno1: NIC Link is Up 1000 Mbps Full Duplex"),
		kernelJournalLine(time.Hour, "IPv6: ADDRCONF(NETDEV_CHANGE): veth1: link becomes ready"),
	}, "\n")
	link := eventsResultByID(t, evaluateEventsFixture(eventsTestSources(flap, nil, nil, nil)), "link")
	if link.Status != StatusWarn || link.Summary != T("events.link.flap", "eno1", 3) || link.Next != "ip -s link show eno1" {
		t.Fatalf("flap = %+v", link)
	}
	down := flap + "\n" + kernelJournalLine(30*time.Minute, "e1000e 0000:00:1f.6 eno1: NIC Link is Down")
	link = eventsResultByID(t, evaluateEventsFixture(eventsTestSources(down, nil, nil, nil)), "link")
	if link.Status != StatusFail || link.Summary != T("events.link.down", "eno1", 4) {
		t.Fatalf("down = %+v", link)
	}
	upOnly := kernelJournalLine(time.Hour, "IPv6: ADDRCONF(NETDEV_CHANGE): veth1: link becomes ready")
	if link := eventsResultByID(t, evaluateEventsFixture(eventsTestSources(upOnly, nil, nil, nil)), "link"); link.Status != StatusPass {
		t.Fatalf("up only = %+v", link)
	}
}

func unitJournalLine(ago time.Duration, failed bool, unit string) string {
	if failed {
		return journalLine("boot1", ago, 24*time.Hour-ago, "journal", eventsUnitFailureID, unit, unit+": Failed with result 'exit-code'.")
	}
	return journalLine("boot1", ago, 24*time.Hour-ago, "journal", eventsUnitRestartID, unit, unit+": Scheduled restart job, restart counter is at 1.")
}

func TestEventsUnitsJudgeTheLastStateAndRestartLoops(t *testing.T) {
	cases := []struct {
		name   string
		lines  []string
		status Status
		unit   string
	}{
		{"failed", []string{unitJournalLine(2*time.Hour, false, "a.service"), unitJournalLine(time.Hour, true, "app.service")}, StatusFail, "app.service"},
		{"failed then restarted", []string{unitJournalLine(2*time.Hour, true, "app.service"), unitJournalLine(time.Hour, false, "app.service")}, StatusWarn, "app.service"},
		{"restart loop", []string{unitJournalLine(3*time.Hour, false, "w.service"), unitJournalLine(2*time.Hour, false, "w.service"), unitJournalLine(time.Hour, false, "w.service")}, StatusWarn, "w.service"},
		{"two restarts", []string{unitJournalLine(2*time.Hour, false, "w.service"), unitJournalLine(time.Hour, false, "w.service")}, StatusPass, ""},
		{"job failure is not a unit failure", []string{journalLine("boot1", time.Hour, time.Hour, "journal", "be02cf6855d2428ba40df7e9d022f03d", "x.service", "Failed to start x.service.")}, StatusPass, ""},
	}
	for _, test := range cases {
		units := eventsResultByID(t, evaluateEventsFixture(eventsTestSources(strings.Join(test.lines, "\n"), nil, nil, nil)), "units")
		if units.Status != test.status {
			t.Errorf("%s: %+v", test.name, units)
			continue
		}
		if test.unit != "" && units.Next != fmt.Sprintf("journalctl -u %s --since @%d", test.unit, eventsTestNow.Add(-6*time.Hour).Unix()) {
			t.Errorf("%s: next = %q", test.name, units.Next)
		}
	}
}

func TestEventsClockStepWarnsButSlewAndBootChangePass(t *testing.T) {
	entry := func(boot string, realtimeAgo, monotonic time.Duration) string {
		return journalLine(boot, realtimeAgo, monotonic, "journal", "", "", "tick")
	}
	cases := []struct {
		name   string
		lines  []string
		status Status
	}{
		// monotonic은 1분 흘렀는데 벽시계는 1분 3초 흘렀다.
		{"step", []string{entry("b", 2*time.Hour, time.Hour), entry("b", 2*time.Hour-63*time.Second, time.Hour+time.Minute)}, StatusWarn},
		// 6시간에 5초는 0.023%라 slew다.
		{"slew", []string{entry("b", 6*time.Hour-time.Minute, time.Hour), entry("b", time.Minute-5*time.Second, 7*time.Hour-2*time.Minute)}, StatusPass},
		{"two boots", []string{entry("b1", 3*time.Hour, 5*time.Hour), entry("b2", 2*time.Hour, time.Minute)}, StatusPass},
	}
	for _, test := range cases {
		clock := eventsResultByID(t, evaluateEventsFixture(eventsTestSources(strings.Join(test.lines, "\n"), nil, nil, nil)), "clock")
		if clock.Status != test.status {
			t.Errorf("%s: %+v", test.name, clock)
		}
		if test.status == StatusWarn && !strings.Contains(clock.Summary, "+3.0s") {
			t.Errorf("%s: summary = %q", test.name, clock.Summary)
		}
	}
}

func TestEventsEvidenceKeepsTheMostRecentLines(t *testing.T) {
	var lines []string
	for index := 0; index < 60; index++ {
		lines = append(lines, kernelJournalLine(time.Duration(60-index)*time.Minute, fmt.Sprintf("app[%d]: segfault at 0 ip 0 sp 0 error 4", index)))
	}
	results := evaluateEventsFixture(eventsTestSources(strings.Join(lines, "\n"), nil, nil, nil))
	segfault := eventsResultByID(t, results, "segfault")
	evidence := strings.Split(eventsEvidenceValue(segfault, "events.evidence.events"), "\n")
	if segfault.Status != StatusWarn || len(evidence) != eventsEvidenceLines+1 || evidence[0] != T("events.evidence.more", 40) || !strings.Contains(evidence[len(evidence)-1], "app[59]") {
		t.Fatalf("segfault = %s, evidence = %q", segfault.Status, evidence)
	}
	timeline := strings.Split(eventsEvidenceValue(eventsResultByID(t, results, "window"), "events.evidence.timeline"), "\n")
	if len(timeline) != eventsTimelineLines+1 || timeline[0] != T("events.evidence.more", 10) {
		t.Fatalf("timeline = %d lines, first %q", len(timeline), timeline[0])
	}
}

func TestParseEventsFlagsRejectsBadSince(t *testing.T) {
	for _, args := range [][]string{{"--since", "0"}, {"--since", "-1h"}, {"--since", "abc"}, {"extra"}} {
		var stderr bytes.Buffer
		if _, _, ok := parseEventsFlags(args, commonOptions{}, &stderr); ok || stderr.Len() == 0 {
			t.Errorf("%q를 받아들였다", args)
		}
	}
	if _, since, ok := parseEventsFlags([]string{"--since", "6"}, commonOptions{}, io.Discard); !ok || since != 6*time.Second {
		t.Errorf("--since 6 = %v, %v; want 6s", since, ok)
	}
	options, since, ok := parseEventsFlags([]string{"--since", "90m", "--json", "-"}, commonOptions{}, io.Discard)
	if !ok || since != 90*time.Minute || options.jsonPath != "-" {
		t.Fatalf("since = %v, options = %+v, ok = %v", since, options, ok)
	}
	if _, since, ok := parseEventsFlags(nil, commonOptions{}, io.Discard); !ok || since != eventsDefaultSince {
		t.Fatalf("default since = %v", since)
	}
	if text := eventsDurationText(90 * time.Minute); text != "1h30m" {
		t.Fatalf("duration = %q", text)
	}
}

// journal이 커널 메시지를 모으지 않는 호스트(컨테이너, ForwardToKmsg만 켠 설정)와 조용한 호스트는 모두 커널 줄이 0개다.
// 둘을 구분할 수 없으므로 /dev/kmsg도 못 읽으면 커널 항목은 통과가 아니라 skip이다.
func TestEventsEmptyKernelJournalWithoutKmsgSkips(t *testing.T) {
	results := evaluateEventsFixture(eventsTestSources("", nil, nil, errEventsNeedsRoot))
	for _, id := range []string{"oom", "disk_io", "fs_readonly", "segfault", "link"} {
		if result := eventsResultByID(t, results, id); result.Status != StatusSkip {
			t.Errorf("%s = %s: %s", id, result.Status, result.Summary)
		}
	}
	if units := eventsResultByID(t, results, "units"); units.Status == StatusSkip {
		t.Errorf("journal은 읽었는데 units가 skip이다: %s", units.Summary)
	}
}

func TestEventsOopsFailsOnBugAndWarnsOnWarning(t *testing.T) {
	warning := kernelJournalLine(2*time.Hour, "WARNING: CPU: 2 PID: 345 at drivers/net/foo.c:12 foo_poll+0x12/0x34 [foo]")
	results := evaluateEventsFixture(eventsTestSources(warning+"\n", nil, nil, errors.New("unused")))
	oops := eventsResultByID(t, results, "oops")
	if oops.Status != StatusWarn || oops.Error != nil || !strings.Contains(oops.Summary, "WARNING at drivers/net/foo.c:12 pid=345") {
		t.Fatalf("warning only: %+v", oops)
	}
	bug := kernelJournalLine(time.Hour, "BUG: unable to handle kernel NULL pointer dereference at 0000000000000010")
	results = evaluateEventsFixture(eventsTestSources(warning+"\n"+bug+"\n", nil, nil, errors.New("unused")))
	oops = eventsResultByID(t, results, "oops")
	if oops.Status != StatusFail || oops.Error == nil || !strings.HasPrefix(oops.Summary, "1 kernel oops") {
		t.Fatalf("bug: %+v", oops)
	}
	if events := eventsEvidenceValue(oops, "events.evidence.events"); !strings.Contains(events, "WARNING: CPU: 2") || !strings.Contains(events, "NULL pointer") {
		t.Fatalf("evidence = %q", events)
	}
	if oops.Next != "journalctl -k --since @"+fmt.Sprint(eventsTestNow.Add(-6*time.Hour).Unix()) {
		t.Fatalf("next = %q", oops.Next)
	}
}

func TestEventsTaintedKernelWarnsWithoutSignalsInTheWindow(t *testing.T) {
	cases := []struct {
		tainted uint64
		status  Status
		letters string
	}{
		{0, StatusPass, ""},
		// W는 펌웨어 때문에 부팅 때부터 켜진 호스트가 흔하다. 근거로만 남긴다.
		{1 << 9, StatusPass, "W"},
		// D는 oops, P와 O는 module flag다. module flag는 사고가 아니다.
		{1 | 1<<7 | 1<<12, StatusWarn, "P D O"},
		{1 << 14, StatusWarn, "L"},
	}
	for _, test := range cases {
		sources := eventsTestSources(kernelJournalLine(time.Hour, "r8169 eth0: Link is Up")+"\n", nil, nil, errors.New("unused"))
		sources.tainted = func() (uint64, error) { return test.tainted, nil }
		oops := eventsResultByID(t, evaluateEventsFixture(sources), "oops")
		if oops.Status != test.status {
			t.Errorf("tainted=%d: status = %s, want %s: %+v", test.tainted, oops.Status, test.status, oops)
		}
		evidence := eventsEvidenceValue(oops, "events.evidence.tainted")
		if test.letters == "" && evidence != "" {
			t.Errorf("tainted=%d: evidence = %q", test.tainted, evidence)
		}
		if test.letters != "" && !strings.HasPrefix(evidence, test.letters+" (") {
			t.Errorf("tainted=%d: evidence = %q, want prefix %q", test.tainted, evidence, test.letters)
		}
		if test.status == StatusWarn && !strings.Contains(oops.Summary, test.letters) {
			t.Errorf("tainted=%d: summary = %q", test.tainted, oops.Summary)
		}
	}
	// 읽기에 실패하면 taint를 모르는 것이지 깨끗한 것이 아니다. 근거 없이 통과한다.
	sources := eventsTestSources(kernelJournalLine(time.Hour, "r8169 eth0: Link is Up")+"\n", nil, nil, errors.New("unused"))
	sources.tainted = func() (uint64, error) { return 0, errors.New("unreadable") }
	if oops := eventsResultByID(t, evaluateEventsFixture(sources), "oops"); oops.Status != StatusPass || len(oops.Evidence) != 0 {
		t.Fatalf("unreadable taint: %+v", oops)
	}
}

func TestEventsLockupFailsAndHungTaskWarns(t *testing.T) {
	journal := strings.Join([]string{
		kernelJournalLine(3*time.Hour, "INFO: task kworker/u8:3:1234 blocked for more than 122 seconds."),
		kernelJournalLine(2*time.Hour, "watchdog: BUG: soft lockup - CPU#3 stuck for 23s! [java:4242]"),
		kernelJournalLine(time.Hour, "rcu: INFO: rcu_sched detected stalls on CPUs/tasks:"),
	}, "\n") + "\n"
	results := evaluateEventsFixture(eventsTestSources(journal, nil, nil, errors.New("unused")))
	lockup := eventsResultByID(t, results, "lockup")
	if lockup.Status != StatusFail || lockup.Error == nil || !strings.HasPrefix(lockup.Summary, "2 CPU lockups") || !strings.Contains(lockup.Summary, "rcu_sched stall") {
		t.Fatalf("lockup = %+v", lockup)
	}
	hung := eventsResultByID(t, results, "hung_task")
	if hung.Status != StatusWarn || hung.Error != nil || !strings.Contains(hung.Summary, "kworker/u8:3 pid=1234 122s") {
		t.Fatalf("hung_task = %+v", hung)
	}
	timeline := eventsEvidenceValue(eventsResultByID(t, results, "window"), "events.evidence.timeline")
	for _, kind := range []string{"hung_task", "lockup"} {
		if !strings.Contains(timeline, kind) {
			t.Errorf("timeline lacks %s: %q", kind, timeline)
		}
	}
	for _, id := range []string{"oops", "oom", "segfault"} {
		if result := eventsResultByID(t, results, id); result.Status != StatusPass {
			t.Errorf("%s = %+v", id, result)
		}
	}
}

func TestParseFailedUnitsReadsPlainAndBulletRows(t *testing.T) {
	output := "nginx.service loaded failed failed A high performance web server\n● backup.timer loaded failed failed Nightly backup\n\nshort row\n"
	units := parseFailedUnits(output)
	if len(units) != 2 || units[0] != (eventsFailedUnit{Unit: "nginx.service", Load: "loaded", Active: "failed", Sub: "failed", Description: "A high performance web server"}) || units[1].Unit != "backup.timer" || units[1].Description != "Nightly backup" {
		t.Fatalf("units = %+v", units)
	}
}

func journalErrorLine(ago time.Duration, transport, unit, identifier, message string) string {
	realtime := eventsTestNow.Add(-ago).UnixMicro()
	return fmt.Sprintf(`{"__REALTIME_TIMESTAMP":"%d","__MONOTONIC_TIMESTAMP":"1","_TRANSPORT":%q,"_SYSTEMD_UNIT":%q,"SYSLOG_IDENTIFIER":%q,"MESSAGE":%q}`, realtime, transport, unit, identifier, message)
}

func TestEventsFailedUnitsAndJournalErrors(t *testing.T) {
	sources := eventsTestSources("", nil, nil, errors.New("unused"))
	sources.failedUnits = func(context.Context) (string, error) {
		return "nginx.service loaded failed failed web\nbackup.service loaded failed failed backup\n", nil
	}
	errorsJournal := strings.Join([]string{
		journalErrorLine(5*time.Hour, "stdout", "app.service", "app", "db connection refused"),
		journalErrorLine(2*time.Hour, "stdout", "app.service", "app", "db connection refused again"),
		journalErrorLine(time.Hour, "syslog", "", "sshd", "error: kex_exchange_identification"),
		// 커널 줄은 커널 범주가 보고, 창 밖 줄은 세지 않는다.
		journalErrorLine(time.Hour, "kernel", "", "kernel", "I/O error, dev sda"),
		journalErrorLine(7*time.Hour, "stdout", "old.service", "old", "too old"),
	}, "\n") + "\n"
	sources.journalErrors = func(context.Context, time.Time) (io.Reader, []string, error) {
		return strings.NewReader(errorsJournal), nil, nil
	}
	results := evaluateEventsFixture(sources)
	failed := eventsResultByID(t, results, "failed_units")
	if failed.Status != StatusFail || failed.Error == nil || !strings.Contains(failed.Summary, "2 units are failed now: nginx.service, backup.service") || failed.Next != "systemctl status nginx.service" {
		t.Fatalf("failed_units = %+v", failed)
	}
	if evidence := eventsEvidenceValue(failed, "events.evidence.failed_units"); !strings.Contains(evidence, "nginx.service  loaded/failed/failed  web") {
		t.Fatalf("failed evidence = %q", evidence)
	}
	errorsResult := eventsResultByID(t, results, "journal_errors")
	if errorsResult.Status != StatusWarn || !strings.Contains(errorsResult.Summary, "3 error lines from 2 units or programs, most from app.service (2)") {
		t.Fatalf("journal_errors = %+v", errorsResult)
	}
	evidence := eventsEvidenceValue(errorsResult, "events.evidence.error_sources")
	if !strings.Contains(evidence, "app.service") || !strings.Contains(evidence, "db connection refused again") || strings.Contains(evidence, "I/O error") || strings.Contains(evidence, "old.service") {
		t.Fatalf("error evidence = %q", evidence)
	}
	if !strings.HasPrefix(errorsResult.Next, "journalctl -u app.service -p err --since @") {
		t.Fatalf("next = %q", errorsResult.Next)
	}

	// 깨끗한 호스트는 둘 다 통과다.
	sources.failedUnits = func(context.Context) (string, error) { return "", nil }
	sources.journalErrors = func(context.Context, time.Time) (io.Reader, []string, error) { return strings.NewReader(""), nil, nil }
	results = evaluateEventsFixture(sources)
	for _, id := range []string{"failed_units", "journal_errors"} {
		if result := eventsResultByID(t, results, id); result.Status != StatusPass {
			t.Errorf("clean %s = %+v", id, result)
		}
	}

	// systemd가 없거나 권한이 없으면 skip이다. 빈 결과를 통과로 보이지 않는다.
	sources.failedUnits = func(context.Context) (string, error) { return "", errEventsNoSystemd }
	sources.journalErrors = func(context.Context, time.Time) (io.Reader, []string, error) { return nil, nil, errEventsNeedsRoot }
	results = evaluateEventsFixture(sources)
	if result := eventsResultByID(t, results, "failed_units"); result.Status != StatusSkip {
		t.Fatalf("no systemd = %+v", result)
	}
	if result := eventsResultByID(t, results, "journal_errors"); result.Status != StatusSkip || !strings.Contains(result.Summary, "needs root") {
		t.Fatalf("needs root = %+v", result)
	}
	// 원천 함수가 없는 플랫폼도 skip이다.
	plain := evaluateEventsFixture(eventsTestSources("", nil, nil, errors.New("unused")))
	for _, id := range []string{"failed_units", "journal_errors"} {
		if result := eventsResultByID(t, plain, id); result.Status != StatusSkip {
			t.Errorf("unset %s = %+v", id, result)
		}
	}
}
