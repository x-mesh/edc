package edc

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// check.storage는 디스크 장치와 md RAID의 건강이다. 사용률은 check.disk가 보므로 여기서는 장치가 망가지는 신호만 본다.

// checkWearLimits는 NVMe percentage_used의 기준이다. 100은 제조사가 보증한 쓰기 수명을 다 쓴 것이다.
var checkWearLimits = topThreshold{warn: 90, danger: 100}

// checkStorageDevice는 SMART를 읽은 장치 하나다. Wear가 -1이면 수명 값을 주지 않는 장치다.
type checkStorageDevice struct {
	// Next는 이 장치를 더 볼 명령이다. MegaRAID 뒤의 디스크는 경로가 같아 -d 값까지 있어야 한 장치를 가리킨다.
	Name, Model, Next string
	Failing           bool
	Wear              int
	// SpareLow는 남은 예비 블록이 제조사의 기준보다 적다는 것이다.
	SpareLow    bool
	MediaErrors uint64
	// Reallocated, Pending, Uncorrectable은 ATA 속성 5, 197, 198의 raw 값이다. 0이 아니면 표면에 문제가 생긴 것이다.
	Reallocated, Pending, Uncorrectable uint64
	// ATA와 SAS는 RAID 없이 붙은 디스크에서 edc가 SG_IO로 읽은 SMART다. smartctl이나 다른 경로로 읽은 장치는 nil이다.
	ATA *checkATAHealth
	SAS *checkSASHealth
}

// checkArray는 md RAID 하나다. Missing은 빠진 구성원 수이고 Sync는 진행 중인 recovery·resync·reshape다.
type checkArray struct {
	Name, Level string
	Inactive    bool
	Missing     int
	Sync        string
}

type checkStorage struct {
	Devices []checkStorageDevice
	Arrays  []checkArray
	// RAID는 하드웨어 RAID 컨트롤러다. edc가 컨트롤러에 직접 묻고 smartctl은 쓰지 않는다.
	RAID []checkRAIDController
	// DevicesErr는 SMART를, ArraysErr는 /proc/mdstat을, RAIDErr는 RAID 컨트롤러를 읽지 못한 이유다. 한쪽만 읽었으면 그쪽은 판정한다.
	DevicesErr, ArraysErr, RAIDErr error
}

// errCheckNoSmartctl은 smartctl이 없는 Linux다. 장치 건강은 skip이고 설치 방법을 알린다.
var errCheckNoSmartctl = &messageError{key: "check.storage.no_smartctl"}

// errCheckNoSmartctlOthers는 NVMe는 읽었지만 smartctl이 없어 그 밖의 디스크를 판정하지 못한 Linux다.
var errCheckNoSmartctlOthers = &messageError{key: "check.storage.no_smartctl_others"}

// joinStorageDevices는 edc가 직접 읽은 디스크(NVMe, SG_IO로 읽은 SATA·SAS)와 smartctl로 읽은 디스크를 합친다. smartctl이 없어도
// edc가 직접 읽은 디스크나 RAID 컨트롤러 뒤의 디스크가 있으면 판정하고, 직접 읽지 못한 물리 디스크가 있을 때만 그 디스크를 보지
// 못했다고 남긴다.
func joinStorageDevices(direct []checkStorageDevice, directErr error, others []checkStorageDevice, othersErr error, readRAID bool, hasOtherDisks func() bool) ([]checkStorageDevice, error) {
	if errors.Is(othersErr, errCheckNoSmartctl) && (len(direct) > 0 || readRAID) {
		othersErr = nil
		if hasOtherDisks() {
			othersErr = errCheckNoSmartctlOthers
		}
	}
	return append(direct, others...), errors.Join(directErr, othersErr)
}

