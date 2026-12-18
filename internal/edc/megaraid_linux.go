//go:build linux

package edc

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	// megaraidIocPacketSize는 struct megasas_iocpacket(packed)다. 앞 20바이트 뒤에 128바이트 frame과 iovec 16개가 온다.
	megaraidIocPacketSize = 20 + 128 + 16*16
	// megaraidIocFirmware는 _IOWR('M', 1, struct megasas_iocpacket)다.
	megaraidIocFirmware uintptr = 3<<30 | megaraidIocPacketSize<<16 | 'M'<<8 | 1
	megaraidFrameOffset         = 20
	// megaraidSGLOffset은 offsetof(struct megasas_dcmd_frame, sgl)다.
	megaraidSGLOffset = 0x28
	megaraidCmdDCMD   = 0x05
)

// megaraidReadOnly는 edc가 보내는 DCMD다. 모두 상태를 읽기만 하는 명령이고, 그 밖의 opcode는 보내지 않는다.
var megaraidReadOnly = map[uint32]bool{
	megaraidDCMDPDGetList: true, megaraidDCMDPDGetInfo: true, megaraidDCMDLDGetList: true, megaraidDCMDLDGetProp: true, megaraidDCMDBBUGetStat: true,
}

// readLinuxMegaRAID는 megaraid_sas 컨트롤러마다 디스크·VD·배터리 상태를 읽는다. 드라이버가 없으면 nil이다.
func readLinuxMegaRAID(procDevices, scsiHosts string) ([]checkRAIDController, error) {
	major, err := megaraidIoctlMajor(procDevices)
	if err != nil || major == 0 {
		return nil, err
	}
	hosts := megaraidHosts(scsiHosts)
	if len(hosts) == 0 {
		return nil, nil
	}
	if os.Geteuid() != 0 {
		return nil, fmt.Errorf("MegaRAID: %w", fs.ErrPermission)
	}
	fd, err := openMegaRAIDNode(major)
	if err != nil {
		return nil, fmt.Errorf("MegaRAID management device: %w", err)
	}
	defer unix.Close(fd)
	var controllers []checkRAIDController
	var failures []string
	for _, host := range hosts {
		controller, err := readMegaRAIDController(fd, host)
		if err != nil {
			failures = append(failures, fmt.Sprintf("host%d: %v", host, err))
			continue
		}
		controllers = append(controllers, controller)
	}
	if len(failures) > 0 {
		return controllers, errors.New(strings.Join(failures, "; "))
	}
	return controllers, nil
}

// openMegaRAIDNode는 드라이버의 관리 장치를 연다. 커널은 이 장치를 register_chrdev로만 등록해 /dev에 파일이 없으므로, smartctl과
// 같은 방식으로 장치 파일을 만들되 연 뒤 바로 지운다. 열린 fd는 그대로 쓸 수 있다. /tmp가 nodev인 tmpfs면 그 안의 장치 파일은 열리지
// 않으므로(EACCES) 장치 파일을 열 수 있는 /dev 아래 임시 디렉터리에 만든다.
func openMegaRAIDNode(major int) (int, error) {
	dir, err := os.MkdirTemp("/dev", "edc-megaraid-")
	if err != nil {
		return -1, err
	}
	defer os.RemoveAll(dir)
	node := filepath.Join(dir, "ioctl")
	if err := unix.Mknod(node, unix.S_IFCHR|0o600, int(unix.Mkdev(uint32(major), 0))); err != nil {
		return -1, err
	}
	return unix.Open(node, unix.O_RDWR|unix.O_CLOEXEC, 0)
}

func readMegaRAIDController(fd int, host int) (checkRAIDController, error) {
	controller := checkRAIDController{Name: fmt.Sprintf("MegaRAID host%d", host), Host: host}
	list := make([]byte, 4096)
	if err := megaraidDCMD(fd, host, megaraidDCMDPDGetList, nil, list); err != nil {
		return controller, fmt.Errorf("PD list: %w", err)
	}
	ids, err := parseMegaRAIDPDList(list)
	if err != nil {
		return controller, err
	}
	for _, id := range ids {
		info := make([]byte, megaraidPDInfoSize)
		if err := megaraidDCMD(fd, host, megaraidDCMDPDGetInfo, []byte{byte(id), byte(id >> 8)}, info); err != nil {
			return controller, fmt.Errorf("PD %d: %w", id, err)
		}
		disk, err := parseMegaRAIDPDInfo(info)
		if err != nil {
			return controller, err
		}
		controller.Disks = append(controller.Disks, disk)
	}
	lds := make([]byte, megaraidLDListSize)
	if err := megaraidDCMD(fd, host, megaraidDCMDLDGetList, nil, lds); err != nil {
		return controller, fmt.Errorf("LD list: %w", err)
	}
	if controller.Volumes, err = parseMegaRAIDLDList(lds); err != nil {
		return controller, err
	}
	for index := range controller.Volumes {
		props := make([]byte, megaraidLDPropSize)
		// 캐시 정책은 판정을 보태는 값이라 읽지 못해도 VD 상태는 판정한다.
		if megaraidDCMD(fd, host, megaraidDCMDLDGetProp, []byte{byte(controller.Volumes[index].Target)}, props) == nil {
			parseMegaRAIDLDProps(&controller.Volumes[index], props)
		}
	}
	bbu := make([]byte, megaraidBBUSize)
	// 배터리가 없는 컨트롤러는 이 명령을 거절한다. 그때는 배터리를 판정하지 않는다.
	if megaraidDCMD(fd, host, megaraidDCMDBBUGetStat, nil, bbu) == nil {
		controller.Battery = parseMegaRAIDBBU(bbu)
	}
	return controller, nil
}

