//go:build linux

package edc

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

// nvmeAdminCommand는 linux/nvme_ioctl.h의 struct nvme_admin_cmd다. 크기는 72바이트이고 ioctl 번호에 들어간다.
type nvmeAdminCommand struct {
	Opcode, Flags                            uint8
	Reserved                                 uint16
	NSID, CDW2, CDW3                         uint32
	Metadata, Addr                           uint64
	MetadataLen, DataLen                     uint32
	CDW10, CDW11, CDW12, CDW13, CDW14, CDW15 uint32
	TimeoutMS, Result                        uint32
}

const (
	// nvmeIoctlAdminCommand는 _IOWR('N', 0x41, struct nvme_admin_cmd)다.
	nvmeIoctlAdminCommand = 0xC0484E41
	nvmeGetLogPage        = 0x02
	nvmeLogHealth         = 0x02
	nvmeAllNamespaces     = 0xFFFFFFFF
)

// readLinuxNVMeHealth는 controller 장치(/dev/nvme0)에 Get Log Page를 보내 SMART/Health 로그를 읽는다. CAP_SYS_ADMIN이 필요하다.
func readLinuxNVMeHealth(device string) (nvmeHealth, error) {
	fd, err := unix.Open(device, unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nvmeHealth{}, err
	}
	defer unix.Close(fd)
	log := make([]byte, nvmeHealthLogSize)
	command := nvmeAdminCommand{
		Opcode: nvmeGetLogPage, NSID: nvmeAllNamespaces,
		Addr: uint64(uintptr(unsafe.Pointer(&log[0]))), DataLen: nvmeHealthLogSize,
		// cdw10은 하위 8비트가 로그 번호이고, 16비트부터가 읽을 dword 수에서 1을 뺀 값이다.
		CDW10: (nvmeHealthLogSize/4-1)<<16 | nvmeLogHealth,
	}
	status, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), nvmeIoctlAdminCommand, uintptr(unsafe.Pointer(&command)))
	// 커널이 command.Addr로 쓰는 동안 log가 살아 있어야 한다.
	runtime.KeepAlive(log)
	if errno != 0 {
		return nvmeHealth{}, errno
	}
	// 장치가 명령을 거절하면 errno가 아니라 반환값에 NVMe 상태 코드가 온다.
	if status != 0 {
		return nvmeHealth{}, fmt.Errorf("NVMe status 0x%x", status)
	}
	return parseNVMeHealthLog(log)
}

// readLinuxNVMeDevices는 /sys/class/nvme의 controller마다 SMART/Health 로그를 읽는다. 읽지 못한 controller는 이유를 모은다.
func readLinuxNVMeDevices(sysClass, dev string) ([]checkStorageDevice, error) {
	controllers, _ := filepath.Glob(filepath.Join(sysClass, "nvme[0-9]*"))
	if len(controllers) == 0 {
		return nil, nil
	}
	if os.Geteuid() != 0 {
		return nil, fmt.Errorf("NVMe SMART log: %w", fs.ErrPermission)
	}
	var devices []checkStorageDevice
	var failures []string
	for _, controller := range controllers {
		name := filepath.Base(controller)
		device := filepath.Join(dev, name)
		health, err := readLinuxNVMeHealth(device)
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", device, err))
			continue
		}
		model, _ := os.ReadFile(filepath.Join(controller, "model"))
		devices = append(devices, health.storageDevice(device, strings.TrimSpace(string(model))))
	}
	if len(failures) > 0 {
		return devices, errors.New(strings.Join(failures, "; "))
	}
	return devices, nil
}

// linuxNVMeNamespace는 nvme0n1 같은 namespace 이름이다. controller는 n 앞까지다.
var linuxNVMeNamespace = regexp.MustCompile(`^(nvme\d+)n\d+$`)

// linuxNVMeController는 블록 장치 이름에서 controller 이름을 찾는다. NVMe namespace가 아니면 빈 문자열이다.
func linuxNVMeController(block string) string {
	if match := linuxNVMeNamespace.FindStringSubmatch(block); match != nil {
		return match[1]
	}
	return ""
}

// linuxHasNonNVMeDisks는 /sys/block에 NVMe가 아닌 물리 디스크가 있는지다. smartctl 없이 판정하지 못한 디스크가 있는지 알린다.
// covered는 다른 경로(RAID 컨트롤러)로 이미 판정한 디스크다.
func linuxHasNonNVMeDisks(sysBlock string, covered func(name string) bool) bool {
	for _, disk := range linuxPhysicalDisks(sysBlock, nil, func(string) string { return "" }) {
		if linuxNVMeController(disk.Name) == "" && !covered(disk.Name) {
			return true
		}
	}
	return false
}
