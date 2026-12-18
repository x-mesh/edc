package edc

import (
	"errors"
	"io/fs"
	"strings"
)

// errCheckNoIpmitool은 IPMI 장치는 있는데 ipmitool이 없는 경우다. 판정하지 못했으므로 skip으로 둔다.
var errCheckNoIpmitool = errors.New("ipmitool is not installed")

// checkBMCSensor는 "ipmitool sdr list full"의 한 줄이다. 이름, 값, 상태 세 칸이다.
type checkBMCSensor struct {
	Name, Reading, Status string
}

// checkBMC는 BMC가 알려 준 센서다. Err가 있으면 읽지 못한 것이고, Device는 연 IPMI 장치다.
type checkBMC struct {
	Device  string
	Sensors []checkBMCSensor
	Err     error
}

// checkBMCStatus는 ipmitool이 임계값 센서에만 쓰는 상태다(lib/ipmi_sdr.c ipmi_sdr_get_thresh_status). 이산형 센서는 ok나 ns만
// 받는다. ns는 장착하지 않은 팬이나 꺼진 센서에도 나오고, 이산형 센서의 문구는 정상 서버에서도 "Uncorrectable"처럼 읽히므로 둘 다
// 판정하지 않는다. 확장 형식(sdr elist)은 위아래를 붙여 lnc, ucr처럼 쓴다.
var checkBMCStatus = map[string]Status{
	"nc": StatusWarn, "lnc": StatusWarn, "unc": StatusWarn,
	"cr": StatusFail, "lcr": StatusFail, "ucr": StatusFail,
	"nr": StatusFail, "lnr": StatusFail, "unr": StatusFail,
}

func parseIpmitoolSDR(output string) []checkBMCSensor {
	var sensors []checkBMCSensor
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Split(line, "|")
		if len(fields) != 3 {
			continue
		}
		sensor := checkBMCSensor{Name: strings.TrimSpace(fields[0]), Reading: strings.TrimSpace(fields[1]), Status: strings.TrimSpace(fields[2])}
		if sensor.Name == "" || sensor.Status == "" {
			continue
		}
		sensors = append(sensors, sensor)
	}
	return sensors
}

func checkBMCResult(facts checkFacts) Result {
	const id = "bmc"
	if facts.BMC.Err != nil {
		if errors.Is(facts.BMC.Err, errCheckNoIpmitool) {
			return checkResult(id, StatusSkip, T("check.bmc.no_ipmitool"))
		}
		source := "ipmitool"
		if errors.Is(facts.BMC.Err, fs.ErrPermission) && facts.BMC.Device != "" {
			source = facts.BMC.Device
		}
		return checkSkip(id, source, facts.BMC.Err)
	}
	if len(facts.BMC.Sensors) == 0 {
		return checkResult(id, StatusSkip, T("check.bmc.none"))
	}
	var issues checkIssues
	for _, sensor := range facts.BMC.Sensors {
		if status, ok := checkBMCStatus[sensor.Status]; ok {
			issues.add(status, T("check.bmc.sensor", sensor.Name, sensor.Reading, sensor.Status))
		}
	}
	return issues.result(id, T("check.bmc.ok", len(facts.BMC.Sensors)), "ipmitool sdr elist")
}
