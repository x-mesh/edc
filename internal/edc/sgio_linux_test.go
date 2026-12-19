//go:build linux

package edc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// struct sg_io_hdr는 64비트에서 88바이트이고 status는 64, info는 80에 있다. 32비트에서는 포인터가 4바이트라 64바이트다.
func TestSGIOHeaderLayout(t *testing.T) {
	size, status, info := uintptr(88), uintptr(64), uintptr(80)
	if unsafe.Sizeof(uintptr(0)) == 4 {
		size, status, info = 64, 44, 60
	}
	var header sgIOHeader
	if unsafe.Sizeof(header) != size || unsafe.Offsetof(header.Status) != status || unsafe.Offsetof(header.Info) != info {
		t.Fatalf("size %d, status %d, info %d", unsafe.Sizeof(header), unsafe.Offsetof(header.Status), unsafe.Offsetof(header.Info))
	}
}

func TestSGIOSendsOnlyReadCommands(t *testing.T) {
	smartRead := ataSMARTCDB(ataSMARTReadData, 0, 1)
	changed := append([]byte(nil), smartRead...)
	changed[14] = 0xec // IDENTIFY DEVICE: SMART 명령이 아니다.
	protocol := append([]byte(nil), smartRead...)
	protocol[1] = 3 << 1 // non-data protocol
	for _, cdb := range [][]byte{
		sasLogSenseCDB(sasLogSupported, 256), smartRead, ataSMARTCDB(ataSMARTReadThresholds, 0, 1), ataSMARTCDB(ataSMARTReadLog, ataLogDeviceStat, 8),
	} {
		if err := sgIOReadOnly(cdb); err != nil {
			t.Fatalf("%x: %v", cdb, err)
		}
	}
	for _, cdb := range [][]byte{
		nil, {0x2a, 0, 0, 0, 0, 0, 0, 0, 1, 0}, {0x12, 0, 0, 0, 36, 0}, changed, protocol,
		ataSMARTCDB(0xd9, 0, 0), ataSMARTCDB(0xd4, 0, 0), ataSMARTCDB(0xd6, 0x80, 1), ataSMARTCDB(ataSMARTReadLog, 0xa0, 1),
	} {
		if err := sgIOReadOnly(cdb); err == nil {
			t.Fatalf("%x를 보내려 했다", cdb)
		}
	}
	// 거절은 ioctl보다 먼저다. 허용한 명령만 잘못된 fd에서 EBADF를 받는다.
	buffer := make([]byte, ataSectorSize)
	if _, err := sgIOSend(-1, []byte{0x2a, 0, 0, 0, 0, 0, 0, 0, 1, 0}, buffer); err == nil || errors.Is(err, unix.EBADF) {
		t.Fatalf("WRITE(10) err = %v", err)
	}
	if err := sgIOATASMART(-1, 0xd9, 0, buffer); err == nil || errors.Is(err, unix.EBADF) {
		t.Fatalf("SMART DISABLE err = %v", err)
	}
	if err := sgIOATASMART(-1, ataSMARTReadData, 0, make([]byte, 100)); err == nil || errors.Is(err, unix.EBADF) {
		t.Fatalf("100-byte buffer err = %v", err)
	}
	if err := sgIOATASMART(-1, ataSMARTReadData, 0, buffer); !errors.Is(err, unix.EBADF) {
		t.Fatalf("SMART READ DATA err = %v", err)
	}
}

