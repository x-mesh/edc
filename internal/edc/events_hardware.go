package edc

import (
	"regexp"
	"strings"
)

// eventsHardware는 장치나 펌웨어가 커널에 알린 고장이다. 형식은 커널 소스(v3.10과 master)에서 가져왔다.
const eventsHardware = "hardware"

var (
	// megasas_decode_evt의 "%d (%s/0x%04x/%s) - %s"다. 기본 event_log_level이 CRIT라 CRIT, FATAL, DEAD만 찍힌다.
	eventsMegaraidEvent = regexp.MustCompile(`megaraid_sas (\S+): \d+ \([^)]*/0x[0-9a-fA-F]+/(CRIT|FATAL|DEAD)\) - (.+)`)
	// AER의 "PCIe Bus Error: severity=%s"다. v3.10은 "Uncorrected", 지금 커널은 "Uncorrectable"로 쓴다. Corrected는 흔해서 빼고,
	// 같은 오류의 "error received" 줄은 이 줄과 겹치므로 세지 않는다.
	eventsAERUncorrected = regexp.MustCompile(`([0-9a-fA-F]{4}:[0-9a-fA-F]{2}:[0-9a-fA-F]{2}\.[0-7]): (?:AER: )?PCIe Bus Error: severity=Uncorrect(?:ed|able) \((Fatal|Non-Fatal)\)`)
	// APEI GHES의 상태 줄이다. v3.10은 "severity: %d, %s", 지금 커널은 "event severity: %s"로 쓴다. section 줄은 같은 오류라 뺀다.
	eventsGHESSevere = regexp.MustCompile(`\[Hardware Error\]: (?:event )?severity: (?:\d+, )?(fatal|recoverable)\s*$`)
	// edac_ue_error의 "%d UE ..."다. CE(정정된 오류)는 세지 않는다.
	eventsEDACUncorrected = regexp.MustCompile(`EDAC (MC\d+): (\d+) UE `)
)

// eventsHardwareKeywords는 위 패턴의 고정 글자다. eventsKernelKeywords에 더해 정규식에 넣을 줄을 고른다.
var eventsHardwareKeywords = []string{"megaraid_sas", "PCIe Bus Error", "[Hardware Error]", "EDAC MC"}

func matchKernelHardware(signal eventsSignal, message string) (eventsSignal, bool) {
	if match := eventsMegaraidEvent.FindStringSubmatch(message); match != nil {
		signal.Kind, signal.Subject = eventsHardware, "megaraid_sas "+match[1]
		signal.Brief = "megaraid_sas " + match[2] + ": " + strings.TrimSpace(match[3])
		return signal, true
	}
	if match := eventsAERUncorrected.FindStringSubmatch(message); match != nil {
		signal.Kind, signal.Subject = eventsHardware, "pcie "+match[1]
		signal.Brief = "PCIe " + match[1] + " uncorrected (" + match[2] + ")"
		return signal, true
	}
	if match := eventsGHESSevere.FindStringSubmatch(message); match != nil {
		signal.Kind, signal.Subject = eventsHardware, "apei"
		signal.Brief = "APEI hardware error, severity " + match[1]
		return signal, true
	}
	if match := eventsEDACUncorrected.FindStringSubmatch(message); match != nil {
		signal.Kind, signal.Subject = eventsHardware, "edac "+match[1]
		signal.Brief = "EDAC " + match[1] + " " + match[2] + " uncorrected memory error"
		return signal, true
	}
	return eventsSignal{}, false
}
