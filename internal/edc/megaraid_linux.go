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
	"sync"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	megaraidFrameOffset = 20
	megaraidIovecOffset = megaraidFrameOffset + 128
	// megaraidSGLOffset은 offsetof(struct megasas_dcmd_frame, sgl)이고, megaraidPthruSGLOffset은 offsetof(struct megasas_pthru_frame, sgl)다.
	megaraidSGLOffset      = 0x28
	megaraidPthruSGLOffset = 0x30
	megaraidCmdDCMD        = 0x05
	// megaraidCmdPDSCSIIO는 MFI_CMD_PD_SCSI_IO로, 컨트롤러 뒤의 물리 디스크 하나에 SCSI 명령을 그대로 전한다.
	megaraidCmdPDSCSIIO = 0x04
	// megaraidFrameDirRead는 MFI_FRAME_DIR_READ다. 디스크에서 host로 읽기만 한다.
	megaraidFrameDirRead = 0x0010
	// megaraidPDListMax는 PD 목록 응답을 다시 요청할 때 받아들이는 최대 크기다. 컨트롤러가 이보다 크다고 하면 응답을 믿지 않는다.
	megaraidPDListMax = 1 << 20
)

// megaraidWordSize는 struct iovec의 포인터와 길이 크기다. 32비트 프로세스는 4바이트이고, 64비트 커널은 compat ioctl로 이 배치를 받는다.
const megaraidWordSize = int(unsafe.Sizeof(uintptr(0)))

// megaraidIocPacketSize는 struct megasas_iocpacket(packed)다. 앞 20바이트 뒤에 128바이트 frame과 iovec 16개가 온다.
func megaraidIocPacketSize(wordSize int) int {
	return megaraidIovecOffset + 16*2*wordSize
}

// megaraidIocFirmware는 _IOWR('M', 1, struct megasas_iocpacket)다. 크기가 요청 번호에 들어가므로 iovec 크기에 따라 달라진다.
func megaraidIocFirmware(wordSize int) uintptr {
	return uintptr(3<<30 | megaraidIocPacketSize(wordSize)<<16 | 'M'<<8 | 1)
}

// megaraidReadOnly는 edc가 보내는 DCMD다. 모두 상태를 읽기만 하는 명령이고, 그 밖의 opcode는 보내지 않는다.
var megaraidReadOnly = map[uint32]bool{
	megaraidDCMDPDGetList: true, megaraidDCMDPDGetInfo: true, megaraidDCMDLDGetList: true, megaraidDCMDLDGetProp: true, megaraidDCMDBBUGetStat: true,
}

// megaraidSCSIReadOnly는 megaraidSCSI로 보내는 SCSI 명령이다. 모두 디스크 상태를 읽기만 하고, 그 밖의 opcode는 거절한다.
// SATA 디스크의 ATA PASS-THROUGH는 megaraidATASMART만 보낸다.
// pass-through는 어떤 CDB든 디스크에 전하므로 쓰기 명령이 나갈 수 없게 여기서 막는다.
var megaraidSCSIReadOnly = map[byte]bool{scsiLogSense: true, scsiReadDefect10: true}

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
	list, err := readMegaRAIDPDList(func(data []byte) error { return megaraidDCMD(fd, host, megaraidDCMDPDGetList, nil, data) })
	if err != nil {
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
	readMegaRAIDSASHealth(fd, host, controller.Disks)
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

// readMegaRAIDSASHealth는 SAS 디스크와 SATA 디스크마다 건강을 읽는다. 일부 디스크(SEAGATE ST300MP0026)는 READ DEFECT DATA에 약 400ms가 걸려
// 디스크를 차례로 읽으면 디스크 수만큼 늘어나므로 디스크마다 따로 보낸다. 드라이버는 관리 ioctl을 여러 개 함께 받는다.
// SAS 건강은 판정을 보태는 값이라 읽지 못해도 컨트롤러가 준 디스크 상태는 판정한다.
func readMegaRAIDSASHealth(fd int, host int, disks []checkRAIDDisk) {
	var group sync.WaitGroup
	for index := range disks {
		disk := &disks[index]
		target := uint8(disk.ID)
		switch {
		case disk.sasReadable():
			group.Go(func() {
				disk.SAS = readSASHealth(func(cdb, data []byte) error { return megaraidSCSI(fd, host, target, cdb, data) })
			})
		case disk.ataReadable():
			group.Go(func() {
				disk.ATA = readATAHealth(func(feature, log byte, data []byte) error {
					return megaraidATASMART(fd, host, target, feature, log, data)
				})
			})
		}
	}
	group.Wait()
}

// readMegaRAIDPDList는 PD 목록을 읽는다. 응답 헤더의 size가 전체 목록에 필요한 크기이므로, 버퍼가 작으면 그 크기로 한 번 더
// 요청한다. smartmontools의 megasas_pd_add_list와 같은 방식이다.
func readMegaRAIDPDList(dcmd func(data []byte) error) ([]byte, error) {
	list := make([]byte, 4096)
	if err := dcmd(list); err != nil {
		return nil, err
	}
	size := int(megaraidLE.Uint32(list[0:]))
	if size <= len(list) {
		return list, nil
	}
	if size > megaraidPDListMax {
		return nil, fmt.Errorf("the controller asks for %d bytes", size)
	}
	list = make([]byte, size)
	if err := dcmd(list); err != nil {
		return nil, err
	}
	return list, nil
}

// megaraidDCMD는 DCMD 하나를 보내고 data에 응답을 받는다. 커널이 iovec의 user 주소로 응답을 복사한다.
func megaraidDCMD(fd int, host int, opcode uint32, mbox, data []byte) error {
	if !megaraidReadOnly[opcode] {
		return fmt.Errorf("opcode 0x%x is not a read-only command", opcode)
	}
	return megaraidIoctl(fd, megaraidPacket(megaraidWordSize, host, opcode, mbox, uint64(uintptr(unsafe.Pointer(&data[0]))), len(data)), data)
}

// megaraidSCSI는 device id가 target인 물리 디스크에 SCSI 명령 하나를 보내고 data에 응답을 받는다. 디스크가 CHECK CONDITION으로
// 거절하면 MFI status가 0이 아니므로 오류다.
func megaraidSCSI(fd int, host int, target uint8, cdb, data []byte) error {
	if len(cdb) == 0 || len(cdb) > 16 || !megaraidSCSIReadOnly[cdb[0]] {
		return fmt.Errorf("SCSI command %x is not a read-only command", cdb)
	}
	return megaraidIoctl(fd, megaraidPthruPacket(megaraidWordSize, host, target, cdb, uint64(uintptr(unsafe.Pointer(&data[0]))), len(data)), data)
}

// megaraidATASMART는 SATA 디스크에 SMART 명령 하나를 ATA PASS-THROUGH(16)로 보낸다. ATA PASS-THROUGH는 어떤 ATA 명령이든 실어
// 나를 수 있어 opcode 허용 목록에 넣지 않고, 읽기 전용 SMART feature로 여기서만 CDB를 만든다.
func megaraidATASMART(fd int, host int, target uint8, feature, log byte, data []byte) error {
	if len(data) == 0 || len(data)%ataSectorSize != 0 {
		return fmt.Errorf("ATA SMART buffer of %d bytes is not whole sectors", len(data))
	}
	if err := ataSMARTReadOnly(feature, log, len(data)/ataSectorSize); err != nil {
		return err
	}
	cdb := ataSMARTCDB(feature, log, len(data)/ataSectorSize)
	return megaraidIoctl(fd, megaraidPthruPacket(megaraidWordSize, host, target, cdb, uint64(uintptr(unsafe.Pointer(&data[0]))), len(data)), data)
}

func megaraidIoctl(fd int, packet, data []byte) error {
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), megaraidIocFirmware(megaraidWordSize), uintptr(unsafe.Pointer(&packet[0])))
	// 커널이 iovec의 주소로 쓰는 동안 data가 살아 있어야 한다.
	runtime.KeepAlive(data)
	if errno != 0 {
		return errno
	}
	if status := packet[megaraidFrameOffset+2]; status != 0 {
		return fmt.Errorf("MFI status 0x%x", status)
	}
	return nil
}

