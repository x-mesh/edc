package edc

import (
	"encoding/binary"
	"fmt"
	"strings"
)

// MegaRAID(Dell PERC 포함) 컨트롤러가 MFI DCMD에 돌려주는 구조체를 읽는다. 위치는 Linux drivers/scsi/megaraid/megaraid_sas.h와
// FreeBSD·OpenBSD의 mfireg.h를 따른다. 모든 값은 little endian이다.

const (
	megaraidDCMDPDGetList  = 0x02010000
	megaraidDCMDPDGetInfo  = 0x02020000
	megaraidDCMDLDGetList  = 0x03010000
	megaraidDCMDLDGetProp  = 0x03030000
	megaraidDCMDBBUGetStat = 0x05010000

	// megaraidPDInfoSize는 struct MR_PD_INFO, megaraidLDListSize는 MAX_LOGICAL_DRIVES_EXT(256)개를 담는 struct MR_LD_LIST,
	// megaraidLDPropSize는 struct mfi_ld_props, megaraidBBUSize는 struct mfi_bbu_status의 크기다.
	megaraidPDInfoSize = 512
	megaraidLDListSize = 8 + 16*256
	megaraidLDPropSize = 32
	megaraidBBUSize    = 64

	megaraidCacheWriteBack = 0x01

	// SCSI opcode다. LOG SENSE와 READ DEFECT DATA는 읽기만 하는 명령이다. ATA PASS-THROUGH는 어떤 ATA 명령이든 실을 수 있어
	// 허용 목록에 넣지 않고, ataSMARTCDB가 읽기 전용 SMART 명령으로만 만든다.
	scsiLogSense         = 0x4d
	scsiReadDefect10     = 0x37
	scsiATAPassThrough16 = 0x85
)

// checkRAIDController는 하드웨어 RAID 컨트롤러 하나다. Host는 SCSI host 번호로, smartctl의 /dev/bus/N과 같은 번호다.
// Battery가 nil이면 컨트롤러가 배터리 상태를 주지 않은 것이다.
type checkRAIDController struct {
	Name    string
	Host    int
	Disks   []checkRAIDDisk
	Volumes []checkRAIDVolume
	Battery *checkRAIDBattery
}

// checkRAIDDisk는 컨트롤러 뒤의 물리 디스크다. PredFail은 디스크가 SMART 임계값을 넘었다고 알린 횟수다.
// SATA는 inquiry의 제조사가 ATA인 디스크다. SAS는 SAS 디스크가 log page로, ATA는 SATA 디스크가 SMART로 알려 준 건강이다.
// 읽지 않았거나 못 읽었으면 nil이다.
type checkRAIDDisk struct {
	ID, Slot              int
	Model                 string
	State                 uint16
	MediaErrors, PredFail uint32
	SATA                  bool
	SAS                   *checkSASHealth
	ATA                   *checkATAHealth
}

// smartReadable은 pass-through로 명령을 보내도 되는 디스크다. 고장·offline·unconfigured bad 디스크는 펌웨어가 명령을 timeout까지
// 붙잡을 수 있어 보내지 않는다. pass-through의 target id는 1바이트라 그보다 큰 device id는 가리킬 수 없다.
func (disk checkRAIDDisk) smartReadable() bool {
	switch disk.State {
	case 0x01, 0x10, 0x11:
		return false
	}
	return disk.ID >= 0 && disk.ID <= 0xff
}

// sasReadable은 SCSI log page를 읽을 디스크다. SATA 디스크는 ATA PASS-THROUGH로 읽는다.
func (disk checkRAIDDisk) sasReadable() bool { return !disk.SATA && disk.smartReadable() }

// ataReadable은 ATA SMART를 읽을 SATA 디스크다.
func (disk checkRAIDDisk) ataReadable() bool { return disk.SATA && disk.smartReadable() }

// checkRAIDVolume은 가상 디스크(VD)다. CacheKnown이 false면 캐시 정책을 읽지 못했다.
type checkRAIDVolume struct {
	Target                     int
	State                      uint8
	CacheKnown                 bool
	DefaultCache, CurrentCache uint8
}

type checkRAIDBattery struct {
	Type    uint8
	Status  uint32
	SOHGood bool
}

// megaraidPDStates는 enum MR_PD_STATE다.
var megaraidPDStates = map[uint16]string{
	0x00: "unconfigured good", 0x01: "unconfigured bad", 0x02: "hot spare", 0x10: "offline", 0x11: "failed",
	0x14: "rebuilding", 0x18: "online", 0x20: "copyback", 0x40: "JBOD",
}

// megaraidLDStates는 enum mfi_ld_state다.
var megaraidLDStates = []string{"offline", "partially degraded", "degraded", "optimal"}

// megaraidBBUBits는 mfi_bbu_status.fw_status의 비트 이름이다. 10~12번은 OpenBSD mfireg.h에만 있다.
var megaraidBBUBits = []string{"pack missing", "voltage low", "temperature high", "charging", "discharging", "learn cycle requested",
	"learn cycle active", "learn cycle failed", "learn cycle timeout", "I2C errors", "replace pack", "capacity low", "learn required"}