// mergeSmartctlDisks는 edc가 SG_IO로 읽은 디스크를 smartctl도 읽었으면 한 번만 센다. smartctl의 판정을 그대로 두고, smartctl이 읽지
// 않는 값(ATA 디스크의 쓰기 수명, SAS log page)은 edc가 읽은 값을 붙인다. 섹터 수는 smartctl이 속성 표를 주지 않았을 수 있어 둘 중 큰
// 값을 쓴다. 돌려주는 첫 값은 edc만 읽은 디스크다.
func mergeSmartctlDisks(direct, smartctl []checkStorageDevice) ([]checkStorageDevice, []checkStorageDevice) {
	var only []checkStorageDevice
	for _, disk := range direct {
		index := slices.IndexFunc(smartctl, func(device checkStorageDevice) bool { return device.Name == disk.Name })
		if index < 0 {
			only = append(only, disk)
			continue
		}
		merged := &smartctl[index]
		if merged.Wear < 0 {
			merged.Wear = disk.Wear
		}
		for _, count := range []struct{ smartctl, edc *uint64 }{
			{&merged.Reallocated, &disk.Reallocated}, {&merged.Pending, &disk.Pending}, {&merged.Uncorrectable, &disk.Uncorrectable},
		} {
			if *count.edc > *count.smartctl {
				*count.smartctl = *count.edc
			}
		}
		merged.ATA, merged.SAS = disk.ATA, disk.SAS
	}
	return only, smartctl
}

func checkStorageResult(facts checkFacts) Result {
	const id = "storage"
	storage := facts.Storage
	if len(storage.Devices) == 0 && len(storage.Arrays) == 0 && len(storage.RAID) == 0 {
		var result Result
		switch {
		case errors.Is(storage.DevicesErr, errCheckNoSmartctl):
			result = checkResult(id, StatusSkip, storage.DevicesErr.Error())
		case storage.DevicesErr != nil:
			result = checkSkip(id, "SMART", storage.DevicesErr)
		case storage.ArraysErr != nil:
			return checkSkip(id, "/proc/mdstat", storage.ArraysErr)
		default:
			return checkResult(id, StatusSkip, T("check.storage.none"))
		}
		if storage.ArraysErr != nil {
			result.Warnings = append(result.Warnings, T("check.storage.arrays_unread", infoSingleLine(storage.ArraysErr.Error())))
		}
		if storage.RAIDErr != nil {
			result.Warnings = append(result.Warnings, T("check.storage.raid_unread", infoSingleLine(storage.RAIDErr.Error())))
		}
		return result
	}
	var issues checkIssues
	next := ""
	// next는 가장 나쁜 판정의 첫 장치를 가리킨다.
	flag := func(status Status, line, command string) {
		if next == "" || checkSeverity(status) > checkSeverity(issues.status) {
			next = command
		}
		issues.add(status, line)
	}
	for _, array := range storage.Arrays {
		command := "cat /proc/mdstat"
		switch {
		case array.Inactive:
			flag(StatusFail, T("check.storage.array_inactive", array.Name), command)
		case array.Missing > 0:
			flag(StatusFail, T("check.storage.array_degraded", array.Name, array.Level, array.Missing), command)
		case array.Sync != "":
			flag(StatusWarn, T("check.storage.array_sync", array.Name, array.Sync), command)
		}
	}
	for _, device := range storage.Devices {
		command := device.Next
		if device.Failing {
			flag(StatusFail, T("check.storage.failing", device.Name), command)
		}
		if device.SpareLow {
			flag(StatusFail, T("check.storage.spare_low", device.Name), command)
		}
		if status := checkUsageStatus(float64(device.Wear), checkWearLimits); device.Wear >= 0 && status != StatusPass {
			flag(status, T("check.storage.wear", device.Name, device.Wear), command)
		}
		if device.MediaErrors > 0 {
			flag(StatusWarn, T("check.storage.media_errors", device.Name, device.MediaErrors), command)
		}
		if bad := device.Reallocated + device.Pending + device.Uncorrectable; bad > 0 {
			flag(StatusWarn, T("check.storage.sectors", device.Name, device.Reallocated, device.Pending, device.Uncorrectable), command)
		}
		// smartctl이 같은 디스크를 이미 실패로 판정했으면 속성이나 IE 코드는 같은 사건이라 다시 적지 않는다.
		if ata := device.ATA; ata != nil && len(ata.Failing) > 0 && !device.Failing {
			flag(StatusFail, T("check.storage.raid_ata_failing", device.Name, ata.failingNames()), command)
		}
		if sas := device.SAS; sas != nil {
			if sas.IE != nil && sas.IE[0] != 0 && !device.Failing {
				if sas.failing() {
					flag(StatusFail, T("check.storage.raid_sas_failing", device.Name, sasIECode(*sas.IE)), command)
				} else {
					flag(StatusWarn, T("check.storage.raid_sas_warning", device.Name, sasIECode(*sas.IE)), command)
				}
			}
			// RAID 뒤에서는 컨트롤러가 센 미디어 오류가 이 값을 대신하지만, 직접 붙은 디스크에는 이 값밖에 없다.
			if read, write, verify := ataCount(sas.ReadUncorrected), ataCount(sas.WriteUncorrected), ataCount(sas.VerifyUncorrected); read+write+verify > 0 {
				flag(StatusWarn, T("check.storage.sas_uncorrected", device.Name, read, write, verify), command)
			}
			checkSASHealthIssues(device.Name, sas, command, flag)
		}
	}
	devices, arrays := len(storage.Devices), len(storage.Arrays)
	for _, controller := range storage.RAID {
		// smartctl이 있으면 같은 디스크를 /dev/bus/N [megaraid,M]으로 이미 셌다. 판정은 둘 다 하되 디스크 수는 한 번만 센다.
		if !smartctlReadRAIDHost(storage.Devices, controller.Host) {
			devices += len(controller.Disks)
		}
		arrays += len(controller.Volumes)
		checkRAIDIssues(controller, storage.Devices, flag)
	}
	result := issues.result(id, T("check.storage.ok", devices, arrays), next)
	// RAID만 읽고 SMART를 못 읽었으면 장치 쪽은 판정하지 않았다는 것을 남긴다. pass로 읽히면 안 된다.
	if storage.DevicesErr != nil {
		result.Warnings = append(result.Warnings, T("check.storage.devices_unread", infoSingleLine(storage.DevicesErr.Error())))
	}
	if storage.ArraysErr != nil {
		result.Warnings = append(result.Warnings, T("check.storage.arrays_unread", infoSingleLine(storage.ArraysErr.Error())))
	}
	if storage.RAIDErr != nil {
		result.Warnings = append(result.Warnings, T("check.storage.raid_unread", infoSingleLine(storage.RAIDErr.Error())))
	}
	return result
}

