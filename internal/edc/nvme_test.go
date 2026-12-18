package edc

import (
	"encoding/binary"
	"errors"
	"math"
	"strings"
	"testing"
)

// nvmeTestLog는 20.20.0.11의 NVMe에서 nvme smart-log가 보여 준 값으로 만든 로그다.
func nvmeTestLog() []byte {
	log := make([]byte, nvmeHealthLogSize)
	log[0] = 0
	binary.LittleEndian.PutUint16(log[1:], 306)
	log[3], log[4], log[5] = 99, 10, 30
	binary.LittleEndian.PutUint64(log[48:], 11111186004)
	binary.LittleEndian.PutUint64(log[128:], 58946)
	binary.LittleEndian.PutUint64(log[144:], 36)
	binary.LittleEndian.PutUint64(log[160:], 557)
	binary.LittleEndian.PutUint64(log[176:], 557)
	return log
}

func TestParseNVMeHealthLogReadsTheSpecLayout(t *testing.T) {
	health, err := parseNVMeHealthLog(nvmeTestLog())
	if err != nil {
		t.Fatal(err)
	}
	want := nvmeHealth{TemperatureC: 33, AvailableSpare: 99, SpareThreshold: 10, PercentageUsed: 30,
		DataUnitsWritten: 11111186004, PowerOnHours: 58946, UnsafeShutdowns: 36, MediaErrors: 557, ErrorLogEntries: 557}
	if health != want {
		t.Fatalf("got %+v, want %+v", health, want)
	}
	// 128비트 카운터의 상위 64비트가 0이 아니면 하위 값을 믿지 않고 가장 큰 값으로 둔다.
	log := nvmeTestLog()
	binary.LittleEndian.PutUint64(log[168:], 1)
	if health, _ := parseNVMeHealthLog(log); health.MediaErrors != math.MaxUint64 {
		t.Fatalf("media errors = %d", health.MediaErrors)
	}
	if _, err := parseNVMeHealthLog(make([]byte, 511)); !errors.Is(err, errNVMeShortLog) {
		t.Fatalf("짧은 로그를 받아들였다: %v", err)
	}
}

func TestNVMeHealthBecomesAStorageDevice(t *testing.T) {
	health, _ := parseNVMeHealthLog(nvmeTestLog())
	device := health.storageDevice("/dev/nvme0", "INTEL SSDPEDKE040T7")
	if device.Failing || device.SpareLow || device.Wear != 30 || device.MediaErrors != 557 || device.Next != "edc info disk" {
		t.Fatalf("device = %+v", device)
	}
	health.CriticalWarning, health.AvailableSpare = 0x01, 5
	if device := health.storageDevice("/dev/nvme0", ""); !device.Failing || !device.SpareLow {
		t.Fatalf("critical warning과 예비 블록 부족을 놓쳤다: %+v", device)
	}
	result := checkStorageResult(checkFacts{Storage: checkStorage{Devices: []checkStorageDevice{health.storageDevice("/dev/nvme0", "")}}})
	if result.Status != StatusFail {
		t.Fatalf("status = %s", result.Status)
	}
}

func TestJoinStorageDevicesJudgesNVMeWithoutSmartctl(t *testing.T) {
	nvme := []checkStorageDevice{{Name: "/dev/nvme0", Wear: 30, MediaErrors: 557}}
	other := []checkStorageDevice{{Name: "/dev/sda", Wear: -1}}
	yes, no := func() bool { return true }, func() bool { return false }
	cases := []struct {
		name       string
		nvme       []checkStorageDevice
		others     []checkStorageDevice
		othersErr  error
		hasOthers  func() bool
		devices    int
		wantErr    error
		wantNilErr bool
	}{
		{"NVMe만 있고 smartctl 없음", nvme, nil, errCheckNoSmartctl, no, 1, nil, true},
		{"NVMe와 다른 디스크, smartctl 없음", nvme, nil, errCheckNoSmartctl, yes, 1, errCheckNoSmartctlOthers, false},
		{"NVMe 없음, smartctl 없음", nil, nil, errCheckNoSmartctl, yes, 0, errCheckNoSmartctl, false},
		{"둘 다 읽음", nvme, other, nil, yes, 2, nil, true},
	}
	for _, test := range cases {
		devices, err := joinStorageDevices(test.nvme, nil, test.others, test.othersErr, false, test.hasOthers)
		if len(devices) != test.devices {
			t.Fatalf("%s: devices = %d", test.name, len(devices))
		}
		if test.wantNilErr != (err == nil) || (test.wantErr != nil && !errors.Is(err, test.wantErr)) {
			t.Fatalf("%s: err = %v", test.name, err)
		}
	}
	// NVMe를 읽었으면 smartctl이 없어도 media error를 경고한다.
	devices, err := joinStorageDevices(nvme, nil, nil, errCheckNoSmartctl, false, yes)
	result := checkStorageResult(checkFacts{Storage: checkStorage{Devices: devices, DevicesErr: err}})
	if result.Status != StatusWarn || !strings.Contains(result.Summary, "557") {
		t.Fatalf("result = %+v", result)
	}
}

func TestInfoPhysicalDisksShowNVMeHealth(t *testing.T) {
	health, _ := parseNVMeHealthLog(nvmeTestLog())
	var output strings.Builder
	printInfoPhysicalDisks(&output, []infoPhysicalDisk{
		{Name: "nvme0n1", Kind: "SSD", Model: "INTEL SSDPEDKE040T7", Size: 4 << 40, Health: &health},
		{Name: "sda", Kind: "HDD", Size: 300 << 30, Mounts: []string{"/"}},
	}, false)
	want := "│   health: wear 30% · spare 99% · 33 °C · 5.69 PB written · 58946 power-on hours · media errors 557\n"
	if !strings.Contains(output.String(), want) {
		t.Fatalf("%q가 없다:\n%s", want, output.String())
	}
	if strings.Count(output.String(), "health:") != 1 {
		t.Fatalf("NVMe가 아닌 디스크에 health 줄을 붙였다:\n%s", output.String())
	}
}