// megaraidDCMD는 DCMD 하나를 보내고 data에 응답을 받는다. 커널이 iovec의 user 주소로 응답을 복사한다.
func megaraidDCMD(fd int, host int, opcode uint32, mbox, data []byte) error {
	if !megaraidReadOnly[opcode] {
		return fmt.Errorf("opcode 0x%x is not a read-only command", opcode)
	}
	packet := make([]byte, megaraidIocPacketSize)
	megaraidLE.PutUint16(packet[0:], uint16(host))
	megaraidLE.PutUint32(packet[4:], megaraidSGLOffset)
	megaraidLE.PutUint32(packet[8:], 1)
	frame := packet[megaraidFrameOffset:]
	frame[0] = megaraidCmdDCMD
	frame[7] = 1
	megaraidLE.PutUint32(frame[0x14:], uint32(len(data)))
	megaraidLE.PutUint32(frame[0x18:], opcode)
	copy(frame[0x1c:0x28], mbox)
	megaraidLE.PutUint32(frame[megaraidSGLOffset+4:], uint32(len(data)))
	iovec := packet[megaraidFrameOffset+128:]
	megaraidLE.PutUint64(iovec[0:], uint64(uintptr(unsafe.Pointer(&data[0]))))
	megaraidLE.PutUint64(iovec[8:], uint64(len(data)))
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), megaraidIocFirmware, uintptr(unsafe.Pointer(&packet[0])))
	// 커널이 iovec의 주소로 쓰는 동안 data가 살아 있어야 한다.
	runtime.KeepAlive(data)
	if errno != 0 {
		return errno
	}
	if status := frame[2]; status != 0 {
		return fmt.Errorf("MFI status 0x%x", status)
	}
	return nil
}

// megaraidIoctlMajor는 /proc/devices의 megaraid_sas_ioctl 장치 번호다. 드라이버가 없으면 0이다.
func megaraidIoctlMajor(procDevices string) (int, error) {
	file, err := os.Open(procDevices)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 2 && fields[1] == "megaraid_sas_ioctl" {
			return strconv.Atoi(fields[0])
		}
	}
	return 0, scanner.Err()
}

// megaraidHosts는 proc_name이 megaraid_sas인 SCSI host 번호다. ioctl의 host_no가 이 번호다.
func megaraidHosts(scsiHosts string) []int {
	var hosts []int
	matches, _ := filepath.Glob(filepath.Join(scsiHosts, "host*", "proc_name"))
	for _, path := range matches {
		data, err := os.ReadFile(path)
		if err != nil || strings.TrimSpace(string(data)) != "megaraid_sas" {
			continue
		}
		if host, err := strconv.Atoi(strings.TrimPrefix(filepath.Base(filepath.Dir(path)), "host")); err == nil {
			hosts = append(hosts, host)
		}
	}
	return hosts
}

// linuxMegaRAIDDisk는 /sys/block의 디스크가 megaraid_sas 컨트롤러가 내보낸 VD인지다. 그 VD 뒤의 디스크는 컨트롤러로 판정했다.
func linuxMegaRAIDDisk(sysBlock, scsiHosts, name string) bool {
	target, err := filepath.EvalSymlinks(filepath.Join(sysBlock, name, "device"))
	if err != nil {
		return false
	}
	for _, part := range strings.Split(target, string(filepath.Separator)) {
		if strings.HasPrefix(part, "host") {
			data, err := os.ReadFile(filepath.Join(scsiHosts, part, "proc_name"))
			return err == nil && strings.TrimSpace(string(data)) == "megaraid_sas"
		}
	}
	return false
}
