//go:build linux

package edc

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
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

func TestSettleLinuxBlockedKeepsOnlyProcessesThatStayInD(t *testing.T) {
	processes := []checkProcess{
		{PID: 1, Command: "systemd", State: "S"},
		{PID: 10, Command: "dd", State: "D"},
		{PID: 11, Command: "kworker/u576:2", State: "D"},
		{PID: 12, Command: "worker", State: "D"},
	}
	// dd는 계속 D, kworker는 두 번째로 읽을 때 S, worker는 첫 재확인 때 끝났다.
	reads := map[int][]string{10: {"D", "D", "D", "D"}, 11: {"D", "S"}}
	state := func(pid int) (string, bool) {
		if len(reads[pid]) == 0 {
			return "", false
		}
		current := reads[pid][0]
		reads[pid] = reads[pid][1:]
		return current, true
	}
	waits := 0
	settleLinuxBlocked(processes, state, checkBlockedSamples, func() { waits++ })
	got := map[int]string{}
	for _, process := range processes {
		got[process.PID] = process.State
	}
	if want := map[int]string{1: "S", 10: "D", 11: "S", 12: ""}; !reflect.DeepEqual(got, want) {
		t.Fatalf("states = %v, want %v", got, want)
	}
	if waits != checkBlockedSamples {
		t.Fatalf("waits = %d, want %d", waits, checkBlockedSamples)
	}
	if result := checkProcesses(checkFacts{Processes: processes}); !strings.Contains(result.Summary, "dd(10)") || strings.Contains(result.Summary, "kworker") || strings.Contains(result.Summary, "worker(12)") {
		t.Fatalf("summary = %q", result.Summary)
	}

	// D가 모두 풀리면 남은 재확인을 하지 않고, 처음부터 D가 없으면 기다리지 않는다.
	waits = 0
	settleLinuxBlocked([]checkProcess{{PID: 20, State: "D"}}, func(int) (string, bool) { return "R", true }, checkBlockedSamples, func() { waits++ })
	if waits != 1 {
		t.Fatalf("waits after D cleared = %d, want 1", waits)
	}
	waits = 0
	settleLinuxBlocked([]checkProcess{{PID: 1, State: "S"}}, state, checkBlockedSamples, func() { waits++ })
	if waits != 0 {
		t.Fatalf("waits without D = %d, want 0", waits)
	}
}