// smartctlReadRAIDHost는 smartctl이 이 컨트롤러 뒤의 디스크를 읽었는지다. smartctl은 /dev/bus/N의 N을 SCSI host 번호로 쓴다.
func smartctlReadRAIDHost(devices []checkStorageDevice, host int) bool {
	prefix := fmt.Sprintf("/dev/bus/%d [megaraid,", host)
	for _, device := range devices {
		if strings.HasPrefix(device.Name, prefix) {
			return true
		}
	}
	return false
}

// smartctlFailedRAIDDisk는 smartctl이 컨트롤러 host의 device id 디스크를 읽고 SMART 실패로 판정했는지다.
func smartctlFailedRAIDDisk(devices []checkStorageDevice, host, id int) bool {
	device := smartctlRAIDDisk(devices, host, id)
	return device != nil && device.Failing
}

// smartctlRAIDDisk는 smartctl이 컨트롤러 host의 device id 디스크를 읽은 결과다. 읽지 않았으면 nil이다.
func smartctlRAIDDisk(devices []checkStorageDevice, host, id int) *checkStorageDevice {
	name := fmt.Sprintf("/dev/bus/%d [megaraid,%d]", host, id)
	if index := slices.IndexFunc(devices, func(device checkStorageDevice) bool { return device.Name == name }); index >= 0 {
		return &devices[index]
	}
	return nil
}

