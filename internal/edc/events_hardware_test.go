package edc

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
	"time"
)

// eventsHardwareCases의 첫 줄은 CentOS 7 서버(커널 3.10)에서 실제로 나온 줄이다. 나머지는 커널 소스의 형식으로 만들었다.
var eventsHardwareCases = []struct {
	message, brief string
}{
	{"megaraid_sas 0000:1a:00.0: 2916 (843935353s/0x0008/FATAL) - Battery has failed and cannot support data retention. Please replace the battery", "megaraid_sas FATAL: Battery has failed and cannot support data retention. Please replace the battery"},
	{"megaraid_sas 0000:17:00.0: 51 (boot + 3s/0x0001/CRIT) - VD 00/0 is now DEGRADED", "megaraid_sas CRIT: VD 00/0 is now DEGRADED"},
	{"megaraid_sas 0000:17:00.0: 52 (701234567s/0x0002/DEAD) - Controller encountered a fatal error and was reset", "megaraid_sas DEAD: Controller encountered a fatal error and was reset"},
	{"pcieport 0000:00:03.0: PCIe Bus Error: severity=Uncorrected (Fatal), type=Transaction Layer, id=0018(Requester ID)", "PCIe 0000:00:03.0 uncorrected (Fatal)"},
	{"pcieport 0000:00:1c.5: AER: PCIe Bus Error: severity=Uncorrectable (Non-Fatal), type=Transaction Layer, (Requester ID)", "PCIe 0000:00:1c.5 uncorrected (Non-Fatal)"},
	{"{1}[Hardware Error]: severity: 1, fatal", "APEI hardware error, severity fatal"},
	{"{2}[Hardware Error]: event severity: recoverable", "APEI hardware error, severity recoverable"},
	{"EDAC MC0: 1 UE memory read error on CPU_SrcID#0_Ha#0_Chan#1_DIMM#0 (channel:1 slot:0 page:0x1234 offset:0x0 grain:32)", "EDAC MC0 1 uncorrected memory error"},
}

// eventsHardwareQuiet는 하드웨어 패턴에 걸리면 안 되는 줄이다. 정정된 오류와 정보성 줄은 흔하고, 부팅 이후 전체를 보므로 오탐이 오래 남는다.
var eventsHardwareQuiet = []string{
	"megaraid_sas 0000:1a:00.0: 2900 (843935000s/0x0008/WARN) - Battery temperature is high",
	"megaraid_sas 0000:1a:00.0: FW provided TM TaskAbort/Reset timeout	: 0 secs/0 secs",
	"megaraid_sas 0000:1a:00.0: Online Controller Reset(OCR)	: Enabled",
	"pcieport 0000:00:1c.5: AER: PCIe Bus Error: severity=Corrected, type=Physical Layer, (Receiver ID)",
	"pcieport 0000:00:03.0: AER: Uncorrected (Fatal) error received: id=0018",
	"{1}[Hardware Error]: event severity: corrected",
	"{1}[Hardware Error]: section: 0, severity: 1, fatal",
	"EDAC MC0: 3 CE memory read error on CPU_SrcID#0_Ha#0_Chan#1_DIMM#0 (channel:1 slot:0 page:0x1234 offset:0x0 grain:32 syndrome:0x0)",
	"EDAC sbridge: Seeking for: PCI ID 8086:3ca0",
	"ERST: Error Record Serialization Table (ERST) support is initialized.",
}

func TestMatchKernelLineFindsHardwareErrors(t *testing.T) {
	for _, test := range eventsHardwareCases {
		signal, ok := matchKernelLine(kernelLine{Time: eventsTestNow, Message: test.message}, nil)
		if !ok || signal.Kind != eventsHardware || signal.Brief != test.brief {
			t.Errorf("%q = %+v, %v", test.message, signal, ok)
		}
	}
	for _, message := range eventsHardwareQuiet {
		if signal, ok := matchKernelLine(kernelLine{Time: eventsTestNow, Message: message}, nil); ok && signal.Kind == eventsHardware {
			t.Errorf("%q가 하드웨어 오류로 잡혔다: %+v", message, signal)
		}
	}
}

func TestEventsHardwareKeywordsCoverEveryPattern(t *testing.T) {
	for _, pattern := range []*regexp.Regexp{eventsMegaraidEvent, eventsAERUncorrected, eventsGHESSevere, eventsEDACUncorrected} {
		matched := false
		for _, test := range eventsHardwareCases {
			if !pattern.MatchString(test.message) {
				continue
			}
			matched = true
			if !eventsKernelCandidate(test.message) {
				t.Errorf("%q는 %s에 맞지만 키워드 검사에서 빠진다", test.message, pattern)
			}
		}
		if !matched {
			t.Errorf("%s에 맞는 줄이 eventsHardwareCases에 없다", pattern)
		}
	}
}

