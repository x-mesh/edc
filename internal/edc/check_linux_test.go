//go:build linux

package edc

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

func TestReadLinuxCheckBonds(t *testing.T) {
	root := t.TempDir()
	write := func(path, value string) {
		path = filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(value+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("bond1/bonding/slaves", "em3 em4")
	write("bond1/bonding/mode", "active-backup 1")
	write("bond1/bonding/active_slave", "em4")
	write("bond1/speed", "1000")
	write("em3/bonding_slave/mii_status", "up")
	write("em3/speed", "100")
	write("em4/bonding_slave/mii_status", "up")
	write("em4/speed", "1000")
	write("bond0/bonding/slaves", "em1")
	write("em1/bonding_slave/mii_status", "down")
	write("em1/speed", "-1")
	write("eno1/speed", "1000")

	want := []checkBond{
		{Name: "bond0", Slaves: []checkBondSlave{{Name: "em1", MII: "down"}}},
		{Name: "bond1", Mode: "active-backup", Active: "em4", Mbps: 1000, Slaves: []checkBondSlave{{Name: "em3", MII: "up", Mbps: 100}, {Name: "em4", MII: "up", Mbps: 1000}}},
	}
	if got := readLinuxCheckBonds(root); !reflect.DeepEqual(got, want) {
		t.Fatalf("bonds = %+v, want %+v", got, want)
	}
}

func TestReadLinuxCheckNICs(t *testing.T) {
	root := t.TempDir()
	write := func(path, value string) {
		path = filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(value+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	nic := func(name, state, speed, changes, crc, frame string) {
		write(name+"/device/vendor", "0x14e4")
		write(name+"/operstate", state)
		write(name+"/speed", speed)
		if changes != "" {
			write(name+"/carrier_changes", changes)
		}
		write(name+"/statistics/rx_crc_errors", crc)
		write(name+"/statistics/rx_frame_errors", frame)
	}
	nic("em3", "up", "100", "9", "20", "2")
	// 3.10 이전 커널처럼 carrier_changes가 없으면 -1로 둔다.
	nic("em4", "up", "-1", "", "0", "0")
	// 쓰지 않아 내려간 포트와 device 링크가 없는 가상 interface는 읽지 않는다.
	nic("p2p1", "down", "-1", "1", "0", "0")
	write("bond0/operstate", "up")
	write("bond0/speed", "1000")

	want := []checkNIC{
		{Name: "em3", Mbps: 100, CarrierChanges: 9, RxErrors: 22, RxErrorsOK: true},
		{Name: "em4", CarrierChanges: -1, RxErrorsOK: true},
	}
	if got := readLinuxCheckNICs(root); !reflect.DeepEqual(got, want) {
		t.Fatalf("NICs = %+v, want %+v", got, want)
	}
}

func TestEthtoolCommandMatchesTheKernelLayout(t *testing.T) {
	// struct ethtool_cmd는 44바이트이고 lp_advertising은 32번째 바이트에 있다.
	if size, offset := unsafe.Sizeof(ethtoolCommand{}), unsafe.Offsetof(ethtoolCommand{}.LPAdvertising); size != 44 || offset != 32 {
		t.Fatalf("size = %d, lp_advertising offset = %d", size, offset)
	}
	// 커널은 struct ifreq 크기만큼 복사하므로 그보다 작으면 안 된다.
	if size := unsafe.Sizeof(ethtoolIfreq{}); size < unsafe.Sizeof(unix.Ifreq{}) {
		t.Fatalf("ifreq size = %d", size)
	}
}