// megaraidPacket은 DCMD 하나를 담은 struct megasas_iocpacket이다. iovec의 주소와 길이는 wordSize 바이트씩 쓴다.
func megaraidPacket(wordSize int, host int, opcode uint32, mbox []byte, address uint64, length int) []byte {
	packet := megaraidIocPacket(wordSize, host, megaraidSGLOffset, address, length)
	frame := packet[megaraidFrameOffset:]
	frame[0] = megaraidCmdDCMD
	frame[7] = 1
	megaraidLE.PutUint32(frame[0x14:], uint32(length))
	megaraidLE.PutUint32(frame[0x18:], opcode)
	copy(frame[0x1c:0x28], mbox)
	megaraidLE.PutUint32(frame[megaraidSGLOffset+4:], uint32(length))
	return packet
}

// megaraidPthruPacket은 SCSI 명령 하나를 담은 struct megasas_iocpacket이다. frame은 struct megasas_pthru_frame이고,
// smartmontools의 megasas_cmd와 같이 cmd_status를 0xFF로 두어 컨트롤러가 실제로 처리했는지 가린다.
func megaraidPthruPacket(wordSize int, host int, target uint8, cdb []byte, address uint64, length int) []byte {
	packet := megaraidIocPacket(wordSize, host, megaraidPthruSGLOffset, address, length)
	frame := packet[megaraidFrameOffset:]
	frame[0] = megaraidCmdPDSCSIIO
	frame[2] = 0xff
	frame[4] = target
	frame[6] = byte(len(cdb))
	frame[7] = 1
	megaraidLE.PutUint16(frame[0x10:], megaraidFrameDirRead)
	megaraidLE.PutUint32(frame[0x14:], uint32(length))
	copy(frame[0x20:0x30], cdb)
	megaraidLE.PutUint32(frame[megaraidPthruSGLOffset+4:], uint32(length))
	return packet
}

// megaraidIocPacket은 frame을 비워 둔 struct megasas_iocpacket이다. 커널은 sgl_off 위치에 응답 버퍼의 DMA 주소를 쓴다.
func megaraidIocPacket(wordSize int, host int, sglOffset int, address uint64, length int) []byte {
	packet := make([]byte, megaraidIocPacketSize(wordSize))
	megaraidLE.PutUint16(packet[0:], uint16(host))
	megaraidLE.PutUint32(packet[4:], uint32(sglOffset))
	megaraidLE.PutUint32(packet[8:], 1)
	iovec := packet[megaraidIovecOffset:]
	if wordSize == 4 {
		megaraidLE.PutUint32(iovec[0:], uint32(address))
		megaraidLE.PutUint32(iovec[4:], uint32(length))
	} else {
		megaraidLE.PutUint64(iovec[0:], address)
		megaraidLE.PutUint64(iovec[8:], uint64(length))
	}
	return packet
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