// ioctl이 성공해도 SMART 응답이 덜 오면 오류다. 덜 온 속성 표나 임계값을 0으로 읽으면 판정하지 않은 디스크가 정상으로 보인다.
func TestATASMARTTransferRejectsShortReplies(t *testing.T) {
	data := make([]byte, ataSectorSize)
	var sent []byte
	reply := func(resid int, err error) func([]byte) (int, error) {
		return func(cdb []byte) (int, error) {
			sent = cdb
			return resid, err
		}
	}
	if err := ataSMARTTransfer(ataSMARTReadData, 0, data, reply(0, nil)); err != nil || sent[4] != ataSMARTReadData || sent[6] != 1 {
		t.Fatalf("full reply: err %v, cdb %x", err, sent)
	}
	if err := ataSMARTTransfer(ataSMARTReadData, 0, data, reply(256, nil)); err == nil || err.Error() != "ATA SMART returned 256 of 512 bytes" {
		t.Fatalf("short reply err = %v", err)
	}
	if err := ataSMARTTransfer(ataSMARTReadData, 0, data, reply(512, unix.EIO)); !errors.Is(err, unix.EIO) {
		t.Fatalf("failed reply err = %v", err)
	}
	called := false
	if err := ataSMARTTransfer(ataSMARTReadData, 0, make([]byte, 100), func([]byte) (int, error) { called = true; return 0, nil }); err == nil || called {
		t.Fatalf("100-byte buffer err = %v, sent %v", err, called)
	}

	// 임계값 sector만 덜 오면 속성 값은 읽고 판정은 하지 않는다. 속성 표가 덜 오면 디스크를 읽지 못한 것이다.
	device := &ataDevice{data: ataIntelData, thresholds: ataIntelThresholds, logPages: 8, statistics: ataIntelStatistics()}
	short := func(feature byte) func(feature, log byte, data []byte) error {
		answer := device.command(t)
		return func(f, log byte, data []byte) error {
			return ataSMARTTransfer(f, log, data, func([]byte) (int, error) {
				if err := answer(f, log, data); err != nil {
					return 0, err
				}
				if f == feature {
					return ataSectorSize / 2, nil
				}
				return 0, nil
			})
		}
	}
	if health := readATAHealth(short(ataSMARTReadThresholds)); health == nil || health.Judged || health.Reallocated == nil {
		t.Fatalf("short thresholds = %+v", health)
	}
	if health := readATAHealth(short(ataSMARTReadData)); health != nil {
		t.Fatalf("short data = %+v", health)
	}
}

// SG_IO는 명령이 CHECK CONDITION으로 끝나도 ioctl이 성공한다. status 필드를 보지 않으면 실패한 응답을 0으로 읽는다.
func TestSGIOStatus(t *testing.T) {
	fixed := make([]byte, 18)
	fixed[0], fixed[2], fixed[12], fixed[13] = 0x70, 0x05, 0x24, 0x00
	for _, test := range []struct {
		status       uint8
		host, driver uint16
		sense        []byte
		want         string
	}{
		{0, 0, 0, nil, ""},
		{2, 0, 0, fixed, "SCSI status 0x2 (sense key 0x5, ASC 0x24, ASCQ 0x00)"},
		{2, 0, 8, []byte{0x72, 0x04, 0x44, 0x00}, "SCSI status 0x2 (sense key 0x4, ASC 0x44, ASCQ 0x00)"},
		{2, 0, 0, []byte{0x70}, "SCSI status 0x2"},
		{0, 7, 0, nil, "SCSI host status 0x7"},
		{0, 0, 6, nil, "SCSI driver status 0x6"},
	} {
		err := sgIOStatus(test.status, test.host, test.driver, test.sense)
		if got := ""; err != nil {
			got = err.Error()
			if got != test.want {
				t.Fatalf("%+v: %q", test, got)
			}
		} else if test.want != "" {
			t.Fatalf("%+v: nil", test)
		}
	}
}