// checkRAIDIssues는 RAID 컨트롤러의 디스크·VD·배터리를 판정한다. 컨트롤러가 디스크를 failed로 내렸거나 VD가 degraded면 fail이고,
// 재구성 중인 디스크, 고장 예측, 미디어 오류, 불량 배터리, write-through로 내려간 캐시는 warn이다. SAS 디스크는 log page의
// 고장 예측(ASC 0x5D)이 fail이고, 그 밖의 IE 코드와 grown defect, 한계 온도 초과는 warn이다. smartctl이 같은 디스크를 이미
// 실패로 판정했으면 log page의 IE는 같은 사건이라 다시 적지 않는다.
func checkRAIDIssues(controller checkRAIDController, devices []checkStorageDevice, flag func(status Status, line, command string)) {
	const command = "dmesg -T | grep -i megaraid"
	for _, disk := range controller.Disks {
		name := T("check.storage.raid_disk", controller.Name, disk.Slot, disk.Model)
		switch disk.State {
		case 0x01, 0x10, 0x11:
			flag(StatusFail, T("check.storage.raid_disk_state", name, megaraidPDState(disk.State)), command)
		case 0x14, 0x20:
			flag(StatusWarn, T("check.storage.raid_disk_state", name, megaraidPDState(disk.State)), command)
		}
		sas := disk.SAS
		ieReported := false
		if sas != nil && sas.IE != nil && sas.IE[0] != 0 && !smartctlFailedRAIDDisk(devices, controller.Host, disk.ID) {
			ieReported = true
			if sas.failing() {
				flag(StatusFail, T("check.storage.raid_sas_failing", name, sasIECode(*sas.IE)), command)
			} else {
				flag(StatusWarn, T("check.storage.raid_sas_warning", name, sasIECode(*sas.IE)), command)
			}
		}
		ata := disk.ATA
		smartctl := smartctlRAIDDisk(devices, controller.Host, disk.ID)
		ataFailReported := false
		if ata != nil && len(ata.Failing) > 0 && (smartctl == nil || !smartctl.Failing) {
			ataFailReported = true
			flag(StatusFail, T("check.storage.raid_ata_failing", name, ata.failingNames()), command)
		}
		// 컨트롤러의 고장 예측 횟수는 log page의 ASC 0x5D나 임계값 아래로 내려간 ATA 속성과 같은 사건이다. 한 줄만 남긴다.
		if disk.PredFail > 0 && !(ieReported && sas.failing()) && !ataFailReported {
			flag(StatusWarn, T("check.storage.raid_pred_fail", name, disk.PredFail), command)
		}
		// log page의 정정 불가 오류는 컨트롤러가 센 미디어 오류와 같은 사건이라 따로 판정하지 않고, 판단을 돕는 값만 덧붙인다.
		if disk.MediaErrors > 0 {
			flag(StatusWarn, T("check.storage.media_errors", name, disk.MediaErrors)+sasMediaDetail(sas), command)
		}
		if ata != nil {
			// smartctl이 같은 디스크에서 이 섹터 값을 모두 이미 보고했으면 다시 적지 않는다. smartctl이 속성 표를 주지 않았거나 edc가
			// 읽은 값 가운데 하나라도 smartctl보다 크면 edc가 읽은 값으로 판정한다. smartctl은 ATA 디스크의 수명을 읽지 않으므로 수명은
			// 여기서 판정한다.
			reallocated, pending, uncorrectable := ataCount(ata.Reallocated), ataCount(ata.Pending), ataCount(ata.Uncorrectable)
			smartctlSectors := smartctl != nil && smartctl.Reallocated+smartctl.Pending+smartctl.Uncorrectable > 0 &&
				reallocated <= smartctl.Reallocated && pending <= smartctl.Pending && uncorrectable <= smartctl.Uncorrectable
			if !smartctlSectors && reallocated+pending+uncorrectable > 0 {
				flag(StatusWarn, T("check.storage.sectors", name, reallocated, pending, uncorrectable), command)
			}
			if ata.Wear != nil {
				if status := checkUsageStatus(float64(*ata.Wear), checkWearLimits); status != StatusPass {
					flag(status, T("check.storage.wear", name, *ata.Wear), command)
				}
			}
		}
		if sas != nil {
			checkSASHealthIssues(name, sas, command, flag)
		}
	}
	for _, volume := range controller.Volumes {
		if volume.State != 3 {
			flag(StatusFail, T("check.storage.raid_volume_state", controller.Name, volume.Target, megaraidLDState(volume.State)), command)
		}
		if volume.writeThrough() {
			flag(StatusWarn, T("check.storage.raid_write_through", controller.Name, volume.Target), command)
		}
	}
	if battery := controller.Battery; battery != nil {
		if problems := battery.problems(); len(problems) > 0 {
			flag(StatusWarn, T("check.storage.raid_battery", controller.Name, strings.Join(problems, ", ")), command)
		}
	}
}

