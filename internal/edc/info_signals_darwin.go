//go:build darwin

package edc

import (
	"net"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// macOS에는 PSI와 OOM kill counter가 없고, 시계 동기화 상태는 외부 명령 없이 읽을 방법이 없어 비워 둔다.
func collectInfoSignals(verbose bool, want func(section string) bool) infoSignals {
	signals := infoSignals{DNS: readInfoDNS("/")}
	signals.Platform, _ = syscall.Sysctl("hw.model")
	if present, err := syscall.SysctlUint32("kern.hv_vmm_present"); err == nil && present == 1 {
		signals.Virtual = "virtual machine"
	}
	media := darwinLinkMedia()
	signals.LinkSpeeds = map[string]string{}
	for name, link := range media {
		signals.LinkSpeeds[name] = link.speed
	}
	if verbose && want("network") {
		signals.Interfaces = collectInfoInterfaces(func(name string) string {
			return strings.TrimSpace(media[name].speed + " " + media[name].duplex)
		}, func(string) bool { return false })
	}
	if verbose && want("system") {
		used, usedErr := syscall.SysctlUint32("kern.num_files")
		limit, limitErr := syscall.SysctlUint32("kern.maxfiles")
		if usedErr == nil && limitErr == nil {
			signals.FileHandles = &infoFileHandles{Used: uint64(used), Max: uint64(limit)}
		}
	}
	return signals
}

// collectPhysicalDisks는 macOS에서 채우지 않는다. 디스크와 APFS 볼륨의 관계를 읽으려면 IOKit이 필요하다.
func collectPhysicalDisks([]diskDetails) []infoPhysicalDisk { return nil }

// collectRAIDControllers는 macOS에서 채우지 않는다. edc가 읽는 MegaRAID 관리 장치는 Linux 드라이버에만 있다.
func collectRAIDControllers() []checkRAIDController { return nil }

func collectDiskSignals(disks []diskDetails, verbose bool) map[string]diskSignal {
	signals := map[string]diskSignal{}
	for _, disk := range visibleDisks(disks) {
		signal, flags, ok := statfsDarwin(disk.Mount)
		if !ok {
			continue
		}
		if verbose {
			signal.Options = darwinMountOptions(flags)
		}
		signals[disk.Mount] = signal
	}
	return signals
}

// darwinMountOptions는 mount 명령이 적는 이름으로 statfs 플래그를 옮긴다. 진단에 쓰는 플래그만 고른다.
func darwinMountOptions(flags uint32) string {
	names := []string{"rw"}
	if flags&unix.MNT_RDONLY != 0 {
		names[0] = "ro"
	}
	for _, option := range []struct {
		flag uint32
		name string
	}{
		{unix.MNT_SNAPSHOT, "sealed"}, {unix.MNT_NOEXEC, "noexec"}, {unix.MNT_NOSUID, "nosuid"},
		{unix.MNT_NODEV, "nodev"}, {unix.MNT_LOCAL, "local"}, {unix.MNT_JOURNALED, "journaled"},
	} {
		if flags&option.flag != 0 {
			names = append(names, option.name)
		}
	}
	return strings.Join(names, ",")
}

func statfsDarwin(path string) (diskSignal, uint32, bool) {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		return diskSignal{}, 0, false
	}
	// 서명된 system volume은 snapshot에서 읽기 전용으로 붙는다. 정상이므로 경고하지 않는다.
	signal := diskSignal{ReadOnly: stat.Flags&unix.MNT_RDONLY != 0 && stat.Flags&unix.MNT_SNAPSHOT == 0}
	if stat.Files > 0 && stat.Ffree <= stat.Files {
		signal.InodesUsed, signal.InodesTotal = stat.Files-stat.Ffree, stat.Files
	}
	return signal, stat.Flags, true
}

// darwinIfmediareq는 net/if.h의 struct ifmediareq다. 헤더가 pack(4)로 선언해 ifm_ulist 포인터가 4바이트 경계에 붙고
// 크기는 44다. Go 포인터를 쓰면 8바이트로 정렬해 48이 되어 SIOCGIFMEDIA에 담긴 크기와 어긋난다. 목록은 받지 않으므로
// 포인터 자리는 0으로 둔다.
type darwinIfmediareq struct {
	Name                                 [unix.IFNAMSIZ]byte
	Current, Mask, Status, Active, Count int32
	Ulist                                [2]uint32
}

