//go:build linux

package edc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// SG_IO는 블록 장치에 SCSI 명령 하나를 보내는 ioctl이다. x/sys에는 없어 커널의 <scsi/sg.h>에서 값과 struct sg_io_hdr를 옮겼다.
const (
	sgIO           = 0x2285
	sgInterfaceID  = 'S'
	sgDxferFromDev = -3
	sgSenseLength  = 32
	// sgIOTimeout은 smartmontools의 SCSI_TIMEOUT_DEFAULT와 같다. 잠든 HDD가 깨어나는 시간보다 길어야 한다. 시간을 넘기면 커널이 명령을
	// 끊으면서 링크를 초기화할 수 있다.
	sgIOTimeout = 60 * time.Second
)

// linuxEmulatedATA는 가상 머신이 vendor "ATA"로 보여 주는 가상 디스크의 모델 이름 앞부분이다. QEMU는 SMART에 지어낸 값을 돌려주므로
// 실제 디스크처럼 판정하면 안 된다.
var linuxEmulatedATA = []string{"QEMU", "VBOX", "VMware", "Virtual"}

// sgIOHeader는 struct sg_io_hdr다. 포인터 크기를 따라 64비트에서는 88바이트, 32비트에서는 64바이트이고, Go의 필드 정렬이 C와 같다.
type sgIOHeader struct {
	InterfaceID    int32
	DxferDirection int32
	CmdLen         uint8
	MxSbLen        uint8
	IovecCount     uint16
	DxferLen       uint32
	Dxferp         unsafe.Pointer
	Cmdp           unsafe.Pointer
	Sbp            unsafe.Pointer
	Timeout        uint32
	Flags          uint32
	PackID         int32
	UsrPtr         unsafe.Pointer
	Status         uint8
	MaskedStatus   uint8
	MsgStatus      uint8
	SbLenWr        uint8
	HostStatus     uint16
	DriverStatus   uint16
	Resid          int32
	Duration       uint32
	Info           uint32
}

// linuxDirectDisk는 RAID 컨트롤러 없이 붙은 디스크다. ATA는 SATA 디스크라 ATA PASS-THROUGH로 읽고, 아니면 SAS 디스크라 log page로 읽는다.
type linuxDirectDisk struct {
	Name, Model string
	ATA         bool
}

// linuxDirectDisks는 edc가 SG_IO로 SMART를 읽을 디스크를 고른다. 고르는 조건을 모두 맞춘 디스크에만 명령을 보낸다: SCSI type 0(디스크)이고,
// 떼어 낼 수 없고, USB에 붙지 않았고, MegaRAID 뒤에 있지 않아야 한다. 그다음 libata와 SAS HBA가 SATA 디스크에 붙이는 vendor "ATA"면 SATA,
// SAS transport의 end device면 SAS로 본다. vendor "ATA"라도 가상 머신이 흉내 낸 디스크는 뺀다. 그 밖의 장치(다른 RAID 컨트롤러의 가상
// 디스크, virtio·Hyper-V 디스크, iSCSI·FC LUN)에는 명령을 보내지 않는다. 가상 디스크에 ATA 명령을 보내면 컨트롤러가 오류를 남길 수 있다.
func linuxDirectDisks(sysBlock, scsiHosts string) []linuxDirectDisk {
	entries, _ := filepath.Glob(filepath.Join(sysBlock, "sd*"))
	read := func(path ...string) string {
		data, _ := os.ReadFile(filepath.Join(path...))
		return strings.TrimSpace(string(data))
	}
	var disks []linuxDirectDisk
	for _, entry := range entries {
		name := filepath.Base(entry)
		device, err := filepath.EvalSymlinks(filepath.Join(entry, "device"))
		if err != nil || read(device, "type") != "0" || read(entry, "removable") != "0" || strings.Contains(device, "/usb") ||
			linuxMegaRAIDDisk(sysBlock, scsiHosts, name) {
			continue
		}
		disk := linuxDirectDisk{Name: name, Model: read(device, "model")}
		switch {
		case read(device, "vendor") == "ATA":
			if slices.ContainsFunc(linuxEmulatedATA, func(prefix string) bool { return strings.HasPrefix(disk.Model, prefix) }) {
				continue
			}
			disk.ATA = true
		case strings.Contains(device, "/end_device-"):
		default:
			continue
		}
		disks = append(disks, disk)
	}
	return disks
}