// checkSASHealthIssues는 SAS log page의 grown defect와 한계 온도 초과를 판정한다. RAID 뒤 디스크와 직접 붙은 디스크가 같은 기준을 쓴다.
func checkSASHealthIssues(name string, sas *checkSASHealth, command string, flag func(status Status, line, command string)) {
	if sas.GrownDefects != nil && *sas.GrownDefects > 0 {
		flag(StatusWarn, T("check.storage.raid_grown_defects", name, *sas.GrownDefects), command)
	}
	if sas.hot() {
		flag(StatusWarn, T("check.storage.raid_sas_hot", name, *sas.Temperature, *sas.Trip), command)
	}
}

var (
	mdstatArray  = regexp.MustCompile(`^(md\S*) : (active|inactive)(?: \((?:auto-)?read-only\))?(?: (\S+))?`)
	mdstatStatus = regexp.MustCompile(`\[(\d+)/(\d+)\]`)
	mdstatSync   = regexp.MustCompile(`(recovery|resync|reshape)\s*=\s*([\d.]+%)`)
)

// parseMdstat은 /proc/mdstat의 배열을 읽는다. check(scrub)는 주기적으로 도는 정상 작업이라 진행 중으로 보지 않는다.
func parseMdstat(text string) []checkArray {
	var arrays []checkArray
	scanner := bufio.NewScanner(strings.NewReader(text))
	for scanner.Scan() {
		line := scanner.Text()
		if match := mdstatArray.FindStringSubmatch(line); match != nil {
			array := checkArray{Name: match[1], Inactive: match[2] == "inactive", Level: match[3]}
			// inactive 배열은 level 자리에 구성원 장치가 온다.
			if array.Inactive || strings.Contains(array.Level, "[") {
				array.Level = ""
			}
			arrays = append(arrays, array)
			continue
		}
		if len(arrays) == 0 || !strings.HasPrefix(line, " ") {
			continue
		}
		current := &arrays[len(arrays)-1]
		if match := mdstatStatus.FindStringSubmatch(line); match != nil {
			want, _ := strconv.Atoi(match[1])
			have, _ := strconv.Atoi(match[2])
			current.Missing = max(want-have, 0)
		}
		if match := mdstatSync.FindStringSubmatch(line); match != nil {
			current.Sync = match[1] + " " + match[2]
		}
	}
	return arrays
}

// smartctlScan은 smartctl --scan --json의 장치 목록이다.
type smartctlScan struct {
	Devices []struct {
		Name string `json:"name"`
		Type string `json:"type"`
	} `json:"devices"`
}

type smartctlReport struct {
	Smartctl struct {
		ExitStatus int `json:"exit_status"`
		Messages   []struct {
			String string `json:"string"`
		} `json:"messages"`
	} `json:"smartctl"`
	ModelName   string `json:"model_name"`
	SmartStatus *struct {
		Passed bool `json:"passed"`
	} `json:"smart_status"`
	NVMe *struct {
		CriticalWarning int    `json:"critical_warning"`
		AvailableSpare  int    `json:"available_spare"`
		SpareThreshold  int    `json:"available_spare_threshold"`
		PercentageUsed  int    `json:"percentage_used"`
		MediaErrors     uint64 `json:"media_errors"`
	} `json:"nvme_smart_health_information_log"`
	ATA *struct {
		Table []struct {
			ID  int `json:"id"`
			Raw struct {
				Value uint64 `json:"value"`
			} `json:"raw"`
		} `json:"table"`
	} `json:"ata_smart_attributes"`
}

// smartctlOpenFailed는 smartctl exit status의 bit 1이다. 장치를 열지 못했다는 뜻이고, root가 아닐 때 흔하다.
// smartctlCommandFailed는 bit 2로, SMART 명령이 실패했거나 SMART 자료의 checksum이 맞지 않는다는 뜻이다.
const (
	smartctlOpenFailed    = 1 << 1
	smartctlCommandFailed = 1 << 2
)

