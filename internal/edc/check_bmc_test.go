package edc

import (
	"errors"
	"io/fs"
	"slices"
	"strings"
	"testing"
)

// checkBMCSample의 앞 다섯 줄은 Dell R640(ipmitool 1.8.18)의 "ipmitool sdr list full" 출력 그대로다. 장착하지 않은 팬과 꺼진
// 센서가 ns로 나온다. 뒤의 줄은 같은 형식에 임계값 상태를 넣어 만들었다.
const checkBMCSample = `Temp             | 46 degrees C      | ok
Temp             | disabled          | ns
Inlet Temp       | 22 degrees C      | ok
Fan1A            | disabled          | ns
Exhaust Temp     | 37 degrees C      | ok
Fan4A            | 1680 RPM          | nc
Voltage 1        | 180 Volts         | cr
Exhaust Temp     | 85 degrees C      | ucr
Get SDR 0040 command failed: Response data length is invalid
`

func TestParseIpmitoolSDR(t *testing.T) {
	sensors := parseIpmitoolSDR(checkBMCSample)
	if len(sensors) != 8 {
		t.Fatalf("sensors = %+v", sensors)
	}
	if sensors[1] != (checkBMCSensor{Name: "Temp", Reading: "disabled", Status: "ns"}) {
		t.Fatalf("sensors[1] = %+v", sensors[1])
	}
}

func TestCheckBMCJudgesOnlyThresholdStates(t *testing.T) {
	healthy := parseIpmitoolSDR(strings.Join(strings.Split(checkBMCSample, "\n")[:5], "\n"))
	result := checkBMCResult(checkFacts{BMC: checkBMC{Sensors: healthy}})
	if result.Status != StatusPass || result.Summary != T("check.bmc.ok", 5) {
		t.Fatalf("ns만 있는 결과 = %+v", result)
	}

	result = checkBMCResult(checkFacts{BMC: checkBMC{Sensors: parseIpmitoolSDR(checkBMCSample)}})
	if result.Status != StatusFail || result.Next != "ipmitool sdr elist" {
		t.Fatalf("result = %+v", result)
	}
	for _, want := range []string{"Fan4A 1680 RPM (nc)", "Voltage 1 180 Volts (cr)", "Exhaust Temp 85 degrees C (ucr)"} {
		if !strings.Contains(result.Summary, want) {
			t.Fatalf("summary %q에 %q가 없다", result.Summary, want)
		}
	}
	if strings.Contains(result.Summary, "Fan1A") {
		t.Fatalf("ns 센서가 판정에 들어갔다: %q", result.Summary)
	}

	warnOnly := []checkBMCSensor{{Name: "Inlet Temp", Reading: "41 degrees C", Status: "unc"}}
	if result := checkBMCResult(checkFacts{BMC: checkBMC{Sensors: warnOnly}}); result.Status != StatusWarn {
		t.Fatalf("unc = %+v", result)
	}
}

func TestCheckBMCStatusCoversEveryThresholdState(t *testing.T) {
	want := map[string]Status{
		"nc": StatusWarn, "lnc": StatusWarn, "unc": StatusWarn,
		"cr": StatusFail, "lcr": StatusFail, "ucr": StatusFail,
		"nr": StatusFail, "lnr": StatusFail, "unr": StatusFail,
		"ok": StatusPass, "ns": StatusPass,
	}
	for state, status := range want {
		sensors := []checkBMCSensor{{Name: "Temp", Reading: "50 degrees C", Status: state}}
		if result := checkBMCResult(checkFacts{BMC: checkBMC{Sensors: sensors}}); result.Status != status {
			t.Errorf("%s = %s, want %s", state, result.Status, status)
		}
	}
}

func TestCheckBMCSkipsWhenItCannotRead(t *testing.T) {
	cases := map[string]checkBMC{
		T("check.bmc.no_ipmitool"):                  {Err: errCheckNoIpmitool},
		T("check.skip.needs_root", "/dev/ipmi0"):    {Device: "/dev/ipmi0", Err: fs.ErrPermission},
		T("check.bmc.none"):                         {},
		T("check.skip.unreadable", "ipmitool", "x"): {Err: errors.New("x")},
	}
	for want, bmc := range cases {
		if result := checkBMCResult(checkFacts{BMC: bmc}); result.Status != StatusSkip || result.Summary != want {
			t.Fatalf("%+v = %+v", bmc, result)
		}
	}
}

func TestCheckBMCLeavesNoLineWithoutAnIPMIDevice(t *testing.T) {
	results := evaluateCheck(checkFacts{Unsupported: []string{"bmc"}}, checkPolicy{})
	if slices.ContainsFunc(results, func(result Result) bool { return result.Probe == "check.bmc" }) {
		t.Fatalf("IPMI 장치가 없는데 bmc 줄이 남았다: %+v", results)
	}
}