// 고르는 조건을 모두 맞춘 SATA·SAS 디스크만 고른다. 시험한 서버들처럼 PERC 가상 디스크와 iDRAC 가상 플로피만 있으면 아무것도 고르지 않는다.
func TestLinuxDirectDisks(t *testing.T) {
	root := t.TempDir()
	write := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, path)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, path), []byte(text+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	disk := func(name, device, vendor, model, kind, removable string) {
		t.Helper()
		write(device+"/type", kind)
		write(device+"/vendor", vendor)
		write(device+"/model", model)
		write("block/"+name+"/removable", removable)
		if err := os.Symlink(filepath.Join(root, device), filepath.Join(root, "block", name, "device")); err != nil {
			t.Fatal(err)
		}
	}
	write("scsi_host/host0/proc_name", "megaraid_sas")
	write("scsi_host/host2/proc_name", "ahci")
	write("scsi_host/host6/proc_name", "usb-storage")
	write("scsi_host/host7/proc_name", "mpt3sas")
	write("scsi_host/host8/proc_name", "virtio_scsi")
	disk("sda", "devices/pci0/host0/target0:2:0/0:2:0:0", "DELL", "PERC H730P Mini", "0", "0")
	disk("sdb", "devices/pci0/usb1/1-1/1-1:1.0/host6/target6:0:0/6:0:0:0", "Linux", "Virtual Floppy", "0", "1")
	hosts := filepath.Join(root, "scsi_host")
	if disks := linuxDirectDisks(filepath.Join(root, "block"), hosts); disks != nil {
		t.Fatalf("PERC와 가상 플로피만 있는 호스트에서 고른 디스크 = %+v", disks)
	}
	if devices, err := readLinuxDirectDisks(context.Background(), filepath.Join(root, "block"), hosts, filepath.Join(root, "dev")); devices != nil || err != nil {
		t.Fatalf("devices = %+v, err %v", devices, err)
	}

	disk("sdc", "devices/pci0/ata3/host2/target2:0:0/2:0:0:0", "ATA", "SSDSC2KG960G8R", "0", "0")
	disk("sdd", "devices/pci0/host7/port-7:0/end_device-7:0/target7:0:0/7:0:0:0", "SEAGATE", "ST300MP0026", "0", "0")
	disk("sde", "devices/pci0/host7/port-7:1/end_device-7:1/target7:0:1/7:0:1:0", "ATA", "ST4000NM0035", "0", "0")
	disk("sdf", "devices/pci0/virtio1/host8/target8:0:0/8:0:0:0", "QEMU", "QEMU HARDDISK", "0", "0")
	disk("sdg", "devices/pci0/ata4/host3/target3:0:0/3:0:0:0", "ATA", "DVD+-RW GU90N", "5", "1")
	disk("sdh", "devices/pci0/usb2/2-1/2-1:1.0/host9/target9:0:0/9:0:0:0", "ATA", "Samsung SSD 870", "0", "0")
	// QEMU의 IDE·AHCI, VirtualBox, VMware 가상 디스크는 vendor가 "ATA"지만 SMART 값을 지어낸다.
	disk("sdi", "devices/pci0/ata5/host4/target4:0:0/4:0:0:0", "ATA", "QEMU HARDDISK", "0", "0")
	disk("sdj", "devices/pci0/ata6/host5/target5:0:0/5:0:0:0", "ATA", "VBOX HARDDISK", "0", "0")
	disk("sdk", "devices/pci0/ata7/host10/target10:0:0/10:0:0:0", "ATA", "VMware Virtual S", "0", "0")
	var got []string
	for _, disk := range linuxDirectDisks(filepath.Join(root, "block"), hosts) {
		kind := "sas"
		if disk.ATA {
			kind = "ata"
		}
		got = append(got, disk.Name+" "+kind+" "+disk.Model)
	}
	want := "sdc ata SSDSC2KG960G8R, sdd sas ST300MP0026, sde ata ST4000NM0035"
	if strings.Join(got, ", ") != want {
		t.Fatalf("got %v, want %s", got, want)
	}
}

// check의 마감 시간이 이미 지났으면 장치를 열지도 명령을 보내지도 않는다. 없는 경로를 넘겨도 열기 오류가 아니라 ctx 오류가 나와야 한다.
func TestReadLinuxDirectDiskSendsNothingAfterTheDeadline(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, disk := range []linuxDirectDisk{{Name: "sdc", ATA: true}, {Name: "sdd"}} {
		if _, err := readLinuxDirectDisk(ctx, filepath.Join(t.TempDir(), disk.Name), disk); !errors.Is(err, context.Canceled) {
			t.Fatalf("%s err = %v, want context.Canceled", disk.Name, err)
		}
	}
}

