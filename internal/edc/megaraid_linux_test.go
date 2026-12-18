//go:build linux

package edc

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMegaRAIDIoctlNumber(t *testing.T) {
	// smartmontools와 커널 헤더로 계산한 _IOWR('M', 1, struct megasas_iocpacket)이고, 실제 PERC에서 받아들여진 값이다.
	if megaraidIocPacketSize != 404 || megaraidIocFirmware != 0xc1944d01 {
		t.Fatalf("size = %d, ioctl = %#x", megaraidIocPacketSize, megaraidIocFirmware)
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
