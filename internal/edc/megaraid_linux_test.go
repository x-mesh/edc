//go:build linux

package edc

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestMegaRAIDIoctlNumber(t *testing.T) {
	// 64비트 값은 smartmontools와 커널 헤더로 계산한 _IOWR('M', 1, struct megasas_iocpacket)이고, 실제 PERC에서 받아들여진 값이다.
	// 32비트는 iovec이 8바이트라 패킷이 276바이트이고, 커널 compat_megasas_iocpacket의 크기와 같다.
	if megaraidIocPacketSize(8) != 404 || megaraidIocFirmware(8) != 0xc1944d01 {
		t.Fatalf("64-bit size = %d, ioctl = %#x", megaraidIocPacketSize(8), megaraidIocFirmware(8))
	}
	if megaraidIocPacketSize(4) != 276 || megaraidIocFirmware(4) != 0xc1144d01 {
		t.Fatalf("32-bit size = %d, ioctl = %#x", megaraidIocPacketSize(4), megaraidIocFirmware(4))
	}
	for _, wordSize := range []int{4, 8} {
		packet := megaraidPacket(wordSize, 3, megaraidDCMDBBUGetStat, nil, 0x11223344, 64)
		iovec := packet[megaraidIovecOffset:]
		address, length := uint64(megaraidLE.Uint32(iovec[0:])), uint64(megaraidLE.Uint32(iovec[4:]))
		if wordSize == 8 {
			address, length = megaraidLE.Uint64(iovec[0:]), megaraidLE.Uint64(iovec[8:])
		}
		if len(packet) != megaraidIocPacketSize(wordSize) || address != 0x11223344 || length != 64 || megaraidLE.Uint16(packet[0:]) != 3 ||
			megaraidLE.Uint32(packet[megaraidFrameOffset+0x18:]) != megaraidDCMDBBUGetStat {
			t.Fatalf("word %d: packet = %x", wordSize, packet)
		}
	}
	if err := megaraidDCMD(-1, 0, 0x01010000, nil, make([]byte, 8)); err == nil {
		t.Fatal("조회 명령이 아닌 opcode를 보내려 했다")
	}
}

func TestMegaRAIDDiscovery(t *testing.T) {
	root := t.TempDir()
	write := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, path)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, path), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("proc/devices", "Character devices:\n  1 mem\n240 megaraid_sas_ioctl\n\nBlock devices:\n  8 sd\n")
	write("scsi_host/host0/proc_name", "megaraid_sas\n")
	write("scsi_host/host14/proc_name", "ahci\n")
	write("devices/host0/target0:2:0/0:2:0:0/type", "0\n")
	write("devices/host14/target14:0:0/14:0:0:0/type", "0\n")
	for name, device := range map[string]string{"sda": "devices/host0/target0:2:0/0:2:0:0", "sdb": "devices/host14/target14:0:0/14:0:0:0"} {
		if err := os.MkdirAll(filepath.Join(root, "block", name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(root, device), filepath.Join(root, "block", name, "device")); err != nil {
			t.Fatal(err)
		}
	}

	if major, err := megaraidIoctlMajor(filepath.Join(root, "proc/devices")); major != 240 || err != nil {
		t.Fatalf("major = %d, err %v", major, err)
	}
	if hosts := megaraidHosts(filepath.Join(root, "scsi_host")); len(hosts) != 1 || hosts[0] != 0 {
		t.Fatalf("hosts = %v", hosts)
	}
	hosts := filepath.Join(root, "scsi_host")
	if !linuxMegaRAIDDisk(filepath.Join(root, "block"), hosts, "sda") || linuxMegaRAIDDisk(filepath.Join(root, "block"), hosts, "sdb") {
		t.Fatal("megaraid_sas 뒤의 디스크를 가리지 못했다")
	}

	// 드라이버가 없는 호스트에서는 아무것도 하지 않는다.
	write("proc/plain", "Character devices:\n  1 mem\n")
	if controllers, err := readLinuxMegaRAID(filepath.Join(root, "proc/plain"), hosts); controllers != nil || err != nil {
		t.Fatalf("controllers = %v, err %v", controllers, err)
	}
}