// parseSmartctlReport는 smartctl --json -H -A의 출력이다. exit status는 bit mask라 0이 아니어도 판정 값은 읽는다.
func parseSmartctlReport(name string, data []byte) (checkStorageDevice, error) {
	var report smartctlReport
	if err := json.Unmarshal(data, &report); err != nil {
		return checkStorageDevice{}, fmt.Errorf("smartctl %s: %w", name, err)
	}
	message := func(fallback string) error {
		if messages := report.Smartctl.Messages; len(messages) > 0 {
			fallback = messages[0].String
		}
		return fmt.Errorf("smartctl %s: %s", name, fallback)
	}
	if report.Smartctl.ExitStatus&smartctlOpenFailed != 0 {
		return checkStorageDevice{}, message("open failed")
	}
	// 판정 값이 하나도 없으면 정상으로 셀 근거가 없다. bit 2가 함께 와도 판정 값이 있으면 일부 log만 읽지 못한 것이다.
	if report.SmartStatus == nil && report.NVMe == nil && report.ATA == nil {
		if report.Smartctl.ExitStatus&smartctlCommandFailed != 0 {
			return checkStorageDevice{}, message("SMART command failed")
		}
		return checkStorageDevice{}, message("no SMART health data")
	}
	device := checkStorageDevice{Name: name, Model: report.ModelName, Wear: -1}
	if report.SmartStatus != nil {
		device.Failing = !report.SmartStatus.Passed
	}
	if nvme := report.NVMe; nvme != nil {
		device.Wear, device.MediaErrors = nvme.PercentageUsed, nvme.MediaErrors
		device.SpareLow = nvme.SpareThreshold > 0 && nvme.AvailableSpare < nvme.SpareThreshold
	}
	if ata := report.ATA; ata != nil {
		for _, attribute := range ata.Table {
			switch attribute.ID {
			case 5:
				device.Reallocated = attribute.Raw.Value
			case 197:
				device.Pending = attribute.Raw.Value
			case 198:
				device.Uncorrectable = attribute.Raw.Value
			}
		}
	}
	return device, nil
}

// parseDiskutilSMART는 diskutil info -plist 한 장치다. SMARTStatus가 Verified나 Failing이 아니면 SMART를 주지 않는 장치라 뺀다.
// NVMe 값은 diskutil이 "보장하지 않는다"고 이름 붙인 dict에 있어, 없으면 수명은 모르는 값으로 둔다.
func parseDiskutilSMART(info map[string]any) (checkStorageDevice, bool) {
	status, _ := info["SMARTStatus"].(string)
	if status != "Verified" && status != "Failing" {
		return checkStorageDevice{}, false
	}
	device := checkStorageDevice{Wear: -1, Failing: status == "Failing"}
	device.Name, _ = info["DeviceIdentifier"].(string)
	device.Model, _ = info["MediaName"].(string)
	keys, _ := info["SMARTDeviceSpecificKeysMayVaryNotGuaranteed"].(map[string]any)
	if used, ok := keys["PERCENTAGE_USED"].(int64); ok {
		device.Wear = int(used)
	}
	if errors, ok := keys["MEDIA_ERRORS_0"].(int64); ok && errors > 0 {
		device.MediaErrors = uint64(errors)
	}
	spare, spareOK := keys["AVAILABLE_SPARE"].(int64)
	threshold, thresholdOK := keys["AVAILABLE_SPARE_THRESHOLD"].(int64)
	device.SpareLow = spareOK && thresholdOK && threshold > 0 && spare < threshold
	return device, true
}

// sasMediaDetail은 미디어 오류 줄에 덧붙이는 grown defect 수와 가동 시간이다. 같은 미디어 오류라도 결함이 늘고 있는지, 오래 쓴
// 디스크인지에 따라 교체를 서두를지가 달라진다.
func sasMediaDetail(sas *checkSASHealth) string {
	if sas == nil {
		return ""
	}
	var parts []string
	if sas.GrownDefects != nil {
		parts = append(parts, T("check.storage.sas_defects", *sas.GrownDefects))
	}
	if powerOn, ok := sas.powerOn(); ok {
		parts = append(parts, T("check.storage.sas_power_on", svcFormatUptime(powerOn)))
	}
	if len(parts) == 0 {
		return ""
	}
	return " (" + strings.Join(parts, ", ") + ")"
}

// ataCount는 디스크가 주지 않은 카운터를 0으로 센다.
func ataCount(value *uint64) uint64 {
	if value == nil {
		return 0
	}
	return *value
}
