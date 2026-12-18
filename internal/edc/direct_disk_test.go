package edc

import (
	"errors"
	"strings"
	"testing"
)

func directDiskValue[T any](value T) *T { return &value }

// RAID 없이 붙은 디스크도 RAID 뒤 디스크와 같은 기준으로 판정한다. SAS 디스크에는 컨트롤러의 미디어 오류 수가 없어 log page의
// 정정 불가 오류로 경고한다.
func TestCheckStorageJudgesDirectDisks(t *testing.T) {
	healthyATA := checkStorageDevice{Name: "/dev/sda", Wear: 1, ATA: &checkATAHealth{Judged: true, Wear: directDiskValue(1)}}
	healthySAS := checkStorageDevice{Name: "/dev/sdb", Wear: -1, SAS: &checkSASHealth{IE: &[2]byte{}, ReadUncorrected: directDiskValue[uint64](0), GrownDefects: directDiskValue[uint64](0)}}
	result := checkStorageResult(checkFacts{Storage: checkStorage{Devices: []checkStorageDevice{healthyATA, healthySAS}}})
	if result.Status != StatusPass || !strings.Contains(result.Summary, "devices: 2") {
		t.Fatalf("healthy = %+v", result)
	}

	badATA := checkStorageDevice{Name: "/dev/sda", Wear: 95, Reallocated: 2, ATA: &checkATAHealth{Judged: true, Failing: []int{5}, Wear: directDiskValue(95)}}
	badSAS := checkStorageDevice{Name: "/dev/sdb", Wear: -1, SAS: &checkSASHealth{
		IE: &[2]byte{0x5d, 0x10}, ReadUncorrected: directDiskValue[uint64](16), WriteUncorrected: directDiskValue[uint64](0),
		VerifyUncorrected: directDiskValue[uint64](16), GrownDefects: directDiskValue[uint64](3), Temperature: directDiskValue(70), Trip: directDiskValue(68),
	}}
	result = checkStorageResult(checkFacts{Storage: checkStorage{Devices: []checkStorageDevice{badATA, badSAS}}})
	for _, want := range []string{
		"/dev/sda: SMART attribute 5 is at or below", "/dev/sda: reallocated 2", "/dev/sda: 95%",
		"/dev/sdb: SMART predicts a failure (ASC 0x5d, ASCQ 0x10)", "/dev/sdb: uncorrected errors: 16 reads, 0 writes, 16 verifies",
		"/dev/sdb: 3 grown defects", "/dev/sdb: 70 °C",
	} {
		if !strings.Contains(result.Summary, want) {
			t.Fatalf("%q가 없다: %+v", want, result)
		}
	}
	if result.Status != StatusFail {
		t.Fatalf("status = %+v", result)
	}

	// failure prediction이 아닌 IE 코드는 경고다.
	badSAS.SAS = &checkSASHealth{IE: &[2]byte{0x0b, 0x01}}
	result = checkStorageResult(checkFacts{Storage: checkStorage{Devices: []checkStorageDevice{badSAS}}})
	if result.Status != StatusWarn || !strings.Contains(result.Summary, "/dev/sdb: SMART warning (ASC 0x0b, ASCQ 0x01)") {
		t.Fatalf("IE warning = %+v", result)
	}
}

// smartctl도 같은 디스크를 읽었으면 smartctl의 판정을 두고 한 번만 센다. smartctl이 ATA 디스크에서 읽지 않는 수명만 채운다.
func TestMergeSmartctlDisks(t *testing.T) {
	ata := &checkATAHealth{Judged: true, Failing: []int{5}}
	sas := &checkSASHealth{GrownDefects: directDiskValue[uint64](3)}
	direct := []checkStorageDevice{{Name: "/dev/sda", Wear: 1, Reallocated: 9, ATA: ata}, {Name: "/dev/sdb", Wear: -1}, {Name: "/dev/sdc", Wear: -1, SAS: sas}}
	smartctl := []checkStorageDevice{{Name: "/dev/sda", Wear: -1, Failing: true, Pending: 4}, {Name: "/dev/sdc", Wear: 3}, {Name: "/dev/bus/0 [megaraid,1]", Wear: -1}}
	only, merged := mergeSmartctlDisks(direct, smartctl)
	if len(only) != 1 || only[0].Name != "/dev/sdb" {
		t.Fatalf("only = %+v", only)
	}
	if len(merged) != 3 || merged[0].Wear != 1 || !merged[0].Failing || merged[0].Reallocated != 9 || merged[0].Pending != 4 || merged[0].ATA != ata ||
		merged[1].Wear != 3 || merged[1].SAS != sas {
		t.Fatalf("merged = %+v", merged)
	}
	// smartctl이 이미 실패로 판정한 디스크는 실패 줄이 하나다. smartctl이 읽지 않는 grown defect는 edc 값으로 경고한다.
	result := checkStorageResult(checkFacts{Storage: checkStorage{Devices: merged}})
	if strings.Contains(result.Summary, "SMART attribute 5") || !strings.Contains(result.Summary, "/dev/sda: SMART health check failed") ||
		!strings.Contains(result.Summary, "/dev/sda: reallocated 9, pending 4") || !strings.Contains(result.Summary, "/dev/sdc: 3 grown defects") {
		t.Fatalf("merged result = %+v", result)
	}
}

// smartctl이 없어도 edc가 SG_IO로 읽은 디스크가 있으면 판정한다. 읽지 못한 디스크가 남았을 때만 smartctl을 권한다.
func TestJoinStorageDevicesWithDirectDisks(t *testing.T) {
	direct := []checkStorageDevice{{Name: "/dev/sda", Wear: -1}}
	devices, err := joinStorageDevices(direct, nil, nil, errCheckNoSmartctl, false, func() bool { return false })
	if len(devices) != 1 || err != nil {
		t.Fatalf("devices = %+v, err %v", devices, err)
	}
	if _, err := joinStorageDevices(direct, nil, nil, errCheckNoSmartctl, false, func() bool { return true }); !errors.Is(err, errCheckNoSmartctlOthers) {
		t.Fatalf("err = %v", err)
	}
}

func TestPrintInfoPhysicalDisksShowsDirectHealth(t *testing.T) {
	health := readATAHealth((&ataDevice{data: ataIntelData, thresholds: ataIntelThresholds, logPages: 8, statistics: ataIntelStatistics()}).command(t))
	disks := []infoPhysicalDisk{
		{Name: "sda", Kind: "SSD", Model: "SSDSC2KG960G8R", Size: 960 << 30, ATA: health},
		{Name: "sdb", Kind: "HDD", Model: "AL13SXB60ENY", Size: 600 << 30, SAS: &checkSASHealth{IE: &[2]byte{}, ReadUncorrected: directDiskValue[uint64](16), GrownDefects: directDiskValue[uint64](0)}},
		{Name: "sdc", Kind: "HDD", Size: 1 << 40},
	}
	var output strings.Builder
	printInfoPhysicalDisks(&output, disks, false)
	text := output.String()
	for _, want := range []string{"SMART ok · 22 °C · 65552 power-on hours · 1% endurance used", "uncorrected reads 16 · grown defects 0"} {
		if !strings.Contains(text, want) {
			t.Fatalf("%q가 없다:\n%s", want, text)
		}
	}
	if strings.Count(text, "health") != 2 {
		t.Fatalf("건강 값이 없는 디스크에 health 줄을 썼다:\n%s", text)
	}
}
