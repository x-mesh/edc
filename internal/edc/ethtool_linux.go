//go:build linux

package edc

import (
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

// ethtoolCommand는 linux/ethtool.h의 struct ethtool_cmd다(44바이트). ETHTOOL_GSET은 폐기 예정이지만 6.x 커널도 받고, 3.10
// 커널에는 ETHTOOL_GLINKSETTINGS가 없을 수 있다. 32비트를 넘는 link mode는 잘리지만 최고 속도를 낮게 볼 뿐이다.
type ethtoolCommand struct {
	Cmd, Supported, Advertising                                 uint32
	Speed                                                       uint16
	Duplex, Port, PhyAddress, Transceiver, Autoneg, MDIOSupport uint8
	MaxTxPkt, MaxRxPkt                                          uint32
	SpeedHi                                                     uint16
	TPMDIX, TPMDIXCtrl                                          uint8
	LPAdvertising                                               uint32
	Reserved                                                    [2]uint32
}

// ethtoolIfreq는 struct ifreq에서 ifr_data만 쓰는 모양이다. x/sys의 Ifreq는 data 포인터를 넣는 메서드를 내보내지 않는다.
type ethtoolIfreq struct {
	Name [unix.IFNAMSIZ]byte
	Data unsafe.Pointer
	_    [16]byte
}

// readLinuxEthtoolModes는 NIC가 광고하는 link mode와 상대가 광고한 link mode를 읽는다. root가 필요 없다. 상대 광고를
// 알리지 않는 드라이버(bnx2x, ixgbe 등)는 partner가 0이다.
func readLinuxEthtoolModes(name string) (advertised, partner uint32, err error) {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return 0, 0, err
	}
	defer unix.Close(fd)
	command := ethtoolCommand{Cmd: unix.ETHTOOL_GSET}
	request := ethtoolIfreq{Data: unsafe.Pointer(&command)}
	copy(request.Name[:unix.IFNAMSIZ-1], name)
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), unix.SIOCETHTOOL, uintptr(unsafe.Pointer(&request)))
	runtime.KeepAlive(&command)
	if errno != 0 {
		return 0, 0, errno
	}
	return command.Advertising, command.LPAdvertising, nil
}