// 물리 디스크가 170개를 넘으면 첫 응답이 4096바이트에 다 들어가지 않는다. 컨트롤러가 알려 준 크기로 다시 읽어 모든 디스크를 센다.
func TestMegaRAIDPDListGrowsToTheReportedSize(t *testing.T) {
	const disks = 200
	full := make([]byte, 8+24*disks)
	megaraidLE.PutUint32(full[0:], uint32(len(full)))
	megaraidLE.PutUint32(full[4:], disks)
	for index := 0; index < disks; index++ {
		megaraidLE.PutUint16(full[8+index*24:], uint16(index))
	}
	var sizes []int
	controller := func(data []byte) error {
		sizes = append(sizes, len(data))
		copy(data, full)
		return nil
	}
	list, err := readMegaRAIDPDList(controller)
	if err != nil || len(sizes) != 2 || sizes[1] != len(full) {
		t.Fatalf("sizes = %v, err %v", sizes, err)
	}
	if ids, err := parseMegaRAIDPDList(list); err != nil || len(ids) != disks {
		t.Fatalf("ids = %d, err %v", len(ids), err)
	}

	// 작은 목록은 한 번만 읽는다.
	sizes = nil
	small := full[:8+24*2]
	megaraidLE.PutUint32(small[0:], uint32(len(small)))
	if _, err := readMegaRAIDPDList(func(data []byte) error { sizes = append(sizes, len(data)); copy(data, small); return nil }); err != nil || len(sizes) != 1 {
		t.Fatalf("small: sizes = %v, err %v", sizes, err)
	}
	// 터무니없는 크기는 따르지 않는다.
	if _, err := readMegaRAIDPDList(func(data []byte) error { megaraidLE.PutUint32(data, megaraidPDListMax+1); return nil }); err == nil {
		t.Fatal("1MiB를 넘는 크기 요청을 따랐다")
	}
}

func TestMegaRAIDPassthroughPacket(t *testing.T) {
	cdb := sasLogSenseCDB(sasLogReadErrors, 1024)
	for _, wordSize := range []int{4, 8} {
		packet := megaraidPthruPacket(wordSize, 2, 7, cdb, 0x11223344, 1024)
		frame := packet[megaraidFrameOffset:]
		// struct megasas_pthru_frame: cmd, cmd_status(0xFF), target_id, cdb_len, sge_count, flags(DIR_READ), data_xfer_len, cdb, sgl.
		if megaraidLE.Uint16(packet[0:]) != 2 || megaraidLE.Uint32(packet[4:]) != 0x30 || megaraidLE.Uint32(packet[8:]) != 1 ||
			frame[0] != 0x04 || frame[2] != 0xff || frame[4] != 7 || frame[6] != byte(len(cdb)) || frame[7] != 1 ||
			megaraidLE.Uint16(frame[0x10:]) != 0x0010 || megaraidLE.Uint32(frame[0x14:]) != 1024 ||
			string(frame[0x20:0x20+len(cdb)]) != string(cdb) || megaraidLE.Uint32(frame[0x34:]) != 1024 {
			t.Fatalf("word %d: frame = %x", wordSize, frame[:0x38])
		}
	}
	// WRITE(10), MODE SELECT, INQUIRY, 빈 CDB는 ioctl 전에 거절한다. 허용한 명령은 거절하지 않고 ioctl까지 가서 잘못된 fd로 실패한다.
	for _, cdb := range [][]byte{{0x2a, 0, 0, 0, 0, 0, 0, 0, 1, 0}, {0x55, 0, 0, 0, 0, 0, 0, 0, 0, 0}, {0x12, 0, 0, 0, 36, 0}, {}} {
		if err := megaraidSCSI(-1, 0, 0, cdb, make([]byte, 8)); err == nil || !strings.Contains(err.Error(), "not a read-only command") {
			t.Fatalf("읽기 명령이 아닌 %x를 막지 않았다: %v", cdb, err)
		}
	}
	if err := megaraidSCSI(-1, 0, 0, cdb, make([]byte, 8)); !errors.Is(err, unix.EBADF) {
		t.Fatalf("허용한 LOG SENSE = %v", err)
	}
}

func TestMegaRAIDATASMARTRejectsWrites(t *testing.T) {
	// SMART 끄기, 자가 진단, 조각난 버퍼는 ioctl 전에 거절한다. 읽기 명령은 거절하지 않고 ioctl까지 가서 잘못된 fd로 실패한다.
	for _, bad := range []struct {
		feature, log byte
		size         int
	}{{0xd9, 0, 512}, {0xd4, 0, 512}, {0xd0, 0, 100}} {
		err := megaraidATASMART(-1, 0, 0, bad.feature, bad.log, make([]byte, bad.size))
		if err == nil || errors.Is(err, unix.EBADF) {
			t.Fatalf("%+v: %v", bad, err)
		}
	}
	if err := megaraidATASMART(-1, 0, 0, ataSMARTReadData, 0, make([]byte, 512)); !errors.Is(err, unix.EBADF) {
		t.Fatalf("SMART READ DATA = %v", err)
	}
}