func TestCheckKernelReadsHardwareAndHungTaskBeyondTheHour(t *testing.T) {
	now := time.Date(2026, 12, 18, 3, 0, 0, 0, time.UTC)
	boot := now.Add(-500 * 24 * time.Hour)
	battery := eventsSignal{Kind: eventsHardware, Subject: "megaraid_sas 0000:1a:00.0", Time: now.Add(-82 * 24 * time.Hour), Brief: "megaraid_sas FATAL: Battery has failed"}
	oldHung := eventsSignal{Kind: eventsHungTask, Time: now.Add(-42 * 24 * time.Hour), Brief: "libvirtd pid=1 120s"}
	recentHung := eventsSignal{Kind: eventsHungTask, Time: now.Add(-2 * 24 * time.Hour), Brief: "worker pid=2 120s"}
	history := &eventsFacts{Now: now, Start: boot, KernelSource: "/dev/kmsg", Signals: []eventsSignal{battery, oldHung, recentHung}}
	facts := checkFacts{Kernel: eventsFacts{Now: now, Start: now.Add(-time.Hour), KernelSource: "journal"}, KernelHistory: history}

	result := checkKernel(facts)
	if result.Status != StatusWarn || result.Next != "dmesg -T" {
		t.Fatalf("result = %+v", result)
	}
	for _, want := range []string{"hardware ×1", "hung_task ×1", boot.Format(time.DateOnly), now.Add(-checkHungTaskWindow).Format(time.DateOnly)} {
		if !strings.Contains(result.Summary, want) {
			t.Fatalf("summary %q에 %q가 없다", result.Summary, want)
		}
	}
	if evidence := result.Evidence[0].Value; strings.Contains(evidence, "libvirtd") || !strings.Contains(evidence, "Battery") {
		t.Fatalf("7일보다 오래된 hung task가 근거에 들어갔거나 배터리가 빠졌다: %q", evidence)
	}

	// 1시간 창에 같은 종류가 있어도 이력에서만 센다. 두 원천에 같은 줄이 들어 있어 두 번 세지 않게 한다.
	facts.Kernel.Signals = []eventsSignal{recentHung, {Kind: eventsOOM, Time: now.Add(-time.Minute), Brief: "killed java"}}
	if result := checkKernel(facts); result.Status != StatusFail || !strings.Contains(result.Summary, "hung_task ×1") || !strings.Contains(result.Summary, "oom ×1") {
		t.Fatalf("1시간 창과 합친 결과 = %+v", result)
	}

	// 재부팅 직전의 hung task는 journal의 1시간 창에만 있다. 이력이 시작되기 전 시각이므로 1시간 창에서 센다.
	history.Start = now.Add(-10 * time.Minute)
	history.Signals = nil
	facts.Kernel.Signals = []eventsSignal{{Kind: eventsHungTask, Time: now.Add(-30 * time.Minute), Brief: "before reboot"}}
	if result := checkKernel(facts); result.Status != StatusWarn || !strings.Contains(result.Summary, "hung_task ×1") {
		t.Fatalf("재부팅 전 hung task = %+v", result)
	}

	// ring buffer가 넘쳐 기록이 3일 전부터만 남았으면 hung task도 그 시각부터 본 것으로 적는다.
	history.Start = now.Add(-3 * 24 * time.Hour)
	history.Signals = []eventsSignal{recentHung}
	facts.Kernel.Signals = nil
	if result := checkKernel(facts); !strings.Contains(result.Summary, history.Start.Format(time.DateOnly)) {
		t.Fatalf("넘친 ring buffer = %+v", result)
	}
}

func TestCheckKernelHistoryQuietAndUnreadable(t *testing.T) {
	now := time.Date(2026, 12, 18, 3, 0, 0, 0, time.UTC)
	facts := checkFacts{
		Kernel:        eventsFacts{Now: now, KernelSource: "journal"},
		KernelHistory: &eventsFacts{Now: now, Start: now.Add(-30 * 24 * time.Hour), KernelSource: "/dev/kmsg"},
	}
	result := checkKernel(facts)
	if result.Status != StatusPass || result.Summary != T("check.kernel.none_history", "1h", now.Add(-checkHungTaskWindow).Format(time.DateOnly), now.Add(-30*24*time.Hour).Format(time.DateOnly)) {
		t.Fatalf("quiet = %+v", result)
	}

	// kmsg를 읽지 못해도 1시간 창의 판정은 그대로 하고, 오래 보는 종류를 확인하지 못했다고 경고한다.
	facts.KernelHistory = &eventsFacts{Now: now, KernelErr: fs.ErrPermission}
	facts.Kernel.Signals = []eventsSignal{{Kind: eventsHungTask, Time: now.Add(-time.Minute), Brief: "worker"}}
	result = checkKernel(facts)
	if result.Status != StatusWarn || len(result.Warnings) != 1 || !strings.Contains(result.Summary, T("check.kernel.found", "1h", "hung_task ×1")) {
		t.Fatalf("unreadable history = %+v", result)
	}
}