// 응답하지 않는 디스크가 있어도 마감 시간에 돌아오고, 그때까지 읽은 디스크는 판정에 쓰고, 끝나지 않은 디스크는 이유와 함께 센다.
func TestCollectDirectDisksStopsWaitingAtTheDeadline(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	read := func(ctx context.Context, path string, disk linuxDirectDisk) (checkStorageDevice, error) {
		if disk.Name == "sdd" {
			<-release
		}
		return checkStorageDevice{Name: path, Model: disk.Model}, nil
	}
	disks := []linuxDirectDisk{{Name: "sdc", Model: "fast", ATA: true}, {Name: "sdd", Model: "slow"}}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	devices, err := collectDirectDisks(ctx, "/dev", disks, read)
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("returned after %v, want the 100ms deadline", elapsed)
	}
	if len(devices) != 1 || devices[0].Name != "/dev/sdc" {
		t.Fatalf("devices = %+v, want only /dev/sdc", devices)
	}
	if err == nil || !strings.Contains(err.Error(), "/dev/sdd: still reading: context deadline exceeded") {
		t.Fatalf("err = %v", err)
	}

	// 모든 디스크가 마감 전에 끝나면 디스크 순서를 지키고 오류가 없다.
	devices, err = collectDirectDisks(context.Background(), "/dev", disks, func(_ context.Context, path string, disk linuxDirectDisk) (checkStorageDevice, error) {
		return checkStorageDevice{Name: path, Model: disk.Model}, nil
	})
	if err != nil || len(devices) != 2 || devices[0].Name != "/dev/sdc" || devices[1].Name != "/dev/sdd" {
		t.Fatalf("devices = %+v, err %v", devices, err)
	}
}

// 명령 하나를 보내는 동안 마감 시간이 지나면 다음 명령을 보내지 않는다. log page 목록은 읽었더라도 나머지 page가 빠진 값이라 오류다.
func TestReadDirectDiskHealthStopsBetweenCommands(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	device, err := readDirectDiskHealth(ctx, checkStorageDevice{Name: "/dev/sdd"}, false, func(cdb, data []byte) error {
		calls++
		// 지원 page 목록: page 0x00 뒤에 읽기 오류(0x03)와 온도(0x0d) page가 있다.
		copy(data, []byte{0x00, 0, 0, 3, 0x00, 0x03, 0x0d})
		cancel()
		return nil
	}, nil)
	if calls != 1 || device.SAS == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("SAS: calls = %d, SAS = %v, err = %v; want 1 command, a partial read and context.Canceled", calls, device.SAS, err)
	}

	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	calls = 0
	_, err = readDirectDiskHealth(ctx, checkStorageDevice{Name: "/dev/sdc"}, true, nil, func(feature, log byte, data []byte) error {
		calls++
		cancel()
		return errors.New("aborted")
	})
	if calls != 1 || !errors.Is(err, context.Canceled) {
		t.Fatalf("ATA: calls = %d, err = %v; want 1 command and context.Canceled", calls, err)
	}
}

// 마감 시간에 이미 들어와 있던 결과는 읽는 중으로 세지 않는다. 결과와 ctx 종료가 함께 준비된 상태를 여러 번 만들어 select의 선택에 기대지
// 않는지 본다.
func TestGatherDirectDisksKeepsResultsThatArrivedByTheDeadline(t *testing.T) {
	disks := []linuxDirectDisk{{Name: "sdc"}, {Name: "sdd"}, {Name: "sde"}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for range 50 {
		results := make(chan directDiskResult, len(disks))
		results <- directDiskResult{index: 0, device: checkStorageDevice{Name: "/dev/sdc"}}
		results <- directDiskResult{index: 2, device: checkStorageDevice{Name: "/dev/sde"}}
		devices, err := gatherDirectDisks(ctx, "/dev", disks, results)
		if len(devices) != 2 || devices[0].Name != "/dev/sdc" || devices[1].Name != "/dev/sde" {
			t.Fatalf("devices = %+v, want /dev/sdc and /dev/sde", devices)
		}
		if err == nil || err.Error() != "/dev/sdd: still reading: context canceled" {
			t.Fatalf("err = %v", err)
		}
	}
}
