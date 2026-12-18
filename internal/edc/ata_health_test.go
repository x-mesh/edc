package edc

import (
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"testing"
)

// 아래 sector는 PERC H730P Mini 뒤의 Intel SSDSC2KG960G8R이 ATA PASS-THROUGH(16)로 돌려준 SMART READ DATA와 READ THRESHOLDS다.
// 속성 5·197·198은 0, 9는 65552, 194는 22 °C이고, 임계값이 있는 pre-fail 속성은 모두 임계값보다 위에 있다.
const (
	ataIntelData       = "0100010e008282ffffffff0000000533006464000000000000000932006464100001000000000c320064641f0000000000000d1e005a53ffffffffffff00aa3300646400000000000000ae3200646417000000000000b33300646400000000000000b432006464fc2f0000000000b53a00646400000000000000b63a00646400000000000000b83200646400000000000000c22200646416000000000000c33200646400000000000000c51200646400000000000000c61000646400000000000000c73e00646400000000000000c933006464e709ffff230000ca2700646400000000000000e13200646441ac4100000000e23200646466060000000000e33200646446000000000000e43200646459033c00000000e83300646400000000000000e93200646441ac4100000000ea3200646400000000000000f13200646441ac4100000000f2320064641e73a000000000f5320063636300000000000000000000000000000000000002009000007903000180013c3c0000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000072"
	ataIntelThresholds = "01000127000000000000000000000501000000000000000000000900000000000000000000000c00000000000000000000000d0000000000000000000000aa0a00000000000000000000ae0000000000000000000000b30a00000000000000000000b40000000000000000000000b50000000000000000000000b60000000000000000000000b80000000000000000000000c20000000000000000000000c30000000000000000000000c50000000000000000000000c60000000000000000000000c70000000000000000000000c90a00000000000000000000ca0000000000000000000000e10000000000000000000000e20000000000000000000000e30000000000000000000000e40000000000000000000000e80a00000000000000000000e90000000000000000000000ea0000000000000000000000f10000000000000000000000f20000000000000000000000f5000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000001e"
)

// ataDevice는 SMART 명령마다 정해진 응답을 주는 SATA 디스크다. 받은 명령을 기록한다.
type ataDevice struct {
	data, thresholds string
	logPages         uint16
	statistics       []byte
	fail             map[byte]bool
	sent             [][2]byte
}

func (device *ataDevice) command(t *testing.T) func(feature, log byte, data []byte) error {
	return func(feature, log byte, data []byte) error {
		if err := ataSMARTReadOnly(feature, log, len(data)/ataSectorSize); err != nil {
			t.Fatalf("보내지 않을 명령이다: %v", err)
		}
		device.sent = append(device.sent, [2]byte{feature, log})
		if device.fail[feature] {
			return errors.New("MFI status 0x2d")
		}
		switch {
		case feature == ataSMARTReadData:
			copy(data, megaraidBytes(t, device.data))
		case feature == ataSMARTReadThresholds:
			copy(data, megaraidBytes(t, device.thresholds))
		case log == ataLogDirectory:
			ataLE.PutUint16(data[2*ataLogDeviceStat:], device.logPages)
		default:
			copy(data, device.statistics)
		}
		return nil
	}
}

// ataStatistics는 Device Statistics 8 page다. 값이 있는 통계는 supported와 valid bit를 켠다.
func ataStatistics(values map[[2]int]uint64) []byte {
	statistics := make([]byte, ataSectorSize*ataDeviceStatPages)
	for page := range ataDeviceStatPages {
		statistics[page*ataSectorSize] = 1
		statistics[page*ataSectorSize+2] = byte(page)
	}
	for at, value := range values {
		ataLE.PutUint64(statistics[at[0]*ataSectorSize+at[1]:], 3<<62|value)
	}
	return statistics
}

// ataIntelStatistics는 같은 디스크의 Device Statistics에서 온도(page 5, 22 °C)와 수명 사용률(page 7, 1%)만 옮긴 것이다.
func ataIntelStatistics() []byte {
	return ataStatistics(map[[2]int]uint64{{5, 8}: 22, {7, 8}: 1})
}

func ataSet(t *testing.T, text string, offset int, value byte) string {
	t.Helper()
	data := megaraidBytes(t, text)
	data[offset] = value
	var sum byte
	for _, b := range data[:ataSectorSize-1] {
		sum += b
	}
	data[ataSectorSize-1] = -sum
	return hex.EncodeToString(data)
}

func TestReadATAHealthIntelSSD(t *testing.T) {
	device := &ataDevice{data: ataIntelData, thresholds: ataIntelThresholds, logPages: 8, statistics: ataIntelStatistics()}
	health := readATAHealth(device.command(t))
	if health == nil {
		t.Fatal("health = nil")
	}
	for name, got := range map[string][2]any{
		"reallocated":   {sasValue(health.Reallocated), uint64(0)},
		"pending":       {sasValue(health.Pending), uint64(0)},
		"uncorrectable": {sasValue(health.Uncorrectable), uint64(0)},
		"power on":      {sasValue(health.PowerOnHours), uint64(65552)},
		"temperature":   {sasValue(health.Temperature), 22},
		"wear":          {sasValue(health.Wear), 1},
	} {
		if got[0] != got[1] {
			t.Errorf("%s = %v, want %v", name, got[0], got[1])
		}
	}
	if !health.Judged || len(health.Failing) != 0 {
		t.Errorf("judged %v, failing %v", health.Judged, health.Failing)
	}
}

