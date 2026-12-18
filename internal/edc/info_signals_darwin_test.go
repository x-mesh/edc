//go:build darwin

package edc

import (
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

func TestDarwinMountOptions(t *testing.T) {
	if got := darwinMountOptions(unix.MNT_RDONLY | unix.MNT_SNAPSHOT | unix.MNT_LOCAL | unix.MNT_JOURNALED); got != "ro,sealed,local,journaled" {
		t.Fatalf("options = %q", got)
	}
	if got := darwinMountOptions(unix.MNT_NOSUID | unix.MNT_NODEV); got != "rw,nosuid,nodev" {
		t.Fatalf("options = %q", got)
	}
}

// 서명된 system volume은 snapshot이라 읽기 전용이 정상이다. 경고하면 macOS에서는 늘 경고가 뜬다.
func TestDarwinSealedRootIsNotReadOnlyWarning(t *testing.T) {
	signal, flags, ok := statfsDarwin("/")
	if !ok {
		t.Fatal("/를 statfs하지 못했다")
	}
	if flags&unix.MNT_SNAPSHOT != 0 && signal.ReadOnly {
		t.Fatalf("sealed root를 읽기 전용으로 경고했다: %+v", signal)
	}
}

func TestDarwinIfmediareqMatchesIoctlSize(t *testing.T) {
	// SIOCGIFMEDIA는 _IOWR('i', 56, struct ifmediareq)라 16-23비트에 구조체 크기를 담는다.
	if got, want := unsafe.Sizeof(darwinIfmediareq{}), uintptr(unix.SIOCGIFMEDIA>>16&0x1fff); got != want {
		t.Fatalf("ifmediareq 크기 %d, ioctl은 %d", got, want)
	}
}

func TestDarwinMediaLink(t *testing.T) {
	const up = darwinIFMAValid | darwinIFMActive
	tests := []struct {
		name           string
		status, active int32
		want           darwinLink
	}{
		{"1000baseT full", up, 0x20 | 16 | darwinIFMFDX, darwinLink{"1 Gb/s", "full"}},
		{"10GbaseT", up, 0x20 | 21 | darwinIFMFDX, darwinLink{"10 Gb/s", "full"}},
		{"100baseTX half", up, 0x20 | 6 | darwinIFMHDX, darwinLink{"100 Mb/s", "half"}},
		// IFM_X(32) = 2500BaseSX: 하위 5비트 0, 확장 비트 1<<16.
		{"extended 2500SX", up, 0x20 | 1<<16, darwinLink{"2.5 Gb/s", ""}},
		// IFM_X(113) = 400G-FR8: 113 = 0b11_10001.
		{"extended 400G", up, 0x20 | 17 | 3<<16, darwinLink{"400 Gb/s", ""}},
		{"no carrier", darwinIFMAValid, 0x20 | 16, darwinLink{}},
		{"autoselect", up, 0x20, darwinLink{}},
		{"wifi", up, 0x80 | 16, darwinLink{}},
	}
	for _, tt := range tests {
		if got := darwinMediaLink(tt.status, tt.active); got != tt.want {
			t.Fatalf("%s: %+v, want %+v", tt.name, got, tt.want)
		}
	}
}

// 섹션을 고르면 다른 섹션의 상세 신호는 읽지 않는다.
func TestCollectInfoSignalsReadsOnlyTheChosenSections(t *testing.T) {
	only := func(section string) func(string) bool { return func(name string) bool { return name == section } }
	if disk := collectInfoSignals(true, only("disk")); disk.Interfaces != nil || disk.FileHandles != nil {
		t.Fatalf("disk only read other sections: interfaces %v, files %v", disk.Interfaces, disk.FileHandles)
	}
	if system := collectInfoSignals(true, only("system")); system.FileHandles == nil || system.Interfaces != nil {
		t.Fatalf("system: files %v, interfaces %v", system.FileHandles, system.Interfaces)
	}
}