// readLinuxDirectDisks는 직접 붙은 디스크마다 SMART를 읽는다. 고른 디스크가 없으면 아무 명령도 보내지 않는다.
func readLinuxDirectDisks(ctx context.Context, sysBlock, scsiHosts, dev string) ([]checkStorageDevice, error) {
	disks := linuxDirectDisks(sysBlock, scsiHosts)
	if len(disks) == 0 {
		return nil, nil
	}
	if os.Geteuid() != 0 {
		return nil, fmt.Errorf("SG_IO: %w", fs.ErrPermission)
	}
	return collectDirectDisks(ctx, dev, disks, readLinuxDirectDisk)
}

// collectDirectDisks는 응답이 느린 디스크 하나가 다른 디스크를 기다리게 하지 않도록 디스크마다 따로 읽고, 읽지 못한 디스크는 이유를 모은다.
// ctx가 끝나면 아직 읽는 디스크를 기다리지 않고 읽지 못한 디스크로 센다. 이미 보낸 SG_IO 명령은 끊지 않는다: 명령 시간을 ctx에 맞춰
// 줄이면 커널이 명령을 끊으면서 링크를 초기화할 수 있다.
func collectDirectDisks(ctx context.Context, dev string, disks []linuxDirectDisk,
	readDisk func(context.Context, string, linuxDirectDisk) (checkStorageDevice, error)) ([]checkStorageDevice, error) {
	// ctx가 끝난 뒤에 읽기를 마친 디스크도 막히지 않고 결과를 넣을 수 있게 디스크 수만큼 버퍼를 둔다.
	results := make(chan directDiskResult, len(disks))
	for index, disk := range disks {
		go func() {
			device, err := readDisk(ctx, filepath.Join(dev, disk.Name), disk)
			results <- directDiskResult{index, device, err}
		}()
	}
	return gatherDirectDisks(ctx, dev, disks, results)
}

type directDiskResult struct {
	index  int
	device checkStorageDevice
	err    error
}

// gatherDirectDisks는 디스크마다 결과를 받는다. ctx가 끝나면 더 기다리지 않지만, 그때 이미 들어온 결과는 받는다: 결과와 ctx 종료가 함께
// 준비되면 select는 아무 쪽이나 고르므로, 다 읽은 디스크를 읽는 중으로 잘못 셀 수 있다.
func gatherDirectDisks(ctx context.Context, dev string, disks []linuxDirectDisk, results <-chan directDiskResult) ([]checkStorageDevice, error) {
	read := make([]checkStorageDevice, len(disks))
	errs := make([]error, len(disks))
	reported := make([]bool, len(disks))
	record := func(done directDiskResult) {
		read[done.index], errs[done.index], reported[done.index] = done.device, done.err, true
	}
wait:
	for range disks {
		select {
		case done := <-results:
			record(done)
		case <-ctx.Done():
			for {
				select {
				case done := <-results:
					record(done)
				default:
					break wait
				}
			}
		}
	}
	for index, disk := range disks {
		if !reported[index] {
			read[index], errs[index] = checkStorageDevice{Name: filepath.Join(dev, disk.Name)}, fmt.Errorf("still reading: %w", ctx.Err())
		}
	}
	var devices []checkStorageDevice
	var failures []string
	for index, device := range read {
		if errs[index] != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", device.Name, errs[index]))
			continue
		}
		devices = append(devices, device)
	}
	if len(failures) > 0 {
		return devices, errors.New(strings.Join(failures, "; "))
	}
	return devices, nil
}

