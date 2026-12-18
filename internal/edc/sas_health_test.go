package edc

import (
	"errors"
	"strings"
	"testing"
)

// 아래 log page는 PERC H730P Mini를 거쳐 실제 SAS 디스크가 돌려준 값이다. 같은 디스크를 smartctl 7.4 -x -d megaraid,N으로
// 읽은 값과 맞췄다. sasToshiba는 미디어 오류 16건이 있는 TOSHIBA AL13SXB60ENY(읽기·verify 정정 불가 16, 비매체 오류 3, 36 °C,
// 가동 73346시간, grown defect 0)이고, sasSeagate는 SEAGATE ST300MP0026이다. Seagate의 background scan page는 14584바이트라
// 버퍼에 첫 parameter만 들어온 응답이다.
var (
	sasToshiba = map[byte]string{
		0x00: "0000000f0001020305060d0e0f1015181a2f38",
		0x02: "0200003e000000040000000000010004000000010002000400000001000300040000000100040004000000180005000a0000000016375f34aa000006000400000000",
		0x03: "0300003e0000000400000000000100040000fbfb000200040000fc0b000300040000fbfb000400040014a39f0005000a00000007c63357e8da000006000400000010",
		0x05: "0500003e000000040000000000010004000000000002000400000010000300040000000000040004000005100005000a00000000efa0f72d72000006000400000010",
		0x06: "060000080000000400000003",
		0x0d: "0d00000c000043020024000143020041",
		0x15: "150004a80000030c0043269200080bf400000000",
		0x2f: "2f0000080000030400002441",
	}
	sasSeagate = map[byte]string{
		0x00: "000000110002030506080d0e0f1015181a2f37383e",
		0x02: "0200003400010204000000000002020400000000000302040000000000040204000000000005020800000ed92f6ab3780006020400000000",
		0x03: "0300003c000002045d0cd63600010204000000540002020400000000000302045d0cd68a000402040000005400050208000004cd244ecd200006020400000000",
		0x05: "0500003c00000204a8fdecef0001020400000108000202040000000000030204a8fdedf700040204000001090005020800003a87094b8d480006020400000000",
		0x06: "060000080000020400000221",
		0x0d: "0d00000c00000302001e00010302003c",
		0x15: "950038f80000030c0045553b0008022400000224",
		0x2f: "2f0000300000030800001e4438000000004003080000000000000000004103080000000000000000004203080000000000000000",
	}
	// sasDefectNone은 READ DEFECT DATA(10) 헤더다. GLISTV가 켜진 block format 목록이고 길이는 0이다.
	sasDefectNone = "000c0000"
)

// sasDevice는 page마다 정해진 응답을 주는 디스크다. 받은 명령을 기록한다.
type sasDevice struct {
	pages  map[byte]string
	defect string
	fail   map[byte]bool
	sent   [][]byte
}

func (device *sasDevice) command(t *testing.T) func(cdb, data []byte) error {
	return func(cdb, data []byte) error {
		device.sent = append(device.sent, append([]byte(nil), cdb...))
		var text string
		switch cdb[0] {
		case scsiLogSense:
			if cdb[2]&0xc0 != 0x40 || cdb[1] != 0 {
				t.Fatalf("LOG SENSE가 누적 값이 아니거나 값을 저장한다: %x", cdb)
			}
			page := cdb[2] & 0x3f
			if device.fail[page] {
				return errors.New("MFI status 0x2d")
			}
			text = device.pages[page]
		case scsiReadDefect10:
			text = device.defect
		default:
			t.Fatalf("보내지 않을 명령이다: %x", cdb)
		}
		if text == "" {
			return errors.New("MFI status 0x2d")
		}
		copy(data, megaraidBytes(t, text))
		return nil
	}
}

func sasValue[T comparable](value *T) any {
	if value == nil {
		return nil
	}
	return *value
}

func TestReadSASHealthMatchesSmartctl(t *testing.T) {
	toshiba := &sasDevice{pages: sasToshiba, defect: sasDefectNone}
	health := readSASHealth(toshiba.command(t))
	if health == nil {
		t.Fatal("health = nil")
	}
	for name, got := range map[string][2]any{
		"read":        {sasValue(health.ReadUncorrected), uint64(16)},
		"write":       {sasValue(health.WriteUncorrected), uint64(0)},
		"verify":      {sasValue(health.VerifyUncorrected), uint64(16)},
		"non-medium":  {sasValue(health.NonMedium), uint64(3)},
		"temperature": {sasValue(health.Temperature), 36},
		"trip":        {sasValue(health.Trip), 65},
		"defects":     {sasValue(health.GrownDefects), uint64(0)},
		"ie":          {sasValue(health.IE), [2]byte{0, 0}},
	} {
		if got[0] != got[1] {
			t.Errorf("%s = %v, want %v", name, got[0], got[1])
		}
	}
	// smartctl은 4400775분(73346시간)을 적었다. 몇 분 뒤에 읽은 응답이다.
	if powerOn, ok := health.powerOn(); !ok || int(powerOn.Hours()) != 73346 {
		t.Errorf("power on = %v", powerOn)
	}
	if health.failing() || health.hot() {
		t.Errorf("healthy disk: failing %v, hot %v", health.failing(), health.hot())
	}

	seagate := &sasDevice{pages: sasSeagate, defect: sasDefectNone}
	health = readSASHealth(seagate.command(t))
	if sasValue(health.ReadUncorrected) != uint64(0) || sasValue(health.NonMedium) != uint64(0x221) || sasValue(health.Temperature) != 30 ||
		sasValue(health.Trip) != 60 || sasValue(health.PowerOnMinutes) != uint64(0x45553b) {
		t.Fatalf("seagate = %+v", health)
	}
}

