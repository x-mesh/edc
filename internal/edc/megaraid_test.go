package edc

import (
	"encoding/hex"
	"errors"
	"strings"
	"testing"
)

// 아래 응답은 Dell PERC H730P Mini(Linux megaraid_sas 07.710.50.00-rh1)가 실제로 돌려준 값이다. megaraidBBUGood은 정상 배터리,
// megaraidBBUFailed는 커널이 "Battery has failed"를 남긴 호스트의 배터리다(전압 2mV, fw_status 0x802).
const (
	megaraidBBUGood   = "0201340f00002a00000000000000000000000000000000000000000000000000" + "28015b0001009a01c70101010000000000000000000000000000000000000000"
	megaraidBBUFailed = "0201020000003100020800000000000000000000000000000000000000000000" + "28010a00030021005b0101010000000000000000000000000000000000000000"
	// VD 속성: 기본 캐시 0x05(write-back, read-ahead). 정상 호스트는 현재도 0x05이고, 배터리가 고장 난 호스트는 0x04다.
	megaraidPropsWriteBack    = "000003005644310000000000000000000000000005000005000000fe00000000"
	megaraidPropsWriteThrough = "000003000000000000000000000000000000000005000004010000fe00000000"
)

func megaraidBytes(t *testing.T, text string) []byte {
	t.Helper()
	data, err := hex.DecodeString(text)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestParseMegaRAIDBattery(t *testing.T) {
	good := parseMegaRAIDBBU(megaraidBytes(t, megaraidBBUGood))
	if good == nil || good.Type != 2 || good.Status != 0 || !good.SOHGood || len(good.problems()) != 0 {
		t.Fatalf("good = %+v, problems %v", good, good.problems())
	}
	failed := parseMegaRAIDBBU(megaraidBytes(t, megaraidBBUFailed))
	// voltage low는 BBU의 불량 기준에 들지 않는다. capacity low(bit 11)가 불량 근거다. 이 배터리의 is_SOH_good은 1이다.
	if problems := failed.problems(); failed.Status != 0x802 || !failed.SOHGood || strings.Join(problems, ",") != "capacity low" {
		t.Fatalf("failed = %+v, problems %v", failed, problems)
	}
	// iBBU는 문서에 적은 대로 전압 저하, 방전, learn cycle 요청·진행도 경고한다. 충전 중(bit 3)과 learn cycle 실패(bit 7)는 보지 않는다.
	iBBU := checkRAIDBattery{Type: 1, Status: 1<<1 | 1<<3 | 1<<4 | 1<<5 | 1<<6 | 1<<7, SOHGood: true}
	if problems := iBBU.problems(); strings.Join(problems, ",") != "voltage low,discharging,learn cycle requested,learn cycle active" {
		t.Fatalf("iBBU problems = %v", problems)
	}
	// BBU는 같은 비트가 켜져 있어도 경고하지 않는다.
	if problems := (checkRAIDBattery{Type: 2, Status: iBBU.Status, SOHGood: true}).problems(); len(problems) != 0 {
		t.Fatalf("BBU problems = %v", problems)
	}
	for bit, name := range map[uint32]string{0: "pack missing", 10: "replace pack", 11: "capacity low"} {
		for _, kind := range []uint8{1, 2} {
			if problems := (checkRAIDBattery{Type: kind, Status: 1 << bit, SOHGood: true}).problems(); strings.Join(problems, ",") != name {
				t.Fatalf("type %d bit %d: problems = %v", kind, bit, problems)
			}
		}
	}
	if soh := (checkRAIDBattery{Type: 2, SOHGood: false}).problems(); len(soh) != 1 {
		t.Fatalf("SOH problems = %v", soh)
	}
	none := make([]byte, megaraidBBUSize)
	if parseMegaRAIDBBU(none) != nil || parseMegaRAIDBBU(none[:10]) != nil {
		t.Fatal("배터리 종류가 없음인 응답을 배터리로 읽었다")
	}
}

func TestParseMegaRAIDVolumes(t *testing.T) {
	list := make([]byte, megaraidLDListSize)
	list[0] = 2
	list[8], list[8+4] = 0, 3
	list[24], list[24+4] = 1, 2
	volumes, err := parseMegaRAIDLDList(list)
	if err != nil || len(volumes) != 2 || volumes[1] != (checkRAIDVolume{Target: 1, State: 2}) {
		t.Fatalf("volumes = %+v, err %v", volumes, err)
	}
	if megaraidLDState(volumes[1].State) != "degraded" {
		t.Fatalf("state = %s", megaraidLDState(volumes[1].State))
	}
	parseMegaRAIDLDProps(&volumes[0], megaraidBytes(t, megaraidPropsWriteBack))
	parseMegaRAIDLDProps(&volumes[1], megaraidBytes(t, megaraidPropsWriteThrough))
	if volumes[0].writeThrough() || !volumes[1].writeThrough() {
		t.Fatalf("writeThrough = %v, %v", volumes[0].writeThrough(), volumes[1].writeThrough())
	}
	if (checkRAIDVolume{DefaultCache: 1}).writeThrough() {
		t.Fatal("캐시 정책을 읽지 못한 VD를 write-through로 판정했다")
	}
	if _, err := parseMegaRAIDLDList([]byte{9, 0, 0, 0, 0, 0, 0, 0}); err == nil {
		t.Fatal("잘린 LD 목록을 오류 없이 읽었다")
	}
}

func megaraidPDInfo(id, slot int, vendor, product string, state uint16, media, pred uint32) []byte {
	data := make([]byte, megaraidPDInfoSize)
	megaraidLE.PutUint16(data[0:], uint16(id))
	copy(data[4+8:4+16], vendor+"        ")
	copy(data[4+16:4+32], product+"                ")
	megaraidLE.PutUint32(data[168:], media)
	megaraidLE.PutUint32(data[176:], pred)
	megaraidLE.PutUint16(data[184:], state)
	data[259] = byte(slot)
	return data
}

func TestParseMegaRAIDDisks(t *testing.T) {
	list := make([]byte, 8+3*24)
	megaraidLE.PutUint32(list[4:], 3)
	megaraidLE.PutUint16(list[8:], 0)
	megaraidLE.PutUint16(list[32:], 1)
	megaraidLE.PutUint16(list[56:], 32)
	list[56+6] = 13 // enclosure
	ids, err := parseMegaRAIDPDList(list)
	if err != nil || len(ids) != 2 || ids[1] != 1 {
		t.Fatalf("ids = %v, err %v", ids, err)
	}
	sata, _ := parseMegaRAIDPDInfo(megaraidPDInfo(0, 0, "ATA", "SSDSC2KG960G8R", 0x18, 0, 0))
	sas, _ := parseMegaRAIDPDInfo(megaraidPDInfo(1, 1, "SEAGATE", "ST300MP0026", 0x11, 3, 2))
	if !sata.SATA || sata.sasReadable() || !sata.ataReadable() || sas.ataReadable() {
		t.Fatalf("SATA 디스크에 SCSI 명령을 보내려 한다: %+v", sata)
	}
	if sata.Model != "SSDSC2KG960G8R" || sas.Model != "SEAGATE ST300MP0026" || sas != (checkRAIDDisk{ID: 1, Slot: 1, Model: "SEAGATE ST300MP0026", State: 0x11, MediaErrors: 3, PredFail: 2}) {
		t.Fatalf("sata = %+v, sas = %+v", sata, sas)
	}
	// 고장 난 디스크는 펌웨어가 명령을 붙잡을 수 있어 보내지 않고, target id가 1바이트를 넘는 디스크는 가리킬 수 없다.
	for _, disk := range []checkRAIDDisk{sas, {ID: 300, State: 0x18}} {
		if disk.sasReadable() {
			t.Fatalf("readable = %+v", disk)
		}
	}
	if !(checkRAIDDisk{ID: 0, State: 0x18}).sasReadable() || !(checkRAIDDisk{ID: 2, State: 0x02}).sasReadable() {
		t.Fatal("online 디스크나 hot spare를 읽지 않으려 한다")
	}
	if _, err := parseMegaRAIDPDInfo(make([]byte, 100)); err == nil {
		t.Fatal("잘린 PD 정보를 오류 없이 읽었다")
	}
}

func TestCheckStorageJudgesRAIDController(t *testing.T) {
	healthy := checkRAIDController{
		Name:    "MegaRAID host0",
		Disks:   []checkRAIDDisk{{Slot: 0, Model: "SSD", State: 0x18}, {Slot: 1, Model: "SSD", State: 0x18}},
		Volumes: []checkRAIDVolume{{Target: 0, State: 3, CacheKnown: true, DefaultCache: 5, CurrentCache: 5}, {Target: 1, State: 3}},
		Battery: parseMegaRAIDBBU(megaraidBytes(t, megaraidBBUGood)),
	}
	result := checkStorageResult(checkFacts{Storage: checkStorage{RAID: []checkRAIDController{healthy}}})
	if result.Status != StatusPass || result.Summary != T("check.storage.ok", 2, 2) {
		t.Fatalf("healthy = %+v", result)
	}

	// 배터리가 고장 나 캐시가 write-through로 내려간 호스트다.
	battery := healthy
	battery.Volumes = []checkRAIDVolume{{Target: 0, State: 3, CacheKnown: true, DefaultCache: 5, CurrentCache: 4}}
	battery.Battery = parseMegaRAIDBBU(megaraidBytes(t, megaraidBBUFailed))
	result = checkStorageResult(checkFacts{Storage: checkStorage{RAID: []checkRAIDController{battery}}})
	if result.Status != StatusWarn || !strings.Contains(result.Summary, "capacity low") || !strings.Contains(result.Summary, T("check.storage.raid_write_through", "MegaRAID host0", 0)) {
		t.Fatalf("battery = %+v", result)
	}

	broken := healthy
	broken.Disks = []checkRAIDDisk{{Slot: 0, Model: "HDD", State: 0x11}, {Slot: 1, Model: "HDD", State: 0x14, PredFail: 1, MediaErrors: 7}}
	broken.Volumes = []checkRAIDVolume{{Target: 0, State: 2}}
	result = checkStorageResult(checkFacts{Storage: checkStorage{RAID: []checkRAIDController{broken}}})
	for _, want := range []string{"slot 0 (HDD) is failed", "slot 1 (HDD) is rebuilding", "1 predictive failure", "7 media errors", "virtual disk 0 is degraded"} {
		if result.Status != StatusFail || !strings.Contains(result.Summary, want) {
			t.Fatalf("broken: %q가 없다: %+v", want, result)
		}
	}

	// smartctl이 있는 호스트에서는 같은 디스크를 smartctl도 보고한다. 디스크 수는 한 번만 세고, 다른 host의 디스크는 따로 센다.
	smart := []checkStorageDevice{{Name: "/dev/bus/0 [megaraid,0]", Wear: -1}, {Name: "/dev/bus/0 [megaraid,1]", Wear: -1}}
	result = checkStorageResult(checkFacts{Storage: checkStorage{Devices: smart, RAID: []checkRAIDController{healthy}}})
	if result.Status != StatusPass || result.Summary != T("check.storage.ok", 2, 2) {
		t.Fatalf("smartctl and RAID = %+v", result)
	}
	other := healthy
	other.Host = 1
	result = checkStorageResult(checkFacts{Storage: checkStorage{Devices: smart, RAID: []checkRAIDController{other}}})
	if result.Summary != T("check.storage.ok", 4, 2) {
		t.Fatalf("other host = %+v", result)
	}

	unread := checkStorageResult(checkFacts{Storage: checkStorage{Arrays: []checkArray{{Name: "md0"}}, RAIDErr: errors.New("MFI status 0x3")}})
	if unread.Status != StatusPass || len(unread.Warnings) != 1 || !strings.Contains(unread.Warnings[0], "MFI status 0x3") {
		t.Fatalf("unread = %+v", unread)
	}
}

// RAID 컨트롤러를 읽었으면 smartctl이 없어도 그 VD 때문에 smartctl을 설치하라고 하지 않는다.
func TestJoinStorageDevicesCountsRAIDAsRead(t *testing.T) {
	no := func() bool { return false }
	if _, err := joinStorageDevices(nil, nil, nil, errCheckNoSmartctl, true, no); err != nil {
		t.Fatalf("RAID만 있는 호스트: err = %v", err)
	}
	if _, err := joinStorageDevices(nil, nil, nil, errCheckNoSmartctl, true, func() bool { return true }); !errors.Is(err, errCheckNoSmartctlOthers) {
		t.Fatalf("RAID 밖의 디스크가 있는 호스트: err = %v", err)
	}
}