// net/if_media.h의 값이다.
const (
	darwinIFMEther     = 0x20
	darwinIFMNMask     = 0xe0
	darwinIFMTMaskLow  = 0x1f
	darwinIFMTMaskExt  = 0xf0000
	darwinIFMExtShift  = 11
	darwinIFMFDX       = 0x00100000
	darwinIFMHDX       = 0x00200000
	darwinIFMAValid    = 0x1
	darwinIFMActive    = 0x2
	darwinIFMStatusAll = darwinIFMAValid | darwinIFMActive
)

// darwinEtherSpeeds는 Ethernet 하위 유형 번호별 속도(Mb/s)다. 번호는 IFM_X로 늘린 확장 번호까지 if_media.h를 따른다.
var darwinEtherSpeeds = func() map[int]int {
	groups := map[int][]int{
		10:     {3, 4, 5, 12, 13},
		100:    {6, 7, 8, 9, 10, 52, 62},
		1000:   {11, 14, 15, 16, 24, 25, 41},
		2500:   {22, 32, 36, 63},
		5000:   {23, 64, 69, 70},
		10000:  {18, 19, 20, 21, 26, 27, 28, 29, 33, 34, 35, 42, 59},
		20000:  {30},
		25000:  {40, 53, 54, 55, 58, 60, 61, 65, 66, 67, 68, 71, 86},
		40000:  {37, 38, 43, 44, 45, 72, 73, 74},
		50000:  {39, 56, 57, 75, 76, 77, 78, 79, 80, 81, 82, 83, 84, 85, 87, 88},
		56000:  {51},
		100000: {47, 48, 49, 50, 89, 90, 91, 92, 93, 94, 95, 96, 97, 98, 99, 100, 101, 102},
		200000: {103, 104, 105, 106, 107, 108, 109, 110, 111, 112},
		400000: {113, 114, 115, 116, 117},
	}
	speeds := map[int]int{}
	for mbps, subtypes := range groups {
		for _, subtype := range subtypes {
			speeds[subtype] = mbps
		}
	}
	return speeds
}()

type darwinLink struct{ speed, duplex string }

// darwinMediaLink는 SIOCGIFMEDIA가 돌려준 상태와 현재 media word를 속도와 duplex로 바꾼다. 연결이 없거나 Ethernet이 아니면
// speed가 빈 문자열이다. Wi-Fi의 media word는 autoselect만 담아 실제 전송 속도를 알 수 없다.
func darwinMediaLink(status, active int32) darwinLink {
	if status&darwinIFMStatusAll != darwinIFMStatusAll || active&darwinIFMNMask != darwinIFMEther {
		return darwinLink{}
	}
	subtype := int(active&darwinIFMTMaskLow) | int(active&darwinIFMTMaskExt)>>darwinIFMExtShift
	mbps, ok := darwinEtherSpeeds[subtype]
	if !ok {
		return darwinLink{}
	}
	link := darwinLink{speed: formatLinkSpeed(mbps)}
	switch {
	case active&darwinIFMFDX != 0:
		link.duplex = "full"
	case active&darwinIFMHDX != 0:
		link.duplex = "half"
	}
	return link
}

// darwinLinkMedia는 켜진 인터페이스마다 SIOCGIFMEDIA를 묻는다. media를 지원하지 않는 utun, bridge 같은 장치는 ioctl이
// 실패해 빠진다.
func darwinLinkMedia() map[string]darwinLink {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM, 0)
	if err != nil {
		return nil
	}
	defer unix.Close(fd)
	links := map[string]darwinLink{}
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 || len(iface.Name) >= unix.IFNAMSIZ {
			continue
		}
		var request darwinIfmediareq
		copy(request.Name[:], iface.Name)
		if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), unix.SIOCGIFMEDIA, uintptr(unsafe.Pointer(&request))); errno != 0 {
			continue
		}
		if link := darwinMediaLink(request.Status, request.Active); link.speed != "" {
			links[iface.Name] = link
		}
	}
	return links
}