func TestReadSASHealthAsksOnlySupportedPages(t *testing.T) {
	// 지원 목록에 0x03만 있으면 다른 page는 요청하지 않는다. 실패한 page와 grown list를 주지 않은 응답은 0이 아니라 모르는 값이다.
	device := &sasDevice{pages: map[byte]string{0x00: "000000010300", 0x03: sasToshiba[0x03]}, defect: "00040000"}
	health := readSASHealth(device.command(t))
	for _, cdb := range device.sent {
		if cdb[0] == scsiLogSense && cdb[2]&0x3f != 0x00 && cdb[2]&0x3f != 0x03 {
			t.Fatalf("지원하지 않는 page를 요청했다: %x", cdb)
		}
	}
	if sasValue(health.ReadUncorrected) != uint64(16) || health.VerifyUncorrected != nil || health.IE != nil || health.GrownDefects != nil {
		t.Fatalf("health = %+v", health)
	}

	failing := &sasDevice{pages: sasToshiba, defect: sasDefectNone, fail: map[byte]bool{0x05: true}}
	if health := readSASHealth(failing.command(t)); health.VerifyUncorrected != nil || sasValue(health.ReadUncorrected) != uint64(16) {
		t.Fatalf("failed page = %+v", health)
	}
	if health := readSASHealth((&sasDevice{}).command(t)); health != nil {
		t.Fatalf("지원 목록을 읽지 못했는데 %+v", health)
	}
}

func TestSASLogParsing(t *testing.T) {
	// 10바이트 counter는 앞자리가 0일 때만 읽는다.
	if value := sasCounter([]byte{0, 0, 0, 0, 0, 0, 0, 0, 1, 2}); value == nil || *value != 0x102 {
		t.Fatalf("10-byte counter = %v", value)
	}
	if sasCounter([]byte{1, 0, 0, 0, 0, 0, 0, 0, 0}) != nil || sasCounter(nil) != nil {
		t.Fatal("읽을 수 없는 counter를 읽었다")
	}
	// page 번호가 다르거나 parameter가 page 밖으로 넘치면 그 parameter는 버린다.
	if _, ok := parseSASLogParameters(megaraidBytes(t, sasToshiba[0x03]), 0x02); ok {
		t.Fatal("다른 page를 읽었다")
	}
	if parameters, _ := parseSASLogParameters(megaraidBytes(t, "0300000c00000004000000050001000a0000"), 0x03); len(parameters) != 1 {
		t.Fatalf("parameters = %v", parameters)
	}
	// page 길이가 버퍼보다 길어 끝이 0으로 채워져도 앞에서 읽은 parameter 0을 덮어쓰지 않는다.
	padded := append(megaraidBytes(t, sasToshiba[0x15]), make([]byte, 64)...)
	if parameters, _ := parseSASLogParameters(padded, 0x15); len(parameters[0x0000]) != 12 {
		t.Fatalf("background scan = %x", parameters[0x0000])
	}
	if sasTemperature([]byte{0, 0xff}) != nil {
		t.Fatal("0xFF를 온도로 읽었다")
	}
	for header, want := range map[string]any{"000c0010": uint64(2), "0008000c": uint64(3), "00040010": nil, "000e0010": nil} {
		if got := sasValue(parseSASDefectHeader(megaraidBytes(t, header))); got != want {
			t.Fatalf("defect %s = %v, want %v", header, got, want)
		}
	}
}