func TestReadATAHealthPartialAnswers(t *testing.T) {
	// 속성 표의 checksum이 틀리면 0이 아니라 읽지 못한 것이다.
	broken := megaraidBytes(t, ataIntelData)
	broken[100]++
	if readATAHealth((&ataDevice{data: hex.EncodeToString(broken), thresholds: ataIntelThresholds}).command(t)) != nil {
		t.Fatal("checksum이 틀린 속성 표를 읽었다")
	}
	// 임계값을 읽지 못하면 판정하지 않고, Device Statistics가 8 page보다 짧으면 요청하지 않고 속성 194의 온도를 쓴다.
	device := &ataDevice{data: ataIntelData, thresholds: ataIntelThresholds, logPages: 1, fail: map[byte]bool{ataSMARTReadThresholds: true}}
	health := readATAHealth(device.command(t))
	if health.Judged || health.Wear != nil || sasValue(health.Temperature) != 22 {
		t.Fatalf("health = %+v", health)
	}
	if slices.Contains(device.sent, [2]byte{ataSMARTReadLog, ataLogDeviceStat}) {
		t.Fatal("없는 Device Statistics page를 요청했다")
	}
	// 임계값 명령은 성공했지만 sector의 checksum이 틀리면 판정하지 않는다.
	thresholds := megaraidBytes(t, ataIntelThresholds)
	thresholds[10]++
	health = readATAHealth((&ataDevice{data: ataIntelData, thresholds: hex.EncodeToString(thresholds)}).command(t))
	if health == nil || health.Judged || health.Failing != nil {
		t.Fatalf("broken thresholds = %+v", health)
	}
	// supported나 valid bit가 꺼진 통계는 읽지 않는다.
	statistics := ataIntelStatistics()
	statistics[7*ataSectorSize+8+7] = 0x80
	health = readATAHealth((&ataDevice{data: ataIntelData, thresholds: ataIntelThresholds, logPages: 8, statistics: statistics}).command(t))
	if health.Wear != nil {
		t.Fatalf("valid bit가 꺼진 수명을 읽었다: %d", *health.Wear)
	}
}

func TestATAFailingAttributes(t *testing.T) {
	// 속성 5(pre-fail, 임계값 1)의 현재 값을 1로 내리면 고장이고, 속성 9(advisory, 임계값 0)는 값이 낮아도 판정하지 않는다.
	// 속성 5는 표의 두 번째 항목이라 현재 값이 offset 2+12+3에 있다.
	data := ataSet(t, ataIntelData, 2+12+3, 1)
	health := readATAHealth((&ataDevice{data: data, thresholds: ataIntelThresholds}).command(t))
	if !slices.Equal(health.Failing, []int{5}) || health.failingNames() != "5" {
		t.Fatalf("failing = %v", health.Failing)
	}
	// 현재 값 0과 0xFE 이상은 ATA가 유효한 값으로 정하지 않았다.
	for _, value := range []byte{0, 0xfe} {
		health = readATAHealth((&ataDevice{data: ataSet(t, ataIntelData, 2+12+3, value), thresholds: ataIntelThresholds}).command(t))
		if len(health.Failing) != 0 {
			t.Fatalf("value 0x%x: failing = %v", value, health.Failing)
		}
	}
}

func TestATASMARTCommandsAreReadOnly(t *testing.T) {
	cdb := ataSMARTCDB(ataSMARTReadLog, ataLogDeviceStat, 8)
	if len(cdb) != 16 || cdb[0] != 0x85 || cdb[1] != 0x08 || cdb[2] != 0x0e || cdb[4] != 0xd5 || cdb[6] != 8 || cdb[8] != 0x04 ||
		cdb[10] != 0x4f || cdb[12] != 0xc2 || cdb[14] != 0xb0 {
		t.Fatalf("cdb = %x", cdb)
	}
	// SMART 끄기(0xD9), 자가 진단(0xD4), log 쓰기(0xD6), 다른 log, 잘못된 길이는 거절한다.
	for _, bad := range []struct {
		feature, log byte
		sectors      int
	}{{0xd9, 0, 1}, {0xd4, 0, 1}, {0xd6, 0x04, 1}, {0xd5, 0x80, 1}, {0xd5, 0x04, 9}, {0xd0, 0, 2}, {0xd0, 1, 1}, {0xd0, 0, 0}} {
		if err := ataSMARTReadOnly(bad.feature, bad.log, bad.sectors); err == nil || !strings.Contains(err.Error(), "not a read-only command") {
			t.Fatalf("%+v: %v", bad, err)
		}
	}
	for _, good := range []struct {
		feature, log byte
		sectors      int
	}{{0xd0, 0, 1}, {0xd1, 0, 1}, {0xd5, 0, 1}, {0xd5, 4, 8}} {
		if err := ataSMARTReadOnly(good.feature, good.log, good.sectors); err != nil {
			t.Fatalf("%+v: %v", good, err)
		}
	}
}