// readLinuxDirectDisk는 디스크 하나의 SMART를 읽는다. 속성 표나 log page 목록을 읽지 못하면 정상으로 셀 근거가 없어 오류다. ctx가 끝나면
// 다음 명령을 보내지 않는다. 그때까지 읽은 값은 선택 명령이 빠진 채라 정상으로 판정될 수 있으므로 오류로 돌려준다.
func readLinuxDirectDisk(ctx context.Context, path string, disk linuxDirectDisk) (checkStorageDevice, error) {
	device := checkStorageDevice{Name: path, Model: disk.Model, Next: "edc info disk", Wear: -1}
	if err := ctx.Err(); err != nil {
		return device, err
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return device, err
	}
	defer unix.Close(fd)
	return readDirectDiskHealth(ctx, device, disk.ATA, func(cdb, data []byte) error {
		_, err := sgIOSend(fd, cdb, data)
		return err
	}, func(feature, log byte, data []byte) error { return sgIOATASMART(fd, feature, log, data) })
}

// readDirectDiskHealth는 디스크 하나에 SMART 명령을 보낸다. 명령마다 보내기 전에 ctx를 확인한다.
func readDirectDiskHealth(ctx context.Context, device checkStorageDevice, ata bool,
	scsi func(cdb, data []byte) error, ataSMART func(feature, log byte, data []byte) error) (checkStorageDevice, error) {
	if !ata {
		device.SAS = readSASHealth(func(cdb, data []byte) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			return scsi(cdb, data)
		})
		if err := ctx.Err(); err != nil {
			return device, err
		}
		if device.SAS == nil {
			return device, errors.New("SCSI log pages unread")
		}
		return device, nil
	}
	device.ATA = readATAHealth(func(feature, log byte, data []byte) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return ataSMART(feature, log, data)
	})
	if err := ctx.Err(); err != nil {
		return device, err
	}
	if device.ATA == nil {
		return device, errors.New("ATA SMART data unread")
	}
	device.Reallocated, device.Pending, device.Uncorrectable = ataCount(device.ATA.Reallocated), ataCount(device.ATA.Pending), ataCount(device.ATA.Uncorrectable)
	if device.ATA.Wear != nil {
		device.Wear = *device.ATA.Wear
	}
	return device, nil
}

// sgIOATASMART는 SMART 명령 하나를 ATA PASS-THROUGH(16)로 보낸다.
func sgIOATASMART(fd int, feature, log byte, data []byte) error {
	return ataSMARTTransfer(feature, log, data, func(cdb []byte) (int, error) { return sgIOSend(fd, cdb, data) })
}

// ataSMARTTransfer는 send로 SMART 명령을 보내고, 다 채우지 못한 바이트 수를 확인한다. SMART 응답은 sector 단위라 덜 온 응답은 오류다.
// 덜 온 버퍼의 나머지는 0이라 정상 값처럼 읽히기 때문이다.
func ataSMARTTransfer(feature, log byte, data []byte, send func(cdb []byte) (int, error)) error {
	if len(data) == 0 || len(data)%ataSectorSize != 0 {
		return fmt.Errorf("ATA SMART buffer of %d bytes is not whole sectors", len(data))
	}
	resid, err := send(ataSMARTCDB(feature, log, len(data)/ataSectorSize))
	if err == nil && resid != 0 {
		return fmt.Errorf("ATA SMART returned %d of %d bytes", len(data)-resid, len(data))
	}
	return err
}