func TestCheckStorageJudgesSASHealth(t *testing.T) {
	defects, hours, hot, trip := uint64(0), uint64(73346*60), 70, 65
	toshiba := &checkSASHealth{GrownDefects: &defects, PowerOnMinutes: &hours, IE: &[2]byte{}}
	controller := checkRAIDController{Name: "MegaRAID host0", Disks: []checkRAIDDisk{
		{Slot: 0, Model: "TOSHIBA AL13SXB60ENY", State: 0x18, MediaErrors: 16, SAS: toshiba},
		{Slot: 1, Model: "TOSHIBA AL13SXB60ENY", State: 0x18, SAS: &checkSASHealth{IE: &[2]byte{}}},
	}, Volumes: []checkRAIDVolume{{Target: 0, State: 3}}}
	result := checkStorageResult(checkFacts{Storage: checkStorage{RAID: []checkRAIDController{controller}}})
	// 미디어 오류 줄 하나에 grown defect와 가동 시간을 덧붙이고, log page의 정정 불가 오류로 줄을 더 만들지 않는다.
	if result.Status != StatusWarn || len(strings.Split(result.Summary, "; ")) != 1 || !strings.Contains(result.Summary, "16 media errors (0 grown defects, on for 3056d 2h") {
		t.Fatalf("media errors = %+v", result)
	}

	grown, failing := uint64(12), &checkSASHealth{IE: &[2]byte{0x5d, 0x10}}
	controller.Disks = []checkRAIDDisk{
		{Slot: 0, Model: "A", State: 0x18, PredFail: 1, SAS: failing},
		{Slot: 1, Model: "B", State: 0x18, SAS: &checkSASHealth{GrownDefects: &grown, Temperature: &hot, Trip: &trip}},
		{Slot: 2, Model: "C", State: 0x18, SAS: &checkSASHealth{IE: &[2]byte{0x0b, 0x01}}},
	}
	result = checkStorageResult(checkFacts{Storage: checkStorage{RAID: []checkRAIDController{controller}}})
	for _, want := range []string{"slot 0 (A): SMART predicts a failure (ASC 0x5d, ASCQ 0x10)", "12 grown defects", "70 °C, at or above its trip temperature of 65 °C", "slot 2 (C): SMART warning (ASC 0x0b, ASCQ 0x01)"} {
		if result.Status != StatusFail || !strings.Contains(result.Summary, want) {
			t.Fatalf("%q가 없다: %+v", want, result)
		}
	}
	// 컨트롤러의 고장 예측 횟수와 ASC 0x5D는 같은 사건이라 한 줄만 남긴다.
	if strings.Contains(result.Summary, "predictive failure reports") {
		t.Fatalf("고장 예측을 두 번 적었다: %q", result.Summary)
	}
	// smartctl이 같은 디스크를 실패로 판정했으면 그 줄에 맡기고, 통과로 읽었거나 다른 디스크만 읽었으면 edc가 읽은 IE를 판정한다.
	controller.Disks[0].ID, controller.Disks[2].ID = 0, 2
	failed := []checkStorageDevice{{Name: "/dev/bus/0 [megaraid,0]", Wear: -1, Failing: true}}
	result = checkStorageResult(checkFacts{Storage: checkStorage{Devices: failed, RAID: []checkRAIDController{controller}}})
	if strings.Contains(result.Summary, "slot 0 (A): SMART predicts") || !strings.Contains(result.Summary, "1 predictive failure reports") ||
		!strings.Contains(result.Summary, "slot 2 (C): SMART warning") || result.Status != StatusFail {
		t.Fatalf("smartctl failed = %+v", result)
	}
	passed := []checkStorageDevice{{Name: "/dev/bus/0 [megaraid,0]", Wear: -1}}
	result = checkStorageResult(checkFacts{Storage: checkStorage{Devices: passed, RAID: []checkRAIDController{controller}}})
	if !strings.Contains(result.Summary, "slot 0 (A): SMART predicts") || result.Status != StatusFail {
		t.Fatalf("smartctl passed = %+v", result)
	}
}

func TestPrintInfoRAIDShowsSASHealth(t *testing.T) {
	health := readSASHealth((&sasDevice{pages: sasToshiba, defect: sasDefectNone}).command(t))
	controllers := []checkRAIDController{{
		Name:    "MegaRAID host0",
		Battery: parseMegaRAIDBBU(megaraidBytes(t, megaraidBBUFailed)),
		Volumes: []checkRAIDVolume{{Target: 0, State: 3, CacheKnown: true, DefaultCache: 5, CurrentCache: 4}},
		Disks:   []checkRAIDDisk{{Slot: 0, Model: "TOSHIBA AL13SXB60ENY", State: 0x18, MediaErrors: 16, SAS: health}, {Slot: 1, Model: "SSD", State: 0x18, SATA: true}},
	}}
	var output strings.Builder
	printInfoRAID(&output, controllers, false)
	for _, want := range []string{"RAID Controllers", "MegaRAID host0", "battery: capacity low", "virtual disk 0", "write-through (fell back from write-back)",
		"slot 0", "media errors 16", "SMART ok", "36 °C", "73346 power-on hours", "uncorrected reads 16", "uncorrected writes 0", "uncorrected verifies 16", "grown defects 0",
		"slot 1"} {
		if !strings.Contains(output.String(), want) {
			t.Fatalf("%q가 없다:\n%s", want, output.String())
		}
	}
	var none strings.Builder
	if printInfoRAID(&none, nil, false); none.Len() != 0 {
		t.Fatalf("컨트롤러가 없는데 %q", none.String())
	}
}