func TestCheckStorageJudgesATAHealth(t *testing.T) {
	zero, two, wear := uint64(0), uint64(2), 95
	controller := checkRAIDController{Name: "MegaRAID host0", Disks: []checkRAIDDisk{
		{ID: 0, Slot: 0, Model: "SSD", State: 0x18, SATA: true, ATA: &checkATAHealth{Reallocated: &zero, Pending: &zero, Uncorrectable: &zero, Judged: true}},
	}, Volumes: []checkRAIDVolume{{Target: 0, State: 3}}}
	result := checkStorageResult(checkFacts{Storage: checkStorage{RAID: []checkRAIDController{controller}}})
	if result.Status != StatusPass {
		t.Fatalf("healthy = %+v", result)
	}

	controller.Disks = []checkRAIDDisk{
		{ID: 0, Slot: 0, Model: "A", State: 0x18, SATA: true, PredFail: 1, ATA: &checkATAHealth{Failing: []int{5, 184}, Judged: true}},
		{ID: 1, Slot: 1, Model: "B", State: 0x18, SATA: true, ATA: &checkATAHealth{Reallocated: &two, Pending: &zero, Uncorrectable: &zero, Wear: &wear}},
	}
	result = checkStorageResult(checkFacts{Storage: checkStorage{RAID: []checkRAIDController{controller}}})
	for _, want := range []string{"slot 0 (A): SMART attribute 5, 184 is at or below its failure threshold", "slot 1 (B): reallocated 2, pending 0, uncorrectable 0", "slot 1 (B): 95% of the rated write endurance"} {
		if result.Status != StatusFail || !strings.Contains(result.Summary, want) {
			t.Fatalf("%q가 없다: %+v", want, result)
		}
	}
	// 컨트롤러의 고장 예측 횟수와 임계값 아래의 속성은 같은 사건이라 한 줄만 남긴다.
	if strings.Contains(result.Summary, "predictive failure reports") {
		t.Fatalf("고장 예측을 두 번 적었다: %q", result.Summary)
	}
	// smartctl이 같은 디스크를 읽었으면 섹터와 고장 판정은 smartctl 줄에 맡기고, smartctl이 읽지 않는 수명은 그대로 판정한다.
	smart := []checkStorageDevice{{Name: "/dev/bus/0 [megaraid,0]", Wear: -1, Failing: true}, {Name: "/dev/bus/0 [megaraid,1]", Wear: -1, Reallocated: 2}}
	result = checkStorageResult(checkFacts{Storage: checkStorage{Devices: smart, RAID: []checkRAIDController{controller}}})
	if strings.Contains(result.Summary, "SMART attribute") || strings.Contains(result.Summary, "slot 1 (B): reallocated") ||
		!strings.Contains(result.Summary, "slot 1 (B): 95%") {
		t.Fatalf("smartctl = %+v", result)
	}
	// smartctl이 재할당만 보고하고 edc는 대기 섹터도 읽었으면, smartctl 줄에 없는 값이 있어 edc가 경고한다.
	one := uint64(1)
	controller.Disks[1].ATA.Pending = &one
	result = checkStorageResult(checkFacts{Storage: checkStorage{Devices: smart, RAID: []checkRAIDController{controller}}})
	if !strings.Contains(result.Summary, "slot 1 (B): reallocated 2, pending 1") {
		t.Fatalf("smartctl with fewer sectors = %+v", result)
	}
	controller.Disks[1].ATA.Pending = &zero
	// smartctl이 디스크를 읽었지만 속성 표를 주지 않아 섹터가 0이면, edc가 읽은 섹터로 경고한다.
	smart[1].Reallocated = 0
	result = checkStorageResult(checkFacts{Storage: checkStorage{Devices: smart, RAID: []checkRAIDController{controller}}})
	if !strings.Contains(result.Summary, "slot 1 (B): reallocated 2") {
		t.Fatalf("smartctl without sectors = %+v", result)
	}
}

func TestPrintInfoRAIDShowsATAHealth(t *testing.T) {
	health := readATAHealth((&ataDevice{data: ataIntelData, thresholds: ataIntelThresholds, logPages: 8, statistics: ataIntelStatistics()}).command(t))
	controllers := []checkRAIDController{{Name: "MegaRAID host0", Disks: []checkRAIDDisk{{Slot: 0, Model: "SSDSC2KG960G8R", State: 0x18, SATA: true, ATA: health}}}}
	var output strings.Builder
	printInfoRAID(&output, controllers, false)
	for _, want := range []string{"SSDSC2KG960G8R", "SMART ok", "22 °C", "65552 power-on hours", "1% endurance used", "reallocated 0", "pending 0", "uncorrectable 0"} {
		if !strings.Contains(output.String(), want) {
			t.Fatalf("%q가 없다:\n%s", want, output.String())
		}
	}
}