// sgIOReadOnly는 SG_IO로 보낼 수 있는 명령이다. SCSI 명령은 LOG SENSE와 READ DEFECT DATA만 보낸다. ATA PASS-THROUGH는 어떤 ATA
// 명령이든 실을 수 있어, 읽기 전용 SMART feature로 ataSMARTCDB가 만든 것과 바이트까지 같은 CDB만 보낸다.
func sgIOReadOnly(cdb []byte) error {
	switch {
	case len(cdb) == 0 || len(cdb) > 16:
	case megaraidSCSIReadOnly[cdb[0]]:
		return nil
	case cdb[0] == scsiATAPassThrough16 && len(cdb) == 16:
		if err := ataSMARTReadOnly(cdb[4], cdb[8], int(cdb[6])); err != nil {
			return err
		}
		if bytes.Equal(cdb, ataSMARTCDB(cdb[4], cdb[8], int(cdb[6]))) {
			return nil
		}
	}
	return fmt.Errorf("SCSI command %x is not a read-only command", cdb)
}

// sgIOSend는 읽기 전용 명령 하나를 보내고, 다 채우지 못한 바이트 수를 돌려준다. LOG SENSE는 page가 버퍼보다 짧으면 덜 채우는 것이
// 정상이다.
func sgIOSend(fd int, cdb, data []byte) (int, error) {
	if err := sgIOReadOnly(cdb); err != nil {
		return 0, err
	}
	return sgIORaw(fd, cdb, data)
}

// sgIORaw는 장치에서 data로 읽어 오는 명령 하나를 그대로 보낸다. 명령을 거르지 않으므로 sgIOSend만 부른다.
func sgIORaw(fd int, cdb, data []byte) (int, error) {
	if len(cdb) == 0 || len(data) == 0 {
		return 0, errors.New("SG_IO needs a command and a data buffer")
	}
	sense := make([]byte, sgSenseLength)
	header := sgIOHeader{
		InterfaceID: sgInterfaceID, DxferDirection: sgDxferFromDev,
		CmdLen: uint8(len(cdb)), MxSbLen: uint8(len(sense)), DxferLen: uint32(len(data)),
		Dxferp: unsafe.Pointer(&data[0]), Cmdp: unsafe.Pointer(&cdb[0]), Sbp: unsafe.Pointer(&sense[0]),
		Timeout: uint32(sgIOTimeout.Milliseconds()),
	}
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), sgIO, uintptr(unsafe.Pointer(&header)))
	runtime.KeepAlive(data)
	runtime.KeepAlive(cdb)
	runtime.KeepAlive(sense)
	if errno != 0 {
		return 0, errno
	}
	return int(header.Resid), sgIOStatus(header.Status, header.HostStatus, header.DriverStatus, sense[:min(int(header.SbLenWr), len(sense))])
}

// sgIOStatus는 ioctl이 성공한 뒤의 명령 결과다. SG_IO는 명령이 CHECK CONDITION으로 끝나도 0을 돌려주므로 SCSI status와 host·driver
// status를 따로 본다.
func sgIOStatus(status uint8, host, driver uint16, sense []byte) error {
	switch {
	case status != 0:
		if key, asc, ascq, ok := scsiSenseCode(sense); ok {
			return fmt.Errorf("SCSI status 0x%x (sense key 0x%x, ASC 0x%02x, ASCQ 0x%02x)", status, key, asc, ascq)
		}
		return fmt.Errorf("SCSI status 0x%x", status)
	case host != 0:
		return fmt.Errorf("SCSI host status 0x%x", host)
	case driver != 0:
		return fmt.Errorf("SCSI driver status 0x%x", driver)
	}
	return nil
}

// scsiSenseCode는 sense data의 sense key, ASC, ASCQ다. SPC-4의 fixed 형식(0x70, 0x71)과 descriptor 형식(0x72, 0x73)을 읽는다.
func scsiSenseCode(sense []byte) (key, asc, ascq byte, ok bool) {
	if len(sense) == 0 {
		return 0, 0, 0, false
	}
	switch sense[0] & 0x7f {
	case 0x70, 0x71:
		if len(sense) >= 14 {
			return sense[2] & 0x0f, sense[12], sense[13], true
		}
	case 0x72, 0x73:
		if len(sense) >= 4 {
			return sense[1] & 0x0f, sense[2], sense[3], true
		}
	}
	return 0, 0, 0, false
}