// megaraidBBUBad는 OpenBSD mfi_bbu()가 배터리를 불량으로 보는 비트다(MFI_BBU_STATE_BAD_IBBU, MFI_BBU_STATE_BAD_BBU). 종류 2(BBU)는
// 없음·교체·용량 부족만 보고, 종류 1(iBBU)은 전압·방전·learn cycle까지 본다.
var megaraidBBUBad = map[uint8]uint32{1: 1<<0 | 1<<1 | 1<<4 | 1<<5 | 1<<6 | 1<<10 | 1<<11, 2: 1<<0 | 1<<10 | 1<<11}

var megaraidLE = binary.LittleEndian

func megaraidPDState(state uint16) string {
	if name, ok := megaraidPDStates[state]; ok {
		return name
	}
	return fmt.Sprintf("state 0x%x", state)
}

func megaraidLDState(state uint8) string {
	if int(state) < len(megaraidLDStates) {
		return megaraidLDStates[state]
	}
	return fmt.Sprintf("state %d", state)
}

// parseMegaRAIDPDList는 struct MR_PD_LIST에서 디스크(SCSI type 0)의 device id만 고른다. enclosure 같은 장치는 뺀다.
func parseMegaRAIDPDList(data []byte) ([]uint16, error) {
	if len(data) < 8 {
		return nil, fmt.Errorf("PD list: %d bytes", len(data))
	}
	count := int(megaraidLE.Uint32(data[4:]))
	var ids []uint16
	for index := 0; index < count; index++ {
		entry := 8 + index*24
		if entry+24 > len(data) {
			return ids, fmt.Errorf("PD list: %d entries do not fit in %d bytes", count, len(data))
		}
		if data[entry+6] == 0 {
			ids = append(ids, megaraidLE.Uint16(data[entry:]))
		}
	}
	return ids, nil
}

// parseMegaRAIDPDInfo는 struct MR_PD_INFO다. inquiry의 제조사가 ATA면 SATA 디스크라 모델 이름만 쓴다.
func parseMegaRAIDPDInfo(data []byte) (checkRAIDDisk, error) {
	if len(data) < megaraidPDInfoSize {
		return checkRAIDDisk{}, fmt.Errorf("PD info: %d bytes", len(data))
	}
	inquiry := data[4:100]
	vendor, product := megaraidText(inquiry[8:16]), megaraidText(inquiry[16:32])
	model := product
	if vendor != "" && vendor != "ATA" {
		model = vendor + " " + product
	}
	return checkRAIDDisk{
		ID: int(megaraidLE.Uint16(data[0:])), Slot: int(data[259]), Model: model, State: megaraidLE.Uint16(data[184:]),
		MediaErrors: megaraidLE.Uint32(data[168:]), PredFail: megaraidLE.Uint32(data[176:]), SATA: vendor == "ATA",
	}, nil
}

// parseMegaRAIDLDList는 struct MR_LD_LIST다. 항목은 16바이트이고 첫 바이트가 target id, 다섯째가 상태다.
func parseMegaRAIDLDList(data []byte) ([]checkRAIDVolume, error) {
	if len(data) < 8 {
		return nil, fmt.Errorf("LD list: %d bytes", len(data))
	}
	count := int(megaraidLE.Uint32(data[0:]))
	var volumes []checkRAIDVolume
	for index := 0; index < count; index++ {
		entry := 8 + index*16
		if entry+16 > len(data) {
			return volumes, fmt.Errorf("LD list: %d entries do not fit in %d bytes", count, len(data))
		}
		volumes = append(volumes, checkRAIDVolume{Target: int(data[entry]), State: data[entry+4]})
	}
	return volumes, nil
}

// parseMegaRAIDLDProps는 struct mfi_ld_props의 기본·현재 캐시 정책이다.
func parseMegaRAIDLDProps(volume *checkRAIDVolume, data []byte) {
	if len(data) < megaraidLDPropSize {
		return
	}
	volume.CacheKnown, volume.DefaultCache, volume.CurrentCache = true, data[20], data[23]
}

// parseMegaRAIDBBU는 struct mfi_bbu_status다. 배터리 종류가 없음이면 nil이다.
func parseMegaRAIDBBU(data []byte) *checkRAIDBattery {
	if len(data) < megaraidBBUSize || data[0] == 0 {
		return nil
	}
	battery := &checkRAIDBattery{Type: data[0], Status: megaraidLE.Uint32(data[8:]), SOHGood: true}
	// is_SOH_good는 BBU의 detail에만 있다.
	if battery.Type == 2 {
		battery.SOHGood = data[32+10] != 0
	}
	return battery
}

// problems는 배터리를 불량으로 보는 근거다. 비어 있으면 정상이다.
func (battery checkRAIDBattery) problems() []string {
	var problems []string
	for bit, name := range megaraidBBUBits {
		if battery.Status&megaraidBBUBad[battery.Type]&(1<<bit) != 0 {
			problems = append(problems, name)
		}
	}
	if !battery.SOHGood {
		problems = append(problems, "state of health bad")
	}
	return problems
}

// writeThrough는 기본 정책이 write-back인데 컨트롤러가 지금 write-through로 쓰는 경우다. 배터리를 믿지 못할 때 이렇게 내린다.
func (volume checkRAIDVolume) writeThrough() bool {
	return volume.CacheKnown && volume.DefaultCache&megaraidCacheWriteBack != 0 && volume.CurrentCache&megaraidCacheWriteBack == 0
}

func megaraidText(data []byte) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e {
			return -1
		}
		return r
	}, string(data)))
}
